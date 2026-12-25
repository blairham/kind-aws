// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

func role(n string) string { return "arn:aws:iam::111122223333:role/" + n }

// podIdentitySecret is the pod-identity Secret holding cfg.
func podIdentitySecret(t *testing.T, cfg *podidentity.Config) *corev1.Secret {
	t.Helper()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: PodIdentitySecret, Namespace: Namespace},
		Data:       map[string][]byte{"config.json": b},
	}
}

// v050Config is a pod-identity Secret as kind-aws 0.5.0 wrote it, with a
// static key pair per association.
const v050Config = `{
  "region": "us-east-1", "clusterName": "dev", "sessionKey": "` + testSessionKey + `",
  "admin": {"accessKeyId": "KINDAWSADMIN00000000", "secretAccessKey": "admin-secret"},
  "associations": [
    {"accessKeyId": "ASIAKINDAWSAPI", "secretAccessKey": "static-api", "associationId": "a-declared",
     "namespace": "app", "serviceAccount": "api", "roleArn": "arn:aws:iam::111122223333:role/api"},
    {"accessKeyId": "ASIAKINDAWSSYNC", "secretAccessKey": "static-sync", "associationId": "a-runtime",
     "namespace": "vc", "serviceAccount": "sync", "roleArn": "arn:aws:iam::111122223333:role/sync", "runtime": true}
  ],
  "runtime": [{"namespace": "vc", "serviceAccount": "sync", "roleArn": "arn:aws:iam::111122223333:role/sync"}]
}`

// A re-install keeps every association's id, declared or made at run time,
// and marks which is which; a new association gets a fresh one. The session
// key and the S3 admin's keys stay, so every credential a pod holds does.
func TestSharedConfigKeepsIDsAndTheSessionKey(t *testing.T) {
	c := &kube.Client{CS: fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: PodIdentitySecret, Namespace: Namespace},
		Data:       map[string][]byte{"config.json": []byte(v050Config)},
	})}
	runtime := []config.Association{{Namespace: "vc", ServiceAccount: "sync", RoleARN: role("sync")}}
	f := withRuntime(&config.File{
		Region: "us-east-1", S3: &config.S3{Port: 8333},
		PodIdentity: []config.Association{
			{Namespace: "app", ServiceAccount: "api", RoleARN: role("api")},
			{Namespace: "app", ServiceAccount: "new", RoleARN: role("new")},
		},
	}, runtime)
	cfg, err := sharedConfig(context.Background(), c, f, runtime)
	if err != nil {
		t.Fatal(err)
	}
	for k, w := range map[string]struct {
		id      string
		runtime bool
	}{"app/api": {"a-declared", false}, "vc/sync": {"a-runtime", true}} {
		ns, sa, _ := strings.Cut(k, "/")
		if a, ok := cfg.Find(ns, sa); !ok || a.ID != w.id || a.Runtime != w.runtime {
			t.Errorf("%s = %+v, want %+v", k, a, w)
		}
	}
	n, ok := cfg.Find("app", "new")
	if !ok || !strings.HasPrefix(n.ID, "a-") || n.Runtime {
		t.Errorf("a new association = %+v, want a fresh id", n)
	}
	if !reflect.DeepEqual(cfg.Runtime, runtime) {
		t.Errorf("Runtime = %+v, want %+v", cfg.Runtime, runtime)
	}
	if cfg.SessionKey != testSessionKey || cfg.Admin == nil || cfg.Admin.SecretAccessKey != "admin-secret" {
		t.Errorf("session key %q, admin %+v: not the cluster's", cfg.SessionKey, cfg.Admin)
	}
}

