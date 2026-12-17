// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/podidentity"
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

// A re-install keeps every association's keys and id, declared or made at
// run time, and marks which is which; a new association gets fresh ones.
func TestSharedConfigKeepsKeysAndIDs(t *testing.T) {
	prev := &podidentity.Config{Associations: []podidentity.Association{
		{
			ID: "a-declared", Namespace: "app", ServiceAccount: "api", RoleARN: role("api"),
			Keys: podidentity.Keys{AccessKeyID: "ASIAAPI", SecretAccessKey: "s1"},
		},
		{
			ID: "a-runtime", Namespace: "vc", ServiceAccount: "sync", RoleARN: role("sync"), Runtime: true,
			Keys: podidentity.Keys{AccessKeyID: "ASIASYNC", SecretAccessKey: "s2"},
		},
	}}
	c := &kube.Client{CS: fake.NewClientset(podIdentitySecret(t, prev))}
	runtime := []config.Association{{Namespace: "vc", ServiceAccount: "sync", RoleARN: role("sync")}}
	f := withRuntime(&config.File{Region: "us-east-1", PodIdentity: []config.Association{
		{Namespace: "app", ServiceAccount: "api", RoleARN: role("api")},
		{Namespace: "app", ServiceAccount: "new", RoleARN: role("new")},
	}}, runtime)
	cfg, err := sharedConfig(context.Background(), c, f, runtime)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		id, key string
		runtime bool
	}{
		"app/api": {"a-declared", "ASIAAPI", false},
		"vc/sync": {"a-runtime", "ASIASYNC", true},
	}
	for k, w := range want {
		ns, sa, _ := strings.Cut(k, "/")
		a, ok := cfg.Find(ns, sa)
		if !ok {
			t.Fatalf("%s is missing", k)
		}
		if a.ID != w.id || a.AccessKeyID != w.key || a.Runtime != w.runtime {
			t.Errorf("%s = id %s key %s runtime %v, want %+v", k, a.ID, a.AccessKeyID, a.Runtime, w)
		}
	}
	n, ok := cfg.Find("app", "new")
	if !ok || !strings.HasPrefix(n.ID, "a-") || n.AccessKeyID == "" || n.Runtime {
		t.Errorf("a new association = %+v, want a fresh id and keys", n)
	}
	if !reflect.DeepEqual(cfg.Runtime, runtime) {
		t.Errorf("Runtime = %+v, want %+v", cfg.Runtime, runtime)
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

func lease(holder string, renewed time.Time) *coordinationv1.Lease {
	secs := int32(60)
	t := metav1.NewMicroTime(renewed)
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: associationsLease, Namespace: Namespace},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &secs, RenewTime: &t},
	}
}

func TestLeaseExpiry(t *testing.T) {
	now := time.Now()
	if leaseExpired(lease("a", now.Add(-30*time.Second)), now) {
		t.Error("a lease renewed 30s ago for 60s has expired")
	}
	if !leaseExpired(lease("a", now.Add(-61*time.Second)), now) {
		t.Error("a lease renewed 61s ago for 60s has not expired")
	}
}

// The lease is taken when free, taken over when its holder's time ran out,
// and gone once released.
func TestAcquireTakesAFreeOrExpiredLease(t *testing.T) {
	ctx := context.Background()
	for name, cs := range map[string]*fake.Clientset{
		"free":    fake.NewClientset(),
		"expired": fake.NewClientset(lease("dead", time.Now().Add(-time.Hour))),
	} {
		c := &kube.Client{CS: cs}
		release, err := acquire(ctx, io.Discard, c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		l, err := cs.CoordinationV1().Leases(Namespace).Get(ctx, associationsLease, metav1.GetOptions{})
		if err != nil || deref(l.Spec.HolderIdentity) == "dead" || leaseExpired(l, time.Now()) {
			t.Fatalf("%s: lease after acquire = %+v, %v", name, l, err)
		}
		release()
		if _, err := cs.CoordinationV1().Leases(Namespace).Get(ctx, associationsLease, metav1.GetOptions{}); err == nil {
			t.Fatalf("%s: the lease is still there after release", name)
		}
	}
}

// A live holder's lease is waited for, not taken.
func TestAcquireWaitsForALiveHolder(t *testing.T) {
	cs := fake.NewClientset(lease("alive", time.Now()))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := acquire(ctx, io.Discard, &kube.Client{CS: cs}); err == nil {
		t.Fatal("acquire took a lease another holder has")
	}
	l, err := cs.CoordinationV1().Leases(Namespace).Get(context.Background(), associationsLease, metav1.GetOptions{})
	if err != nil || deref(l.Spec.HolderIdentity) != "alive" {
		t.Fatalf("the holder's lease = %+v, %v", l, err)
	}
}
