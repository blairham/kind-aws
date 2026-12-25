// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"strings"
	"testing"
)

const (
	iamDB    = "app-db.abc123.us-east-1.rds.amazonaws.com"
	iamRes   = "db-ABCDEFGHIJKLMNOPQRSTUVWXY1"
	iamOther = "other-db.abc123.us-east-1.rds.amazonaws.com"
)

func iamFile(iam bool, connect ...string) string {
	b := "name: t\nrds:\n  - endpoint: " + iamDB + "\n    version: \"8.4\"\n    masterUsername: admin\n" +
		"    masterPassword: x\n    resourceId: " + iamRes + "\n"
	if iam {
		b += "    iamDatabaseAuthenticationEnabled: true\n"
	}
	b += "  - endpoint: " + iamOther + "\n    version: \"8.4\"\n    masterUsername: admin\n    masterPassword: x\n" +
		"    iamDatabaseAuthenticationEnabled: true\n"
	b += "podIdentity:\n  - namespace: app\n    serviceAccount: api\n    roleArn: arn:aws:iam::111122223333:role/api\n"
	if len(connect) > 0 {
		b += "    rds:\n      connect:\n"
		for _, c := range connect {
			b += "        - " + c + "\n"
		}
	}
	return b
}

func arn(res, user string) string {
	return "arn:aws:rds-db:us-east-1:111122223333:dbuser:" + res + "/" + user
}

// A role's rds-db:connect resources, copied from its IAM policy, grant the
// db user they name on the instance whose resource id they name, and nothing
// on another instance.
func TestRDSConnectUserFollowsTheResource(t *testing.T) {
	f, err := load(t, iamFile(true, arn(iamRes, "app_user")))
	if err != nil {
		t.Fatal(err)
	}
	a := f.PodIdentity[0]
	if u := f.RDSConnectUsers(a, f.RDS[0]); !slices.Equal(u, []string{"app_user"}) {
		t.Errorf("instance named by the ARN: %q, want app_user", u)
	}
	if u := f.RDSConnectUsers(a, f.RDS[1]); u != nil {
		t.Errorf("another instance: granted %q", u)
	}
	// A * resource id grants every IAM instance; a * user, every user.
	f, err = load(t, iamFile(true, arn("*", "app_user"), arn(iamRes, "*")))
	if err != nil {
		t.Fatal(err)
	}
	a = f.PodIdentity[0]
	if u := f.RDSConnectUsers(a, f.RDS[0]); !slices.Equal(u, []string{"*"}) {
		t.Errorf("with a * user: %q", u)
	}
	if u := f.RDSConnectUsers(a, f.RDS[1]); !slices.Equal(u, []string{"app_user"}) {
		t.Errorf("through a * resource id: %q", u)
	}
	// One role, several users on one instance, as one policy may name them
	// (kind-aws#53).
	f, err = load(t, iamFile(true, arn(iamRes, "orders_app"), arn(iamRes, "orders_migrator"), arn(iamRes, "orders_app")))
	if err != nil {
		t.Fatal(err)
	}
	if u := f.RDSConnectUsers(f.PodIdentity[0], f.RDS[0]); !slices.Equal(u, []string{"orders_app", "orders_migrator"}) {
		t.Errorf("two users: %q", u)
	}
	// Another region's resource grants nothing here.
	f, err = load(t, iamFile(true, "arn:aws:rds-db:eu-west-1:111122223333:dbuser:"+iamRes+"/app_user"))
	if err != nil {
		t.Fatal(err)
	}
	a = f.PodIdentity[0]
	if u := f.RDSConnectUsers(a, f.RDS[0]); u != nil {
		t.Errorf("another region granted %q", u)
	}
}

func TestRDSAccessIsValidated(t *testing.T) {
	for _, tc := range []struct{ name, file, want string }{
		{"not an rds-db ARN", iamFile(true, "arn:aws:rds:us-east-1:111122223333:db:app-db"), "not an rds-db:connect"},
		{"partial wildcard", iamFile(true, arn(iamRes, "app_*")), "wildcard"},
		{"unknown resource id", iamFile(true, arn("db-NOSUCHINSTANCE", "u")), "no rds instance has resourceId"},
		{"instance without IAM", iamFile(false, arn(iamRes, "u")), "does not have iamDatabaseAuthenticationEnabled"},
		{"no IAM instance at all", strings.ReplaceAll(iamFile(false, arn("*", "u")),
			"    iamDatabaseAuthenticationEnabled: true\n", ""), "no rds instance has iamDatabaseAuthenticationEnabled"},
		{"bad resource id", strings.Replace(iamFile(true), iamRes, "cluster-x", 1), "is not a resource id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(t, tc.file)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// A service account has one association, as on EKS: the webhook and the
// agent would otherwise pick one of two roles silently.
func TestAServiceAccountHasOneAssociation(t *testing.T) {
	f := &File{Name: "t", PodIdentity: []Association{
		{Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::1:role/a"},
		{Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::1:role/b"},
	}}
	f.defaults()
	err := f.Validate()
	if err == nil || !strings.Contains(err.Error(), "app/api: the service account has two associations") {
		t.Fatalf("Validate() = %v, want the second association refused", err)
	}
	f.PodIdentity[1].ServiceAccount = "worker"
	if err := f.Validate(); err != nil {
		t.Fatalf("two service accounts: %v", err)
	}
}

// An S3 grant needs the file's S3, unless the association names an S3 of
// its own: a kind-compose project's instance on a kind-aws cluster.
func TestAnS3GrantNeedsAnS3(t *testing.T) {
	f := &File{Name: "t", PodIdentity: []Association{
		{Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::1:role/a", S3: &S3Access{Read: []string{"b"}}},
	}}
	f.defaults()
	if err := f.Validate(); err == nil || !strings.Contains(err.Error(), "no s3: section") {
		t.Fatalf("Validate() = %v, want the grant refused", err)
	}
	f.PodIdentity[0].S3Endpoint = "http://s3.app.svc.cluster.local:8333"
	if err := f.Validate(); err != nil {
		t.Fatalf("with its own S3: %v", err)
	}
}

// An instance with IAM database authentication serves TLS from the CA, so the
// CA comes with it; one without needs none.
func TestIAMInstanceNeedsTheCA(t *testing.T) {
	f := &File{RDS: []RDS{{Endpoint: "db.abc.us-east-1.rds.amazonaws.com"}}}
	if f.NeedsCA() {
		t.Error("an instance without IAM authentication needs no CA")
	}
	f.RDS[0].IAMDatabaseAuthenticationEnabled = true
	if !f.NeedsCA() || !f.ServicesNeedCA() {
		t.Error("an instance with IAM authentication needs the CA")
	}
}
