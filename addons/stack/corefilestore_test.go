// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/kindstack-io/kind-aws/addons/kube"
)

// fakeStore is a managed add-on's corefile value. With cs set, it is also the
// add-on's manager as EKS runs it under PRESERVE: it writes the stored
// Corefile (or defaultCorefile once none is stored) into the coredns
// ConfigMap, unless a manager other than eks owns the ConfigMap's fields.
type fakeStore struct {
	cs              *fake.Clientset
	corefile        string
	defaultCorefile string
	writes          []string
	held            bool
}

func (s *fakeStore) Corefile(context.Context) (string, bool, error) { return s.corefile, s.held, nil }

func (s *fakeStore) SetCorefile(_ context.Context, corefile string) error {
	s.writes = append(s.writes, corefile)
	s.corefile, s.held = corefile, corefile != ""
	if s.cs == nil {
		return nil
	}
	gvr := corev1.SchemeGroupVersion.WithResource("configmaps")
	obj, err := s.cs.Tracker().Get(gvr, kubeSystem, coreDNS)
	if err != nil {
		return err
	}
	cm, ok := obj.(*corev1.ConfigMap)
	if !ok {
		return fmt.Errorf("the tracker holds a %T", obj)
	}
	cm = cm.DeepCopy()
	for _, m := range cm.ManagedFields {
		if m.Manager != "eks" {
			return nil
		}
	}
	cm.Data["Corefile"] = corefile
	if corefile == "" {
		cm.Data["Corefile"] = s.defaultCorefile
	}
	return s.cs.Tracker().Update(gvr, cm, kubeSystem, metav1.UpdateOptions{FieldManager: "eks"})
}

// kindAWSWroteCoreDNS reports whether kind-aws itself updated the coredns
// ConfigMap's data (the fake manager writes through the tracker, which
// records no action).
func kindAWSWroteCoreDNS(cs *fake.Clientset) bool {
	for _, a := range cs.Actions() {
		u, ok := a.(k8stesting.UpdateAction)
		if !ok || u.GetResource().Resource != "configmaps" {
			continue
		}
		if cm, ok := u.GetObject().(*corev1.ConfigMap); ok && cm.Name == coreDNS && cm.Data != nil {
			return true
		}
	}
	return false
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
	store := &fakeStore{cs: cs, defaultCorefile: kindCorefile}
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
	if got := corefileData(t, cs); got != store.corefile || kindAWSWroteCoreDNS(cs) {
		t.Errorf("want the ConfigMap as the store's manager rendered it, never written by kind-aws:\n%s", got)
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
	store := &fakeStore{corefile: theirs, held: true, cs: cs, defaultCorefile: kindCorefile}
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

// owned is the coredns ConfigMap with its fields owned by managers.
func owned(managers ...string) *corev1.ConfigMap {
	cm := corefileCM(kindCorefile)
	for _, m := range managers {
		cm.ManagedFields = append(
			cm.ManagedFields,
			metav1.ManagedFieldsEntry{Manager: m, Operation: metav1.ManagedFieldsOperationUpdate},
		)
	}
	return cm
}

func managersOf(t *testing.T, cs *fake.Clientset) []string {
	t.Helper()
	cm, err := cs.CoreV1().ConfigMaps(kubeSystem).Get(context.Background(), coreDNS, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(cm.ManagedFields))
	for _, m := range cm.ManagedFields {
		names = append(names, m.Manager)
	}
	return names
}

// A ConfigMap kind-aws wrote on the direct path is kind-aws's field, which
// EKS's PRESERVE leaves alone: found on a real EKS cluster, where the update
// succeeded and CoreDNS never saw the section. kind-aws gives its fields up
// first, so the add-on renders the section, and other managers keep theirs.
func TestTheStoreTakesOverADirectWrite(t *testing.T) {
	shortRenderWait(t)
	ctx := context.Background()
	cs := fake.NewClientset(owned("eks", "kind-aws"), coreDNSDeployment(false))
	c := &kube.Client{CS: cs}
	in := Instance{Namespace: "team-a", Corefile: &fakeStore{cs: cs, defaultCorefile: kindCorefile}}
	if err := corednsRewrite(ctx, io.Discard, c, in, dataEndpoints(twoRDS())); err != nil {
		t.Fatal(err)
	}
	if CorefileSection(corefileData(t, cs), "team-a") == nil {
		t.Errorf("the add-on did not render the section:\n%s", corefileData(t, cs))
	}
	if got := managersOf(t, cs); !slices.Equal(got, []string{"eks"}) {
		t.Errorf("managers = %v, want only eks", got)
	}
}

// A section the add-on takes but never renders is an error naming who holds
// the ConfigMap, not a success CoreDNS never sees; someone else's fields are
// never taken from them.
func TestASectionNeverRenderedIsAnError(t *testing.T) {
	shortRenderWait(t)
	ctx := context.Background()
	cs := fake.NewClientset(owned("eks", "kubectl-edit"), coreDNSDeployment(false))
	c := &kube.Client{CS: cs}
	in := Instance{Namespace: "team-a", Corefile: &fakeStore{cs: cs, defaultCorefile: kindCorefile}}
	err := corednsRewrite(ctx, io.Discard, c, in, dataEndpoints(twoRDS()))
	if err == nil || !strings.Contains(err.Error(), "eks, kubectl-edit") || !strings.Contains(err.Error(), "OVERWRITE") {
		t.Errorf("err = %v", err)
	}
	if got := managersOf(t, cs); !slices.Equal(got, []string{"eks", "kubectl-edit"}) {
		t.Errorf("managers = %v: someone else's were changed", got)
	}
}

func shortRenderWait(t *testing.T) {
	t.Helper()
	r, p := corefileRendered, corefilePoll
	corefileRendered, corefilePoll = 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { corefileRendered, corefilePoll = r, p })
}
