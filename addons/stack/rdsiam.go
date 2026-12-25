// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

// LocalIAMImage is localiam (github.com/kindstack-io/localiam), which verifies
// the RDS IAM auth tokens the AWS SDKs sign, in front of an instance with
// iamDatabaseAuthenticationEnabled. Pinned like every other image.
const LocalIAMImage = "ghcr.io/blairham/localiam:0.6.0"

// IAMKeysSecret holds a services instance's static IAM keys, one pair per
// podIdentity association: on a cluster without Pod Identity they are what a
// client signs RDS auth tokens and S3 requests with, as an IAM user's keys
// would be on AWS.
const IAMKeysSecret = "kind-aws-iam"

const (
	// mysqlBackendPort is where mysqld listens, on loopback only, once the
	// proxy takes the instance's port: the proxy is then the only way in.
	mysqlBackendPort   = 3307
	localiamAPI        = "127.0.0.1:8080"
	localiamServer     = "server"
	localiamServerName = "localiam-server"
	localiamProxyCmd   = "proxy"
	localiamProxyName  = "localiam-proxy"
	localiamDir        = "/etc/localiam"
	localiamVolume     = "localiam"
	principalsFile     = "principals.json"
	// sessionKeyFile holds the cluster's session key, with which localiam
	// verifies the agent's per-pod credentials (podidentity/session.go).
	sessionKeyFile = "session.key"
	// localiamSpecsDir holds the specs, from a Secret of their own: a Secret
	// volume maps keys to files only flat, or through an items list naming
	// every key, which would change the pod template with every association.
	localiamSpecsDir    = "/etc/localiam-specs"
	localiamSpecsVolume = "localiam-specs"
	// rdsTLSDir holds the certificate the proxy serves, which it re-reads at
	// every handshake, so a renewal restarts nothing.
	rdsTLSDir    = "/etc/localiam-tls"
	rdsTLSVolume = "localiam-tls"
	// mysqldSocketDir is mysqld's socket directory in the official images,
	// shared with the proxy: IAM users log in over the socket only.
	mysqldSocketDir    = "/var/run/mysqld"
	mysqldSocketVolume = "mysqld-socket"
	// mysqldTLSDir holds mysqld's own certificate, which the proxy verifies
	// over the socket (localiam gen-certs, made at pod start): the socket
	// carries TLS so that an account with REQUIRE SSL can log in.
	mysqldTLSDir    = "/etc/mysqld-tls"
	mysqldTLSVolume = "mysqld-tls"
	// mysqlUID is the official images' mysql user. auth_socket lets an IAM
	// user's account in for this OS user, so the proxy runs as it.
	mysqlUID = 999
	// localiamReload is how often localiam re-reads its files: an association
	// change reaches it through the kubelet's update of the Secret volumes,
	// with no restart (kind-aws#61).
	localiamReload = "-reload-interval=1s"
)

// localiamToken is a localiam server's registration token. It guards only the
// loopback API, which nothing registers through (the principals are
// preloaded), and it is stable, so an association change, which changes the
// principals, leaves the pod template alone. With a session key it is derived
// from it, so it is not guessable from the manifest.
func localiamToken(in Instance, name, sessionKey string) string {
	sum := sha256.Sum256([]byte("kind-aws localiam token\x00" + in.Namespace + "/" + name + "\x00" + sessionKey))
	return hex.EncodeToString(sum[:])
}

// iamKeys are a services instance's static keys, by Association.Key(). A
// kind-aws cluster has none: its pods sign with the sessions its Pod Identity
// agent issues, which localiam verifies with the session key.
type iamKeys map[string]podidentity.Keys

// instanceIAMKeys are a services instance's static keys, generated once and
// kept in IAMKeysSecret: there is no agent to issue any.
func instanceIAMKeys(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File) (iamKeys, error) {
	if !f.NeedsIAMKeys() {
		return iamKeys{}, nil
	}
	prev := map[string][]byte{}
	s, err := c.CS.CoreV1().Secrets(in.Namespace).Get(ctx, IAMKeysSecret, metav1.GetOptions{})
	switch {
	case err == nil:
		prev = s.Data
	case !apierrors.IsNotFound(err):
		return nil, err
	}
	keys := iamKeys{}
	data := map[string][]byte{}
	for _, a := range f.PodIdentity {
		id, secret := a.Namespace+"."+a.ServiceAccount+".AWS_ACCESS_KEY_ID",
			a.Namespace+"."+a.ServiceAccount+".AWS_SECRET_ACCESS_KEY"
		k := podidentity.Keys{AccessKeyID: string(prev[id]), SecretAccessKey: string(prev[secret])}
		if k.AccessKeyID == "" || k.SecretAccessKey == "" {
			// AKIA: an IAM user's long-term key, which is what these are.
			k = podidentity.Keys{AccessKeyID: "AKIAKINDAWS" + randomHex(5), SecretAccessKey: randomHex(20)}
		}
		keys[a.Key()] = k
		data[id], data[secret] = []byte(k.AccessKeyID), []byte(k.SecretAccessKey)
	}
	err = c.Apply(ctx, w, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: IAMKeysSecret, Namespace: in.Namespace, Labels: labels(componentIAM)},
		Data:       data,
	})
	return keys, err
}

