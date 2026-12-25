// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kindstack-io/kind-aws/addons/config"
)

const iamResource = "db-ABCDEFGHIJKLMNOPQRSTUVWXY1"

func iamTestFile() (*config.File, config.RDS) {
	r := testRDS()
	r.IAMDatabaseAuthenticationEnabled, r.ResourceID = true, iamResource
	f := &config.File{
		Region: "us-east-1", RDS: []config.RDS{r},
		PodIdentity: []config.Association{
			{
				Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::111122223333:role/api",
				RDS: &config.RDSAccess{Connect: []string{
					"arn:aws:rds-db:us-east-1:111122223333:dbuser:" + iamResource + "/app_user",
				}},
			},
			{Namespace: "app", ServiceAccount: "s3-only", RoleARN: "arn:aws:iam::111122223333:role/s3"},
		},
	}
	return f, r
}

func iamTestKeys() iamKeys {
	return iamKeys{
		"app/api":     {AccessKeyID: "ASIAKINDAWSAPI", SecretAccessKey: "api-secret"},
		"app/s3-only": {AccessKeyID: "ASIAKINDAWSS3", SecretAccessKey: "s3-secret"},
	}
}

// With IAM database authentication, localiam's proxy takes the instance's
// port and mysqld moves to loopback, so the proxy is the only way in; the
// proxy verifies tokens signed against the endpoint name and lets the master
// user in by password.
func TestIAMInstanceIsFrontedByLocalIAM(t *testing.T) {
	f, r := iamTestFile()
	objs, err := withLocalIAM(DefaultInstance(), f, r, iamTestKeys(), "", rdsObjects(DefaultInstance(), r))
	if err != nil {
		t.Fatal(err)
	}
	var sts *appsv1.StatefulSet
	var secret, specs *corev1.Secret
	for _, o := range objs {
		switch v := o.(type) {
		case *appsv1.StatefulSet:
			sts = v
		case *corev1.Secret:
			switch v.Name {
			case r.ServiceName() + "-localiam":
				secret = v
			case r.ServiceName() + "-localiam-specs":
				specs = v
			}
		}
	}
	if sts == nil || secret == nil || specs == nil {
		t.Fatal("missing the StatefulSet or the localiam Secrets")
	}
	cs := map[string]corev1.Container{}
	for _, c := range sts.Spec.Template.Spec.Containers {
		cs[c.Name] = c
	}
	my, proxy := cs["mysql"], cs["localiam-proxy"]
	if !slices.Contains(my.Args, "--bind-address=127.0.0.1") || !slices.Contains(my.Args, "--port=3307") {
		t.Errorf("mysqld args %v: not on loopback 3307", my.Args)
	}
	if len(my.Ports) != 0 || len(proxy.Ports) != 1 || proxy.Ports[0].ContainerPort != 3306 {
		t.Errorf("ports: mysql %v proxy %v", my.Ports, proxy.Ports)
	}
	for _, want := range []string{
		"-mysql-host=" + r.Endpoint, "-mysql-port=3306", "-mysql-backend=127.0.0.1:3307",
		"-mysql-backend-socket=/var/run/mysqld/mysqld.sock", "-mysql-backend-os-user=mysql",
		"-mysql-backend-ca=/etc/mysqld-tls/ca.pem",
		"-mysql-tls-cert=/etc/localiam-tls/tls.crt", "-mysql-tls-key=/etc/localiam-tls/tls.key",
	} {
		if !slices.Contains(proxy.Args, want) {
			t.Errorf("proxy args %v lack %s", proxy.Args, want)
		}
	}
	if len(proxy.VolumeMounts) == 0 || proxy.VolumeMounts[0].MountPath != rdsTLSDir {
		t.Errorf("proxy mounts %v, want the certificate at %s", proxy.VolumeMounts, rdsTLSDir)
	}
	// The proxy holds no password: it logs in as each client's own user.
	if len(proxy.Env) != 0 || slices.ContainsFunc(proxy.Args, func(a string) bool {
		return strings.HasPrefix(a, "-mysql-backend-user")
	}) {
		t.Errorf("proxy env %v args %v: a backend credential", proxy.Env, proxy.Args)
	}
	if proxy.Image != LocalIAMImage || cs["localiam-server"].Image != LocalIAMImage {
		t.Errorf("images %s %s", proxy.Image, cs["localiam-server"].Image)
	}

	// Every association's keys, so a role without the grant is refused by
	// policy rather than as an unknown key.
	var ps []localiamPrincipal
	if err := json.Unmarshal(secret.Data[principalsFile], &ps); err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 || ps[0].AccessKeyID != "ASIAKINDAWSAPI" || ps[0].Service != "app.api" {
		t.Errorf("principals %+v", ps)
	}
	if got := string(specs.Data["app.api.yaml"]); !strings.Contains(got, `"dbUsers":["app_user"]`) {
		t.Errorf("api spec %s does not grant app_user", got)
	}
	// Present but empty: localiam reads an absent permissions block as its
	// shared role, which grants everything.
	if got := string(specs.Data["app.s3-only.yaml"]); !strings.Contains(got, `"permissions":{`) ||
		strings.Contains(got, "rds") {
		t.Errorf("s3-only spec %s", got)
	}
}

