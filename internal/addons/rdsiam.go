// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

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
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// LocalIAMImage is localiam (github.com/blairham/localiam), which verifies
// the RDS IAM auth tokens the AWS SDKs sign, in front of an instance with
// iamDatabaseAuthenticationEnabled. Pinned like every other image.
const LocalIAMImage = "ghcr.io/blairham/localiam:0.0.7"

// IAMKeysSecret holds a services instance's static IAM keys, one pair per
// podIdentity association: on a cluster without Pod Identity they are what a
// client signs RDS auth tokens with, as an IAM user's keys would be on AWS.
const IAMKeysSecret = "kind-aws-iam"

const (
	// mysqlBackendPort is where mysqld listens, on loopback only, once the
	// proxy takes the instance's port: the proxy is then the only way in.
	mysqlBackendPort = 3307
	localiamAPI      = "127.0.0.1:8080"
	localiamServer   = "server"
	localiamDir      = "/etc/localiam"
	localiamVolume   = "localiam"
	principalsFile   = "principals.json"
	specPrefix       = "spec."
	// sessionKeyFile holds the cluster's session key, with which localiam
	// verifies the agent's per-pod credentials (podidentity/session.go).
	sessionKeyFile  = "session.key"
	localiamHashKey = "kind-aws/localiam"
)

// iamKeys are the credentials each association signs with, by
// Association.Key(). On a kind-aws cluster they are the ones its Pod
// Identity agent issues, so the agent stays the only issuer; localiam is
// only told them.
type iamKeys map[string]podidentity.Keys

// podIdentityKeys are the agent's keys for every association.
func podIdentityKeys(cfg *podidentity.Config) iamKeys {
	out := iamKeys{}
	for _, a := range cfg.Associations {
		out[a.Namespace+"/"+a.ServiceAccount] = a.Keys
	}
	return out
}

// instanceIAMKeys are a services instance's static keys, generated once and
// kept in IAMKeysSecret: there is no agent to issue any.
func instanceIAMKeys(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File) (iamKeys, error) {
	if len(f.IAMInstances()) == 0 || len(f.PodIdentity) == 0 {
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
		ObjectMeta: metav1.ObjectMeta{Name: IAMKeysSecret, Namespace: in.Namespace, Labels: labels(componentRDS)},
		Data:       data,
	})
	return keys, err
}

// localiamPrincipal is one entry of localiam's -principals file
// (verify.Principal): a credential it verifies signatures with.
type localiamPrincipal struct {
	AccessKeyID string `json:"accessKeyId"`
	SecretKey   string `json:"secretKey"`
	Service     string `json:"service"`
	ARN         string `json:"arn"`
	// SessionName is the role session the STS stand-in answers with.
	SessionName string `json:"sessionName,omitempty"`
}

// serviceName is an association's service in localiam's policy: its spec's
// file name.
func serviceName(a config.Association) string { return a.Namespace + "." + a.ServiceAccount }

// localiamData is the instance's localiam config: every association's keys,
// and a spec per association granting rds-db:connect as its rds: section
// does for this instance. An association that grants nothing here still
// authenticates and is refused, as a role without the permission is on AWS.
func localiamData(f *config.File, r config.RDS, keys iamKeys, sessionKey string) (map[string][]byte, error) {
	principals := []localiamPrincipal{}
	data := map[string][]byte{}
	for _, a := range f.PodIdentity {
		k, ok := keys[a.Key()]
		if !ok {
			continue
		}
		principals = append(principals, localiamPrincipal{
			AccessKeyID: k.AccessKeyID, SecretKey: k.SecretAccessKey, Service: serviceName(a), ARN: a.RoleARN,
		})
		// A permissions block present but empty denies; absent would mean
		// localiam's shared role, which grants everything.
		perms := map[string]any{"elastiCache": false}
		if user, ok := f.RDSConnectUser(a, r); ok {
			perms = map[string]any{"rds": map[string]string{"dbUser": user}}
		}
		spec, err := json.Marshal(map[string]any{"podIdentity": map[string]any{"permissions": perms}})
		if err != nil {
			return nil, err
		}
		data[specPrefix+serviceName(a)+".yaml"] = spec
	}
	sort.Slice(principals, func(i, j int) bool { return principals[i].Service < principals[j].Service })
	b, err := json.Marshal(principals)
	if err != nil {
		return nil, err
	}
	data[principalsFile] = b
	if sessionKey != "" {
		data[sessionKeyFile] = []byte(sessionKey)
	}
	return data, nil
}

