// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/blairham/kind-aws/internal/config"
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
		"-mysql-backend-user=admin", "-mysql-backend-user-password-login",
		"-mysql-tls-cert=/etc/localiam-tls/tls.crt", "-mysql-tls-key=/etc/localiam-tls/tls.key",
	} {
		if !slices.Contains(proxy.Args, want) {
			t.Errorf("proxy args %v lack %s", proxy.Args, want)
		}
	}
	if len(proxy.VolumeMounts) != 1 || proxy.VolumeMounts[0].MountPath != rdsTLSDir {
		t.Errorf("proxy mounts %v, want the certificate at %s", proxy.VolumeMounts, rdsTLSDir)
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
	if got := string(specs.Data["app.api.yaml"]); !strings.Contains(got, `"dbUser":"app_user"`) {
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
// service and no key, whatever keys it is given: a session is the only
// credential an instance accepts.
func TestAKindAWSInstanceHoldsServicesNotKeys(t *testing.T) {
	f, r := iamTestFile()
	data, specs, err := localiamData(f, r, iamTestKeys(), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data[principalsFile]), `[{"service":"app.api"},{"service":"app.s3-only"}]`; got != want {
		t.Errorf("principals %s, want %s", got, want)
	}
	if len(specs) != 2 || string(data[sessionKeyFile]) != testSessionKey {
		t.Errorf("specs %v, session key %q", specs, data[sessionKeyFile])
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
