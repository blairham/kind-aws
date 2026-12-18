// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/blairham/kind-aws/internal/config"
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