// withLocalIAM puts localiam in front of an instance with IAM database
// authentication: mysqld moves to loopback, localiam's proxy takes the
// instance's port (TLS for tokens, the master user's password beside them, as
// RDS does), and a localiam server on loopback holds the keys and the policy
// the proxy verifies against.
func withLocalIAM(
	in Instance,
	f *config.File,
	r config.RDS,
	keys iamKeys,
	sessionKey string,
	objs []runtimeObject,
) ([]runtimeObject, error) {
	data, err := localiamData(f, r, keys, sessionKey)
	if err != nil {
		return nil, err
	}
	n := r.ServiceName() + "-localiam"
	lbl := labels(componentRDS)
	lbl[rdsInstance] = r.Identifier()
	// The server's registration token guards only its loopback API, which
	// nothing registers through (the keys are preloaded). Derived from the
	// config so an unchanged install does not roll the pod.
	sum := sha256.Sum256(fmt.Appendf(nil, "%v", data))
	hash := hex.EncodeToString(sum[:])
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: in.Namespace, Labels: lbl},
		Data:       data,
	}
	items := make([]corev1.KeyToPath, 0, len(data))
	for k := range data {
		p := k
		if len(k) > len(specPrefix) && k[:len(specPrefix)] == specPrefix {
			p = "specs/" + k[len(specPrefix):]
		}
		items = append(items, corev1.KeyToPath{Key: k, Path: p})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })

	for _, o := range objs {
		sts, ok := o.(*appsv1.StatefulSet)
		if !ok {
			continue
		}
		pod := &sts.Spec.Template
		if pod.Annotations == nil {
			pod.Annotations = map[string]string{}
		}
		pod.Annotations[localiamHashKey] = hash[:16]
		my := &pod.Spec.Containers[0]
		my.Args = append(my.Args, fmt.Sprintf("--port=%d", mysqlBackendPort), "--bind-address=127.0.0.1")
		my.Ports = nil
		my.ReadinessProbe.Exec.Command = []string{"sh", "-c", fmt.Sprintf(
			`MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -h127.0.0.1 -P%d -e 'SELECT 1'`, mysqlBackendPort,
		)}
		pod.Spec.Containers = append(pod.Spec.Containers, localiamContainers(in, f, r, hash, sessionKey != "")...)
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
			Name: localiamVolume,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: n, Items: items,
			}},
		})
	}
	return append(objs, secret), nil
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

// localiamContainers are the localiam server, on loopback with the keys and
// specs, and the proxy in front of mysqld that verifies through it.
func localiamContainers(in Instance, f *config.File, r config.RDS, hash string, sessions bool) []corev1.Container {
	mount := []corev1.VolumeMount{{Name: localiamVolume, MountPath: localiamDir, ReadOnly: true}}
	return []corev1.Container{
		{
			Name:  "localiam-server",
			Image: in.image(LocalIAMImage),
			Args: append([]string{
				localiamServer, "-listen=" + localiamAPI, "-region=" + f.Region, "-token=" + hash,
				"-principals=" + localiamDir + "/" + principalsFile, "-specs=" + localiamDir + "/specs",
			}, sessionArgs(sessions)...),
			VolumeMounts: mount,
		},
		{
			Name:  "localiam-proxy",
			Image: in.image(LocalIAMImage),
			Args: []string{
				"proxy", "-verify-url=http://" + localiamAPI,
				"-mysql-listen=:3306", fmt.Sprintf("-mysql-backend=127.0.0.1:%d", mysqlBackendPort),
				// What the SDK signs: the endpoint and port the client dials.
				"-mysql-host=" + r.Endpoint, "-mysql-port=" + strconv.Itoa(int(r.Port)),
				"-mysql-backend-user=" + r.MasterUsername, "-mysql-backend-user-password-login",
			},
			Env: []corev1.EnvVar{{
				Name: "LOCALIAM_MYSQL_BACKEND_PASSWORD",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: r.ServiceName()}, Key: rootPasswordKey,
				}},
			}},
			Ports: []corev1.ContainerPort{{Name: mysqlPort, ContainerPort: 3306}},
			ReadinessProbe: &corev1.Probe{
				ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(3306)}},
				PeriodSeconds: 5,
			},
		},
	}
}
