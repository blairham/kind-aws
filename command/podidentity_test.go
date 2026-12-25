// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

// The flags and -f declare the same association, in kind-aws.yml's shape.
func TestCreateFlagsAndFileDeclareTheSameAssociation(t *testing.T) {
	want := config.Association{
		Namespace: "vc", ServiceAccount: "sync-x-app-x-vc", RoleARN: "arn:aws:iam::111122223333:role/sync",
		S3:  &config.S3Access{Read: []string{"a"}, Write: []string{"b"}},
		RDS: &config.RDSAccess{Connect: []string{"arn:aws:rds-db:us-east-1:111122223333:dbuser:*/app"}},
	}
	flags := PodIdentityCreateOptions{
		Namespace: want.Namespace, ServiceAccount: want.ServiceAccount, RoleARN: want.RoleARN,
		S3Read: []string{"a"}, S3Write: []string{"b"}, RDSConnect: want.RDS.Connect,
	}
	got, err := flags.association()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("from flags: %+v, %v", got, err)
	}
	path := filepath.Join(t.TempDir(), "a.yml")
	yml := "namespace: vc\nserviceAccount: sync-x-app-x-vc\nroleArn: arn:aws:iam::111122223333:role/sync\n" +
		"s3: {read: [a], write: [b]}\nrds: {connect: ['arn:aws:rds-db:us-east-1:111122223333:dbuser:*/app']}\n"
	if werr := os.WriteFile(path, []byte(yml), 0o600); werr != nil {
		t.Fatal(werr)
	}
	got, err = (&PodIdentityCreateOptions{File: path}).association()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("from -f: %+v, %v", got, err)
	}
	// A grant-less association has no empty grant sections.
	got, _ = (&PodIdentityCreateOptions{Namespace: "n", ServiceAccount: "s", RoleARN: "r"}).association()
	if got.S3 != nil || got.RDS != nil {
		t.Fatalf("no grants: %+v", got)
	}
}

func TestCreateFileRefusesOtherFlagsAndUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.yml")
	if err := os.WriteFile(path, []byte("namespace: vc\nserviceAccount: s\nroleArn: r\nbucket: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&PodIdentityCreateOptions{File: path}).association(); err == nil {
		t.Error("an unknown key in -f was accepted")
	}
	_, err := (&PodIdentityCreateOptions{File: path, S3Read: []string{"x"}}).association()
	if err == nil || !strings.Contains(err.Error(), "-f declares the whole association") {
		t.Errorf("-f with a flag: %v", err)
	}
}

func TestListFiltersAndDescribesAsEKS(t *testing.T) {
	cfg := &podidentity.Config{Region: "us-west-2", Associations: []podidentity.Association{
		{ID: "a-2", Namespace: "vc", ServiceAccount: "b", RoleARN: "arn:aws:iam::111122223333:role/b", Runtime: true},
		{ID: "a-1", Namespace: "vc", ServiceAccount: "a", RoleARN: "arn:aws:iam::111122223333:role/a", Runtime: true},
		{ID: "a-3", Namespace: "app", ServiceAccount: "a", RoleARN: "arn:aws:iam::111122223333:role/c"},
	}}
	ids := func(l []associationJSON) (out []string) {
		for _, a := range l {
			out = append(out, a.AssociationID)
		}
		return out
	}
	if got := ids(filterAssociations(cfg, "dev", "", "")); !reflect.DeepEqual(got, []string{"a-3", "a-1", "a-2"}) {
		t.Errorf("all, sorted: %v", got)
	}
	if got := ids(filterAssociations(cfg, "dev", "vc", "")); !reflect.DeepEqual(got, []string{"a-1", "a-2"}) {
		t.Errorf("-namespace vc: %v", got)
	}
	if got := ids(filterAssociations(cfg, "dev", "", "a")); !reflect.DeepEqual(got, []string{"a-3", "a-1"}) {
		t.Errorf("-service-account a: %v", got)
	}
	if got := filterAssociations(cfg, "dev", "none", ""); got == nil || len(got) != 0 {
		t.Errorf("no match must list nothing, as [] in JSON: %#v", got)
	}
	d := filterAssociations(cfg, "dev", "app", "")[0]
	if d.AssociationARN != "arn:aws:eks:us-west-2:111122223333:podidentityassociation/dev/a-3" || d.Runtime {
		t.Errorf("described as %+v", d)
	}
}