// localiamPrincipal is one entry of localiam's -principals file
// (verify.Principal): a credential it verifies signatures with or, without a
// key, a service whose sessions it accepts (servicePrincipals).
type localiamPrincipal struct {
	AccessKeyID string `json:"accessKeyId,omitempty"`
	SecretKey   string `json:"secretKey,omitempty"`
	Service     string `json:"service"`
	ARN         string `json:"arn,omitempty"`
}

// servicePrincipals are a kind-aws cluster's principals: every association's
// service and no key. localiam accepts a session only while it holds its
// service, so deleting an association refuses its sessions at once, and no
// long-lived key exists to accept (kind-aws#65).
func servicePrincipals(f *config.File) []localiamPrincipal {
	return sessionPrincipals(Instance{}, f)
}

// sessionPrincipals are servicePrincipals for the sessions in accepts, named
// as those sessions name themselves (Instance.SessionServices).
func sessionPrincipals(in Instance, f *config.File) []localiamPrincipal {
	out := make([]localiamPrincipal, 0, len(f.PodIdentity))
	for _, a := range f.PodIdentity {
		out = append(out, localiamPrincipal{Service: in.sessionService(a)})
	}
	return out
}

// SessionService is the service name a session for a carries, as an
// Instance.SessionServices value.
func SessionService(a config.Association) string { return serviceName(a) }

// keyPrincipals are a services instance's: its static keys, as the role of the
// association each is for.
func keyPrincipals(f *config.File, keys iamKeys) []localiamPrincipal {
	out := []localiamPrincipal{}
	for _, a := range f.PodIdentity {
		if k, ok := keys[a.Key()]; ok {
			out = append(out, localiamPrincipal{
				AccessKeyID: k.AccessKeyID, SecretKey: k.SecretAccessKey, Service: serviceName(a), ARN: a.RoleARN,
			})
		}
	}
	return out
}

// serviceName is an association's service in localiam's policy: its spec's
// file name.
func serviceName(a config.Association) string { return a.Namespace + "." + a.ServiceAccount }

// localiamData is the instance's localiam config: every association's
// principal, and the session key on a kind-aws cluster (data), and a spec per
// association granting rds-db:connect as its rds:
// section does for this instance (specs, keyed by file name). An association
// that grants nothing here still authenticates and is refused, as a role
// without the permission is on AWS.
func localiamData(
	in Instance, f *config.File, r config.RDS, keys iamKeys, sessionKey string,
) (data, specs map[string][]byte, err error) {
	return localiamFiles(in, f, keys, sessionKey, func(a config.Association) map[string]any {
		if users := f.RDSConnectUsers(a, r); users != nil {
			return map[string]any{"rds": map[string]any{"dbUsers": users}}
		}
		return nil
	})
}

// localiamFiles is a localiam server's config, as localiamData describes,
// with each association's permissions from grant: nil grants nothing.
func localiamFiles(
	in Instance, f *config.File, keys iamKeys, sessionKey string, grant func(config.Association) map[string]any,
) (data, specs map[string][]byte, err error) {
	// Static keys (a services instance), sessions (a kind-aws cluster), or
	// both (an instance on a kind-aws cluster).
	principals := keyPrincipals(f, keys)
	if sessionKey != "" {
		principals = append(principals, sessionPrincipals(in, f)...)
	}
	data, specs = map[string][]byte{}, map[string][]byte{}
	for _, a := range f.PodIdentity {
		// A permissions block present but empty denies; absent would mean
		// localiam's shared role, which grants everything.
		perms := grant(a)
		if perms == nil {
			perms = map[string]any{"elastiCache": false}
		}
		spec, merr := json.Marshal(map[string]any{"podIdentity": map[string]any{"permissions": perms}})
		if merr != nil {
			return nil, nil, merr
		}
		specs[serviceName(a)+".yaml"] = spec
		if s := in.sessionService(a); sessionKey != "" && s != serviceName(a) {
			specs[s+".yaml"] = spec // the same grants for its sessions
		}
	}
	sort.Slice(principals, func(i, j int) bool { return principals[i].Service < principals[j].Service })
	b, err := json.Marshal(principals)
	if err != nil {
		return nil, nil, err
	}
	data[principalsFile] = b
	if sessionKey != "" {
		data[sessionKeyFile] = []byte(sessionKey)
	}
	return data, specs, nil
}

