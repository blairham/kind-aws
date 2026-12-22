// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/kind-aws/internal/kube"
)

// fakeStore is a managed add-on's corefile value.
type fakeStore struct {
	corefile string
	writes   []string
	held     bool
}

func (s *fakeStore) Corefile(context.Context) (string, bool, error) { return s.corefile, s.held, nil }

func (s *fakeStore) SetCorefile(_ context.Context, corefile string) error {
	s.writes = append(s.writes, corefile)
	s.corefile, s.held = corefile, corefile != ""
	return nil
}

func storeRecorded(t *testing.T, cs *fake.Clientset) bool {
	t.Helper()
	_, err := cs.CoreV1().ConfigMaps(kubeSystem).Get(context.Background(), corefileStoreRecord, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

// Through a store (#43), each instance's section goes into the store's
// Corefile, which starts from the one CoreDNS runs; the ConfigMap is the
// store's manager's to write and is never touched; removing one instance
// leaves the other's section; and the last one out hands the store back to
// its default.
func TestSectionsGoIntoTheStore(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset(corefileCM(kindCorefile), coreDNSDeployment(false))
	c := &kube.Client{CS: cs}
	store := &fakeStore{}
	a := Instance{Namespace: "team-a", Corefile: store}
	b := Instance{Namespace: "team-b", Corefile: store}

	if err := corednsRewrite(ctx, io.Discard, c, a, dataEndpoints(twoRDS())); err != nil {
		t.Fatal(err)
	}
	if !store.held || CorefileSection(store.corefile, "team-a") == nil {
		t.Fatalf("team-a's section is not in the store:\n%s", store.corefile)
	}
	if !strings.Contains(store.corefile, "kubernetes cluster.local") {
		t.Errorf("the store's Corefile did not start from the one CoreDNS runs:\n%s", store.corefile)
	}
	if !storeRecorded(t, cs) {
		t.Error("kind-aws giving the store its Corefile was not recorded")
	}
	if err := corednsRewrite(ctx, io.Discard, c, b, dataEndpoints(cacheFile())); err != nil {
		t.Fatal(err)
	}
	if CorefileSection(store.corefile, "team-a") == nil || CorefileSection(store.corefile, "team-b") == nil {
		t.Fatalf("want both sections:\n%s", store.corefile)
	}
	if got := corefileData(t, cs); got != kindCorefile {
		t.Errorf("the ConfigMap was written; the store's manager renders it:\n%s", got)
	}

	// A name team-a owns is refused to team-c before anything is written.
	writes := len(store.writes)
	err := corednsRewrite(ctx, io.Discard, c, Instance{Namespace: "team-c", Corefile: store}, dataEndpoints(twoRDS()))
	if err == nil || !strings.Contains(err.Error(), "team-a") || len(store.writes) != writes {
		t.Errorf("team-c taking team-a's names: %v (%d writes)", err, len(store.writes)-writes)
	}

	bSection := CorefileSection(store.corefile, "team-b")
	if err := corednsRewrite(ctx, io.Discard, c, Instance{Namespace: "team-a", Corefile: store}, nil); err != nil {
		t.Fatal(err)
	}
	if CorefileSection(store.corefile, "team-a") != nil ||
		!slices.Equal(CorefileSection(store.corefile, "team-b"), bSection) {
		t.Fatalf("removing team-a: want only team-b's section, unchanged:\n%s", store.corefile)
	}
	if err := corednsRewrite(ctx, io.Discard, c, Instance{Namespace: "team-b", Corefile: store}, nil); err != nil {
		t.Fatal(err)
	}
	if store.held || store.writes[len(store.writes)-1] != "" {
		t.Errorf("the last instance out left the store holding a Corefile:\n%s", store.corefile)
	}
	if storeRecorded(t, cs) {
		t.Error("the record outlived the last section")
	}
	// Nothing left to remove is not a write.
	writes = len(store.writes)
	if err := corednsRewrite(ctx, io.Discard, c, Instance{Namespace: "team-b", Corefile: store}, nil); err != nil {
		t.Fatal(err)
	}
	if len(store.writes) != writes {
		t.Errorf("removing a section that is not there wrote the store: %q", store.writes[writes:])
	}
}

// A Corefile someone else gave the store is theirs: kind-aws adds its
// section to it, and the last one out takes only that section away, leaving
// their Corefile held.
func TestAStoreCorefileSomeoneElseSetIsKept(t *testing.T) {
	ctx := context.Background()
	theirs := strings.Replace(kindCorefile, "    cache 30\n", "    cache 60\n", 1)
	if theirs == kindCorefile {
		t.Fatal("the fixture's cache line moved")
	}
	cs := fake.NewClientset(corefileCM(kindCorefile), coreDNSDeployment(false))
	c := &kube.Client{CS: cs}
	store := &fakeStore{corefile: theirs, held: true}
	a := Instance{Namespace: "team-a", Corefile: store}

	if err := corednsRewrite(ctx, io.Discard, c, a, dataEndpoints(twoRDS())); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(store.corefile, "cache 60") || CorefileSection(store.corefile, "team-a") == nil {
		t.Fatalf("want their Corefile with team-a's section:\n%s", store.corefile)
	}
	if storeRecorded(t, cs) {
		t.Error("recorded as kind-aws's a Corefile someone else set")
	}
	if err := corednsRewrite(ctx, io.Discard, c, Instance{Namespace: "team-a", Corefile: store}, nil); err != nil {
		t.Fatal(err)
	}
	if !store.held || store.corefile != theirs {
		t.Errorf("want their Corefile back exactly, still held:\n%s", store.corefile)
	}
}

// failingStore refuses every write.
type failingStore struct{ fakeStore }

func (s *failingStore) SetCorefile(context.Context, string) error {
	return errors.New("update refused")
}

// A store that refuses the write is the install's error, on the way in and
// on the way out, never a silent success.
func TestAStoreWriteThatFailsIsAnError(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset(corefileCM(kindCorefile), coreDNSDeployment(false))
	c := &kube.Client{CS: cs}
	in := Instance{Namespace: "team-a", Corefile: &failingStore{}}
	if err := corednsRewrite(
		ctx,
		io.Discard,
		c,
		in,
		dataEndpoints(twoRDS()),
	); err == nil ||
		err.Error() != "update refused" {
		t.Errorf("adding a section: %v", err)
	}
	held := withSection(t, kindCorefile, "team-a", rewriteBlock(in, dataEndpoints(twoRDS())))
	in.Corefile = &failingStore{fakeStore{corefile: held, held: true}}
	if err := corednsRewrite(ctx, io.Discard, c, in, nil); err == nil || err.Error() != "update refused" {
		t.Errorf("removing the last section: %v", err)
	}
	if !storeRecorded(t, cs) {
		t.Error("the record went before the store was handed back")
	}
}

func withSection(t *testing.T, corefile, ns string, lines []string) string {
	t.Helper()
	s, err := SetCorefileSection(corefile, ns, lines)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