// Without the flag nothing changes: no localiam, mysqld on the port.
func TestInstanceWithoutIAMHasNoLocalIAM(t *testing.T) {
	s := rdsStatefulSet(t, DefaultInstance())
	if n := len(s.Spec.Template.Spec.Containers); n != 1 {
		t.Errorf("%d containers, want mysqld alone", n)
	}
}

// On a kind-aws cluster (a session key) localiam is told every association's
// service with no key, so it accepts the agent's sessions. The cluster's own
// instance has no static keys; one a kind-compose project installs there
// (kind-aws#89) keeps them beside the sessions.
func TestAKindAWSInstanceHoldsServicesNotKeys(t *testing.T) {
	f, r := iamTestFile()
	data, specs, err := localiamData(Instance{}, f, r, nil, testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data[principalsFile]), `[{"service":"app.api"},{"service":"app.s3-only"}]`; got != want {
		t.Errorf("principals %s, want %s", got, want)
	}
	if len(specs) != 2 || string(data[sessionKeyFile]) != testSessionKey {
		t.Errorf("specs %v, session key %q", specs, data[sessionKeyFile])
	}
	withKeys, _, err := localiamData(Instance{}, f, r, iamTestKeys(), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	p := string(withKeys[principalsFile])
	if !strings.Contains(p, "ASIAKINDAWSAPI") || strings.Count(p, `"service":"app.api"`) != 2 {
		t.Errorf("with keys too, principals %s: want each key and each keyless service", p)
	}
}

// TestIAMInstanceServesACertificateForItsEndpoint: the proxy's certificate is
// issued by the instance's CA for the endpoint name, so a client that
// verifies it (ssl-mode=VERIFY_IDENTITY) changes only its CA bundle.
func TestIAMInstanceServesACertificateForItsEndpoint(t *testing.T) {
	f, r := iamTestFile()
	for _, in := range []Instance{DefaultInstance(), {Namespace: "team-a"}} {
		objs, err := withLocalIAM(in, f, r, iamTestKeys(), "", rdsObjects(in, r))
		if err != nil {
			t.Fatal(err)
		}
		var cert map[string]any
		var sts *appsv1.StatefulSet
		for _, o := range objs {
			switch v := o.(type) {
			case *unstructured.Unstructured:
				if v.GetKind() == kindCertificate {
					cert, _ = v.Object["spec"].(map[string]any)
				}
			case *appsv1.StatefulSet:
				sts = v
			}
		}
		if cert == nil || sts == nil {
			t.Fatalf("%s: no Certificate or StatefulSet in %d objects", in.Namespace, len(objs))
		}
		names, _ := cert["dnsNames"].([]any)
		if cert["commonName"] != r.Endpoint || !slices.Contains(names, any(r.Endpoint)) ||
			cert[specSecretName] != r.ServiceName()+"-tls" {
			t.Errorf("%s: certificate %v", in.Namespace, cert)
		}
		if !reflect.DeepEqual(cert["issuerRef"], in.issuerRef()) {
			t.Errorf("%s: issuer %v, want %v", in.Namespace, cert["issuerRef"], in.issuerRef())
		}
		mounted := false
		for _, v := range sts.Spec.Template.Spec.Volumes {
			mounted = mounted || v.Secret != nil && v.Secret.SecretName == cert[specSecretName]
		}
		if !mounted {
			t.Errorf("%s: the pod does not mount %v", in.Namespace, cert[specSecretName])
		}
	}
}

// TestIAMUsersAreTheProxysToLogInAs: an IAM user is an auth_socket account,
// which mysqld lets in over its Unix socket for its own OS user only. So the
// socket's directory is shared, the proxy runs as that user, mysqld loads the
// plugin, and mysqld serves TLS on the socket from a certificate the proxy
// verifies.
func TestIAMUsersAreTheProxysToLogInAs(t *testing.T) {
	f, r := iamTestFile()
	objs, err := withLocalIAM(DefaultInstance(), f, r, iamTestKeys(), "", rdsObjects(DefaultInstance(), r))
	if err != nil {
		t.Fatal(err)
	}
	var pod corev1.PodSpec
	for _, o := range objs {
		if s, ok := o.(*appsv1.StatefulSet); ok {
			pod = s.Spec.Template.Spec
		}
	}
	cs := map[string]corev1.Container{}
	for _, c := range append(pod.InitContainers, pod.Containers...) {
		cs[c.Name] = c
	}
	my, proxy, certs := cs["mysql"], cs["localiam-proxy"], cs["mysqld-certs"]
	for _, want := range []string{
		"--plugin-load-add=auth_socket.so", "--loose-mysqlx=OFF", "--ssl-cert=/etc/mysqld-tls/server.pem",
	} {
		if !slices.Contains(my.Args, want) {
			t.Errorf("mysqld args %v lack %s", my.Args, want)
		}
	}
	mounts := func(c corev1.Container, path string) string {
		for _, m := range c.VolumeMounts {
			if m.MountPath == path {
				return m.Name
			}
		}
		return ""
	}
	for _, path := range []string{"/var/run/mysqld", "/etc/mysqld-tls"} {
		if v := mounts(my, path); v == "" || mounts(proxy, path) != v {
			t.Errorf("%s: mysqld mounts %q, the proxy %q", path, v, mounts(proxy, path))
		}
	}
	if mounts(certs, "/etc/mysqld-tls") != mounts(my, "/etc/mysqld-tls") ||
		!slices.Contains(certs.Args, "-hosts=localhost") {
		t.Errorf("mysqld's certificate: %v %v", certs.Args, certs.VolumeMounts)
	}
	for _, c := range []corev1.Container{proxy, certs} {
		if c.SecurityContext == nil || c.SecurityContext.RunAsUser == nil || *c.SecurityContext.RunAsUser != 999 {
			t.Errorf("%s does not run as the mysql user (999): %+v", c.Name, c.SecurityContext)
		}
	}
}

// Under a vcluster a session names its ServiceAccount's host copy, so the
// instance's localiam and STS hold that service, and grant it what the
// association grants, beside the association's own name for its static keys.
func TestSessionsUnderAVClusterAreHeldByTheirHostName(t *testing.T) {
	f, r := iamTestFile()
	in := Instance{SessionKey: testSessionKey, SessionServices: map[string]string{
		f.PodIdentity[0].Key(): "host.api-x-app-x-vc",
	}}
	data, specs, err := localiamData(in, f, r, iamTestKeys(), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	p := string(data[principalsFile])
	if !strings.Contains(p, `{"service":"host.api-x-app-x-vc"}`) || !strings.Contains(p, `"service":"app.api"`) {
		t.Errorf("principals %s: want the session's host name and the key's own", p)
	}
	if string(specs["host.api-x-app-x-vc.yaml"]) != string(specs["app.api.yaml"]) {
		t.Errorf("the session's spec %s, want the association's %s", specs["host.api-x-app-x-vc.yaml"], specs["app.api.yaml"])
	}
	sts := instanceSTSPrincipals(in, f, iamTestKeys())
	if !slices.ContainsFunc(sts, func(l localiamPrincipal) bool { return l.Service == "host.api-x-app-x-vc" }) {
		t.Errorf("instance STS principals %v: want the session's host name", sts)
	}
	if got := instanceSTSPrincipals(Instance{}, f, iamTestKeys()); slices.ContainsFunc(got,
		func(l localiamPrincipal) bool { return l.AccessKeyID == "" }) {
		t.Errorf("with no session key, a keyless STS principal: %v", got)
	}
}