// withLocalIAM puts localiam in front of an instance with IAM database
// authentication: mysqld moves to loopback, localiam's proxy takes the
// instance's port (TLS for tokens, the master user's password beside them, as
// RDS does), and a localiam server on loopback holds the principals and the policy
// the proxy verifies against.
func withLocalIAM(
	in Instance,
	f *config.File,
	r config.RDS,
	keys iamKeys,
	sessionKey string,
	objs []runtimeObject,
) ([]runtimeObject, error) {
	data, specs, err := localiamData(in, f, r, keys, sessionKey)
	if err != nil {
		return nil, err
	}
	n := r.ServiceName() + "-localiam"
	lbl := labels(componentRDS)
	lbl[rdsInstance] = r.Identifier()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		Data:       data,
	}
	specSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n + "-specs", Namespace: in.Namespace, Labels: lbl},
		Data:       specs,
	}
	token := localiamToken(in, n, sessionKey)

	if r.Engine == config.EnginePostgres {
		withPostgresIAM(objs, r)
	}
	for _, o := range objs {
		sts, ok := o.(*appsv1.StatefulSet)
		if !ok {
			continue
		}
		pod := &sts.Spec.Template
		if r.Engine != config.EnginePostgres {
			withMySQLIAM(in, pod)
		}
		pod.Spec.Containers = append(pod.Spec.Containers, localiamContainers(in, f, r, token, sessionKey != "")...)
		pod.Spec.Volumes = append(pod.Spec.Volumes,
			corev1.Volume{
				Name:         localiamVolume,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: n}},
			},
			corev1.Volume{
				Name:         localiamSpecsVolume,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: specSecret.Name}},
			},
			corev1.Volume{
				Name:         rdsTLSVolume,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: rdsTLSSecret(r)}},
			},
		)
	}
	// The Secrets and the certificate first: a new pod mounts them.
	return append([]runtimeObject{secret, specSecret, rdsCertificate(in, r)}, objs...), nil
}