// An install over a 0.5.0 cluster leaves no association's static key
// anywhere: not in the config it stores, and not with a verifier
// (kind-aws#65).
func TestAnInstallRemovesTheStaticKeys(t *testing.T) {
	c := &kube.Client{CS: fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: PodIdentitySecret, Namespace: Namespace},
		Data:       map[string][]byte{"config.json": []byte(v050Config)},
	})}
	f, _ := iamTestFile()
	f.S3 = &config.S3{Buckets: []string{"data"}, Port: 8333, Storage: "1Gi"}
	runtime := []config.Association{{Namespace: "vc", ServiceAccount: "sync", RoleARN: role("sync")}}
	_, objs := associationObjects(t, c, withRuntime(f, runtime), runtime)
	seen := 0
	for _, o := range objs {
		s, ok := o.(*corev1.Secret)
		if !ok {
			continue
		}
		for k, v := range s.Data {
			seen++
			if b := string(v); strings.Contains(b, "ASIA") || strings.Contains(b, "static-") {
				t.Errorf("Secret %s's %s holds an association's static key: %s", s.Name, k, b)
			}
			if k != principalsFile {
				continue
			}
			want := `[{"service":"app.api"},{"service":"app.s3-only"},{"service":"vc.sync"}]`
			if string(v) != want {
				t.Errorf("Secret %s's principals are %s, want %s", s.Name, v, want)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no Secret was looked at")
	}
}

// An association that moves between kind-aws.yml and pod-identity create is
// a new association, as deleting and creating one is on EKS.
func TestSharedConfigNewIDWhenTheKindChanges(t *testing.T) {
	prev := &podidentity.Config{Associations: []podidentity.Association{
		{ID: "a-runtime", Namespace: "app", ServiceAccount: "api", RoleARN: role("api"), Runtime: true},
	}}
	c := &kube.Client{CS: fake.NewClientset(podIdentitySecret(t, prev))}
	f := &config.File{PodIdentity: []config.Association{{Namespace: "app", ServiceAccount: "api", RoleARN: role("api")}}}
	cfg, err := sharedConfig(context.Background(), c, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Associations[0]; a.ID == "a-runtime" || a.Runtime {
		t.Fatalf("now declared: %+v, want a new id and not runtime", a)
	}
}

func TestWithRuntimeLeavesTheFileAlone(t *testing.T) {
	f := &config.File{PodIdentity: make([]config.Association, 1, 4)}
	f.PodIdentity[0] = config.Association{Namespace: "app", ServiceAccount: "api"}
	m := withRuntime(f, []config.Association{{Namespace: "vc", ServiceAccount: "sync"}})
	if len(f.PodIdentity) != 1 || len(m.PodIdentity) != 2 || m.PodIdentity[1].Namespace != "vc" {
		t.Fatalf("file %+v, merged %+v", f.PodIdentity, m.PodIdentity)
	}
	// The spare capacity must not be shared: a second merge would overwrite
	// the first's runtime association.
	m2 := withRuntime(f, []config.Association{{Namespace: "other", ServiceAccount: "x"}})
	if m.PodIdentity[1].Namespace != "vc" || m2.PodIdentity[1].Namespace != "other" {
		t.Fatalf("merges share storage: %+v, %+v", m.PodIdentity, m2.PodIdentity)
	}
}

func associationsNow() *podidentity.Config {
	return &podidentity.Config{
		Associations: []podidentity.Association{
			{ID: "a-declared", Namespace: "app", ServiceAccount: "api", RoleARN: role("api")},
			{ID: "a-runtime", Namespace: "vc", ServiceAccount: "sync", RoleARN: role("sync"), Runtime: true},
			{ID: "a-runtime2", Namespace: "vc", ServiceAccount: "other", RoleARN: role("other"), Runtime: true},
		},
		Runtime: []config.Association{
			{Namespace: "vc", ServiceAccount: "sync", RoleARN: role("sync")},
			{Namespace: "vc", ServiceAccount: "other", RoleARN: role("other")},
		},
	}
}

func TestCreateAddsAndRefusesASecond(t *testing.T) {
	now := associationsNow()
	got, err := Create(config.Association{Namespace: "vc", ServiceAccount: "new", RoleARN: role("new")})(now, now.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[2].ServiceAccount != "new" {
		t.Fatalf("runtime after create = %+v", got)
	}
	for _, sa := range []struct{ ns, sa, id string }{{"app", "api", "a-declared"}, {"vc", "sync", "a-runtime"}} {
		_, err := Create(config.Association{Namespace: sa.ns, ServiceAccount: sa.sa, RoleARN: role("x")})(
			associationsNow(), associationsNow().Runtime,
		)
		if err == nil || !strings.Contains(err.Error(), "already has an association ("+sa.id) {
			t.Errorf("a second association for %s/%s: %v", sa.ns, sa.sa, err)
		}
	}
}

func TestDeleteRemovesOnlyARuntimeAssociation(t *testing.T) {
	now := associationsNow()
	got, err := Delete("a-runtime")(now, now.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ServiceAccount != "other" {
		t.Fatalf("runtime after delete = %+v, want only vc/other", got)
	}
	now = associationsNow()
	if _, err := Delete(
		"a-declared",
	)(
		now,
		now.Runtime,
	); err == nil ||
		!strings.Contains(err.Error(), "declared in kind-aws.yml") {
		t.Errorf("deleting a declared association: %v", err)
	}
	if _, err := Delete(
		"a-none",
	)(
		now,
		now.Runtime,
	); err == nil ||
		!strings.Contains(err.Error(), "no association a-none") {
		t.Errorf("deleting an unknown id: %v", err)
	}
}

// Install refuses a file that now declares what pod-identity create made,
// naming the id to delete, rather than choosing between the two.
func TestInstallRefusesADeclaredDuplicateOfARuntimeAssociation(t *testing.T) {
	c := &kube.Client{CS: fake.NewClientset(podIdentitySecret(t, associationsNow()))}
	f := &config.File{PodIdentity: []config.Association{{Namespace: "vc", ServiceAccount: "sync", RoleARN: role("x")}}}
	_, err := runtimeFor(context.Background(), c, f)
	if err == nil || !strings.Contains(err.Error(), "pod-identity delete -association-id a-runtime") {
		t.Fatalf("runtimeFor = %v, want the duplicate refused", err)
	}
	f.PodIdentity[0].ServiceAccount = "elsewhere"
	runtime, err := runtimeFor(context.Background(), c, f)
	if err != nil || len(runtime) != 2 {
		t.Fatalf("runtimeFor = %+v, %v, want both runtime associations", runtime, err)
	}
}

// What install records is what a runtime change applies from: it must come
// back as it was written.
func TestStoredConfigRoundTrips(t *testing.T) {
	f := twoRDS()
	f.Name, f.Region = "dev", "us-east-1"
	f.S3 = &config.S3{Buckets: []string{"b"}, Port: 8333, Storage: "50Gi"}
	f.PodIdentity = []config.Association{{
		Namespace: "app", ServiceAccount: "api", RoleARN: role("api"),
		S3: &config.S3Access{Read: []string{"b"}}, RDS: &config.RDSAccess{Connect: []string{"x"}},
	}}
	b, err := json.Marshal(storedConfig{File: f, Image: "kind-aws:dev", ImageID: "sha256:1"})
	if err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: ClusterConfigSecret, Namespace: Namespace},
		Data:       map[string][]byte{"config.json": b},
	})
	got, o, err := loadClusterConfig(context.Background(), &kube.Client{CS: cs})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, f) || o.Image != "kind-aws:dev" || o.ImageID != "sha256:1" {
		t.Fatalf("loaded %+v %+v, want %+v", got, o, f)
	}
}

// A cluster with no record of an install is refused, saying whether it is
// an older kind-aws cluster or not one at all.
func TestNoRecordIsRefused(t *testing.T) {
	ctx := context.Background()
	_, _, err := loadClusterConfig(ctx, &kube.Client{CS: fake.NewClientset()})
	if !errors.Is(err, ErrNoPodIdentity) || !strings.Contains(err.Error(), "services instance") {
		t.Errorf("not a kind-aws cluster: %v", err)
	}
	cs := fake.NewClientset(podIdentitySecret(t, &podidentity.Config{}))
	_, _, err = loadClusterConfig(ctx, &kube.Client{CS: cs})
	if !errors.Is(err, ErrNoPodIdentity) || !strings.Contains(err.Error(), "run kind-aws install once") {
		t.Errorf("an older kind-aws cluster: %v", err)
	}
}
