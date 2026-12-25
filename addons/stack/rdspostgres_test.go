// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kindstack-io/kind-aws/addons/config"
)

func testPostgres(version string) config.RDS {
	return config.RDS{
		Endpoint: "pg-db.abc123.us-east-1.rds.amazonaws.com", Engine: "postgres", Version: version,
		MasterUsername: "postgres", MasterPassword: "x", Storage: "1Gi", Port: 5432, DBName: "app",
		Parameters: map[string]string{"work_mem": "8MB", "rds.force_ssl": "1"},
	}
}

func pgParts(t *testing.T, objs []runtimeObject, r config.RDS) (*appsv1.StatefulSet, *corev1.Secret) {
	t.Helper()
	var sts *appsv1.StatefulSet
	var secret *corev1.Secret
	for _, o := range objs {
		switch v := o.(type) {
		case *appsv1.StatefulSet:
			sts = v
		case *corev1.Secret:
			if v.Name == r.ServiceName() {
				secret = v
			}
		}
	}
	if sts == nil || secret == nil {
		t.Fatal("no StatefulSet or Secret")
	}
	return sts, secret
}

func envOf(c corev1.Container, name string) string {
	for _, e := range c.Env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

// A Postgres instance without IAM authentication: the pinned image, the master
// user as the bootstrap user, db_name, the parameter group as settings (not
// rds.*, which are RDS's), rds_iam created at init, and the port open.
func TestPostgresInstance(t *testing.T) {
	r := testPostgres("16.4")
	sts, secret := pgParts(t, rdsObjects(DefaultInstance(), r), r)
	pg := sts.Spec.Template.Spec.Containers[0]
	if pg.Image != "postgres:16.16" || envOf(pg, "POSTGRES_USER") != "postgres" || envOf(pg, "POSTGRES_DB") != "app" {
		t.Errorf("image %s env %v", pg.Image, pg.Env)
	}
	if !slices.Equal(pg.Args, []string{"-c", "work_mem=8MB"}) {
		t.Errorf("args %v", pg.Args)
	}
	if secret.StringData[pgRolesScript] != "CREATE ROLE rds_iam;\n" {
		t.Errorf("init script %q", secret.StringData[pgRolesScript])
	}
	if len(pg.Ports) != 1 || pg.Ports[0].ContainerPort != 5432 || len(sts.Spec.Template.Spec.Containers) != 1 {
		t.Errorf("ports %v, containers %d", pg.Ports, len(sts.Spec.Template.Spec.Containers))
	}
	r.DBName = ""
	sts, _ = pgParts(t, rdsObjects(DefaultInstance(), r), r)
	if db := envOf(sts.Spec.Template.Spec.Containers[0], "POSTGRES_DB"); db != "postgres" {
		t.Errorf("without db_name the image creates %q; RDS creates only postgres", db)
	}
}

// With IAM authentication Postgres listens on its socket only, shared with the
// proxy; rds_iam members log in there by peer as the proxy's OS user (trust on
// 14 and 15, whose pg_ident.conf cannot name +rds_iam), everyone else by
// password; the proxy runs as that user with postgres's group.
func TestPostgresIAMInstance(t *testing.T) {
	f, _ := iamTestFile()
	for version, iamLine := range map[string]string{
		"16": "local all +rds_iam peer map=rds_iam\n", "18": "local all +rds_iam peer map=rds_iam\n",
		"14": "local all +rds_iam trust\n", "15": "local all +rds_iam trust\n",
	} {
		r := testPostgres(version)
		r.IAMDatabaseAuthenticationEnabled, r.ResourceID = true, iamResource
		r.Parameters = nil
		f.RDS = []config.RDS{r}
		objs, err := withLocalIAM(DefaultInstance(), f, r, iamTestKeys(), "", rdsObjects(DefaultInstance(), r))
		if err != nil {
			t.Fatal(err)
		}
		sts, secret := pgParts(t, objs, r)
		hba := secret.StringData[pgHBAKey]
		if !strings.Contains(hba, iamLine) || !strings.HasSuffix(hba, "local all all scram-sha-256\n") ||
			strings.Index(hba, "+rds_iam") > strings.Index(hba, "local all all") {
			t.Errorf("%s: pg_hba.conf\n%s", version, hba)
		}
		if secret.StringData[pgIdentKey] != "rds_iam nobody +rds_iam\n" {
			t.Errorf("pg_ident.conf %q", secret.StringData[pgIdentKey])
		}
		spec := sts.Spec.Template.Spec
		cs := map[string]corev1.Container{}
		for _, c := range spec.Containers {
			cs[c.Name] = c
		}
		pg, proxy := cs["postgres"], cs["localiam-proxy"]
		if !slices.Contains(pg.Args, "listen_addresses=") || !slices.Contains(pg.Args, "unix_socket_permissions=0770") ||
			len(pg.Ports) != 0 {
			t.Errorf("%s: postgres args %v ports %v", version, pg.Args, pg.Ports)
		}
		if sc := proxy.SecurityContext; sc == nil || *sc.RunAsUser != 65534 || *sc.RunAsGroup != 999 {
			t.Errorf("%s: proxy runs as %+v", version, sc)
		}
		wantForce := version != "14"
		if got := slices.Contains(proxy.Args, "-pg-force-ssl"); got != wantForce {
			t.Errorf("%s: -pg-force-ssl %v, want %v", version, got, wantForce)
		}
		for _, a := range []string{
			"-pg-backend-socket=/var/run/postgresql/.s.PGSQL.5432", "-pg-host=" + r.Endpoint, "-pg-port=5432",
			"-pg-tls-cert=" + rdsTLSDir + "/tls.crt",
		} {
			if !slices.Contains(proxy.Args, a) {
				t.Errorf("%s: proxy args %v lack %s", version, proxy.Args, a)
			}
		}
		if len(spec.InitContainers) != 0 || cs["localiam-server"].Name == "" {
			t.Errorf("%s: init containers %v, server %v", version, spec.InitContainers, cs["localiam-server"].Name)
		}
		shared := 0
		for _, c := range []corev1.Container{pg, proxy} {
			for _, m := range c.VolumeMounts {
				if m.Name == pgSocketVolume && m.MountPath == pgSocketDir {
					shared++
				}
			}
		}
		if shared != 2 {
			t.Errorf("%s: the socket directory is shared by %d containers", version, shared)
		}
	}
}

// Without IAM authentication Postgres serves TLS itself on the instance's port,
// from the instance's CA for the endpoint name, with the key root's, group
// postgres's and 0640; rds.force_ssl (RDS's default from 15) refuses a client
// without TLS, after the pod's own socket and loopback.
func TestPostgresServesTLS(t *testing.T) {
	for _, tc := range []struct {
		version, force string
		reject         bool
	}{
		{"16", "", true}, {"15", "", true}, {"14", "", false}, {"16", "0", false}, {"14", "1", true},
	} {
		r := testPostgres(tc.version)
		r.Parameters = map[string]string{}
		if tc.force != "" {
			r.Parameters["rds.force_ssl"] = tc.force
		}
		objs := withPostgresTLS(DefaultInstance(), r, rdsObjects(DefaultInstance(), r))
		cert, ok := objs[0].(*unstructured.Unstructured)
		if !ok || cert.GetKind() != "Certificate" {
			t.Fatalf("first object %T, want the Certificate", objs[0])
		}
		if names, _, _ := unstructured.NestedStringSlice(
			cert.Object,
			"spec",
			"dnsNames",
		); !slices.Contains(
			names,
			r.Endpoint,
		) {
			t.Errorf("certificate names %v lack %s", names, r.Endpoint)
		}
		sts, secret := pgParts(t, objs, r)
		hba := secret.StringData[pgHBAKey]
		reject := strings.Index(hba, "hostnossl all all all reject\n")
		if (reject >= 0) != tc.reject || !strings.HasSuffix(hba, "host all all all scram-sha-256\n") ||
			(reject >= 0 && reject < strings.Index(hba, "host all all ::1/128 trust")) {
			t.Errorf("%s force=%q: pg_hba.conf\n%s", tc.version, tc.force, hba)
		}
		spec := sts.Spec.Template.Spec
		pg := spec.Containers[0]
		for _, a := range []string{
			"ssl=on", "ssl_cert_file=" + pgTLSDir + "/tls.crt", "ssl_key_file=" + pgTLSDir + "/tls.key",
			"hba_file=" + pgAuthDir + "/" + pgHBAKey,
		} {
			if !slices.Contains(pg.Args, a) {
				t.Errorf("args %v lack %s", pg.Args, a)
			}
		}
		if len(pg.Ports) != 1 || len(spec.Containers) != 1 {
			t.Errorf("ports %v containers %d: Postgres keeps its port, with no proxy", pg.Ports, len(spec.Containers))
		}
		if sc := spec.SecurityContext; sc == nil || sc.FSGroup == nil || *sc.FSGroup != 999 {
			t.Errorf("pod security context %+v, want fsGroup 999", sc)
		}
		var tls *corev1.SecretVolumeSource
		for _, v := range spec.Volumes {
			if v.Secret != nil && v.Secret.SecretName == rdsTLSSecret(r) {
				tls = v.Secret
			}
		}
		if tls == nil || tls.DefaultMode == nil || *tls.DefaultMode != 0o640 {
			t.Errorf("TLS volume %+v, want mode 0640", tls)
		}
	}
}

// Any Postgres instance needs the instance's CA now; MySQL without IAM does not.
func TestPostgresNeedsTheCA(t *testing.T) {
	f := &config.File{RDS: []config.RDS{testPostgres("16")}}
	if !f.ServicesNeedCA() {
		t.Error("a Postgres instance without IAM needs no CA")
	}
	f.RDS[0].Engine = "mysql"
	if f.ServicesNeedCA() {
		t.Error("MySQL without IAM needs the CA")
	}
}