// withMySQLIAM moves mysqld to loopback behind the proxy, with auth_socket
// for IAM users and TLS on its socket.
func withMySQLIAM(in Instance, pod *corev1.PodTemplateSpec) {
	my := &pod.Spec.Containers[0]
	my.Args = append(my.Args, fmt.Sprintf("--port=%d", mysqlBackendPort), "--bind-address=127.0.0.1",
		// IAM users are auth_socket accounts (kindstack-io/localiam: the proxy
		// rewrites RDS's CREATE USER into one).
		"--plugin-load-add=auth_socket.so",
		"--ssl-ca="+mysqldTLSDir+"/ca.pem", "--ssl-cert="+mysqldTLSDir+"/server.pem",
		"--ssl-key="+mysqldTLSDir+"/server-key.pem",
		// The X Protocol listens on every address; the proxy must be the
		// only way in. loose: MySQL 5.7 has no such option.
		"--loose-mysqlx=OFF")
	my.VolumeMounts = append(my.VolumeMounts,
		corev1.VolumeMount{Name: mysqldSocketVolume, MountPath: mysqldSocketDir},
		corev1.VolumeMount{Name: mysqldTLSVolume, MountPath: mysqldTLSDir, ReadOnly: true})
	my.Ports = nil
	my.ReadinessProbe.Exec.Command = []string{"sh", "-c", fmt.Sprintf(
		`MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -h127.0.0.1 -P%d -e 'SELECT 1'`, mysqlBackendPort,
	)}
	pod.Spec.InitContainers = append(pod.Spec.InitContainers, mysqldCertsContainer(in))
	pod.Spec.Volumes = append(pod.Spec.Volumes,
		corev1.Volume{Name: mysqldSocketVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		corev1.Volume{Name: mysqldTLSVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	)
}

func rdsTLSSecret(r config.RDS) string { return r.ServiceName() + "-tls" }

// rdsCertificate is the certificate the proxy serves, from the instance's CA,
// for the endpoint name, so a client that verifies (ssl-mode=VERIFY_IDENTITY)
// changes only its CA bundle, as for the ElastiCache and MSK stand-ins.
func rdsCertificate(in Instance, r config.RDS) *unstructured.Unstructured {
	names := []any{r.Endpoint, in.host(r.ServiceName()), r.ServiceName() + "." + in.Namespace + ".svc"}
	return caCertificate(in, componentRDS, r.ServiceName(), rdsTLSSecret(r), names,
		map[string]any{specCommonName: r.Endpoint})
}

// mysqldCertsContainer makes mysqld's certificate and the CA the proxy
// verifies it with, for localhost, at every pod start: neither leaves the pod.
func mysqldCertsContainer(in Instance) corev1.Container {
	return corev1.Container{
		Name:            "mysqld-certs",
		Image:           in.image(LocalIAMImage),
		Args:            []string{"gen-certs", "-hosts=localhost", "-out=" + mysqldTLSDir},
		VolumeMounts:    []corev1.VolumeMount{{Name: mysqldTLSVolume, MountPath: mysqldTLSDir}},
		SecurityContext: runAsMySQL(),
	}
}

// runAsMySQL runs a container as the official images' mysql user: the proxy,
// whom auth_socket admits as that user, and the certificates' maker, whose
// key mysqld must read.
func runAsMySQL() *corev1.SecurityContext {
	uid := int64(mysqlUID)
	return &corev1.SecurityContext{RunAsUser: &uid, RunAsGroup: &uid, RunAsNonRoot: new(true)}
}

// sessionArgs are localiam server's options for verifying the agent's
// per-pod credentials with the session key, when it is given one.
func sessionArgs(sessions bool) []string {
	if !sessions {
		return nil
	}
	return []string{
		"-session-key-file=" + localiamDir + "/" + sessionKeyFile, "-session-issuer=" + podidentity.SessionIssuer,
	}
}

// localiamContainers are the localiam server, on loopback with the principals
// and specs, and the proxy in front of the database that verifies through it.
func localiamContainers(in Instance, f *config.File, r config.RDS, token string, sessions bool) []corev1.Container {
	mount := []corev1.VolumeMount{
		{Name: localiamVolume, MountPath: localiamDir, ReadOnly: true},
		{Name: localiamSpecsVolume, MountPath: localiamSpecsDir, ReadOnly: true},
	}
	return []corev1.Container{
		{
			Name:  localiamServerName,
			Image: in.image(LocalIAMImage),
			Args: append([]string{
				localiamServer, "-listen=" + localiamAPI, "-region=" + f.Region, "-token=" + token,
				"-principals=" + localiamDir + "/" + principalsFile, "-specs=" + localiamSpecsDir, localiamReload,
			}, sessionArgs(sessions)...),
			VolumeMounts: mount,
		},
		proxyContainer(in, r),
	}
}

// proxyContainer is localiam's proxy for the instance's engine.
func proxyContainer(in Instance, r config.RDS) corev1.Container {
	if r.Engine == config.EnginePostgres {
		return pgProxyContainer(in, r)
	}
	return corev1.Container{
		Name:  localiamProxyName,
		Image: in.image(LocalIAMImage),
		Args: []string{
			localiamProxyCmd, "-verify-url=http://" + localiamAPI,
			"-mysql-listen=:3306", fmt.Sprintf("-mysql-backend=127.0.0.1:%d", mysqlBackendPort),
			// What the SDK signs: the endpoint and port the client dials.
			"-mysql-host=" + r.Endpoint, "-mysql-port=" + strconv.Itoa(int(r.Port)),
			// It logs in as each client's own user and holds no password:
			// over the socket as an IAM user's auth_socket account, and
			// relaying every other login, the master user's included.
			"-mysql-backend-socket=" + mysqldSocketDir + "/mysqld.sock", "-mysql-backend-os-user=mysql",
			"-mysql-backend-ca=" + mysqldTLSDir + "/ca.pem",
			"-mysql-tls-cert=" + rdsTLSDir + "/tls.crt", "-mysql-tls-key=" + rdsTLSDir + "/tls.key",
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: rdsTLSVolume, MountPath: rdsTLSDir, ReadOnly: true},
			{Name: mysqldSocketVolume, MountPath: mysqldSocketDir},
			{Name: mysqldTLSVolume, MountPath: mysqldTLSDir, ReadOnly: true},
		},
		SecurityContext: runAsMySQL(),
		Ports:           []corev1.ContainerPort{{Name: mysqlPort, ContainerPort: 3306}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(3306)}},
			PeriodSeconds: 5,
		},
	}
}
