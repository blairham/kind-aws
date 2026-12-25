// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// CorefileStore keeps the whole Corefile somewhere the cluster's own CoreDNS
// manager renders it from, so kind-aws's sections survive that manager
// rewriting the coredns ConfigMap: a managed add-on's configuration
// (eksaddon, #43). Without one, the sections are written into the ConfigMap.
type CorefileStore interface {
	// Corefile is the Corefile the store holds, and whether it holds one;
	// one that holds none renders its manager's default.
	Corefile(ctx context.Context) (corefile string, held bool, err error)
	// SetCorefile stores corefile, or with "" gives the manager's default
	// back, and returns once the manager has applied it.
	SetCorefile(ctx context.Context, corefile string) error
}

// corefileStoreRecord records, in kube-system, that kind-aws gave the store
// its Corefile: once no instance has a section, the store is handed back to
// its default rather than left holding a copy of it.
const (
	corefileStoreRecord = "kind-aws-corefile-store"
	recordAdded         = "added"
)

// corednsRewriteStore is corednsRewrite through a CorefileStore. The first
// write starts from the Corefile CoreDNS runs (the ConfigMap's, which holds
// any section written there before), so nothing the cluster already has is
// lost.
func corednsRewriteStore(
	ctx context.Context,
	w io.Writer,
	c *kube.Client,
	in Instance,
	eps []endpoint,
	store CorefileStore,
) error {
	lines := rewriteBlock(in, eps)
	held, has, err := store.Corefile(ctx)
	if err != nil {
		return err
	}
	if !has && len(lines) == 0 {
		// The store never held a section; any left in the ConfigMap is the
		// direct path's to remove.
		return corednsRewrite(ctx, w, c, Instance{Namespace: in.Namespace}, eps)
	}
	base, err := storeBase(ctx, c, held, has)
	if err != nil {
		return err
	}
	if len(lines) == 0 && CorefileSection(base, in.Namespace) == nil {
		return nil
	}
	updated, err := SetCorefileSection(base, in.Namespace, lines)
	if err != nil {
		return err
	}
	if has && updated == held && rendered(ctx, c, in.Namespace, updated) {
		return nil
	}
	// A manager that keeps other managers' edits (EKS's PRESERVE) leaves
	// alone a field kind-aws took on the direct path, so the Corefile it
	// renders would never reach CoreDNS.
	if err := releaseCoreDNSConfigMap(ctx, c); err != nil {
		return err
	}
	if err := writeStore(ctx, c, store, updated, has); err != nil {
		return err
	}
	if err := waitRendered(ctx, c, in.Namespace, updated); err != nil {
		return err
	}
	if len(eps) == 0 {
		output.Progress(w, "  coredns add-on: %s's section removed", in.Namespace)
	} else {
		output.Progress(w, "  coredns add-on: %d endpoint(s) rewritten for %s", len(eps), in.Namespace)
	}
	return restartCoreDNS(ctx, c)
}

// writeStore stores updated, or, when it has no section left and kind-aws
// gave the store its Corefile, hands the store back to its default.
func writeStore(ctx context.Context, c *kube.Client, store CorefileStore, updated string, has bool) error {
	added, err := storeAdded(ctx, c)
	if err != nil {
		return err
	}
	if !has {
		// Recorded first: a write that fails after it still leaves the
		// store to be handed back.
		if rerr := recordStoreAdded(ctx, c); rerr != nil {
			return rerr
		}
		added = true
	}
	if _, sections := corefileSections(updated); len(sections) > 0 || !added {
		return store.SetCorefile(ctx, updated)
	}
	if serr := store.SetCorefile(ctx, ""); serr != nil {
		return serr
	}
	err = c.CS.CoreV1().ConfigMaps(kubeSystem).Delete(ctx, corefileStoreRecord, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func storeAdded(ctx context.Context, c *kube.Client) (bool, error) {
	cm, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, corefileStoreRecord, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return cm.Data["corefile"] == recordAdded, nil
}

func recordStoreAdded(ctx context.Context, c *kube.Client) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: corefileStoreRecord, Namespace: kubeSystem, Labels: labels(coreDNS)},
		Data:       map[string]string{"corefile": recordAdded},
	}
	_, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Create(ctx, cm, metav1.CreateOptions{FieldManager: kube.FieldManager})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// corefileRendered bounds the wait for the store's manager to write the
// ConfigMap once the store reports a change applied, and corefilePoll is how
// often the ConfigMap is read meanwhile.
var corefileRendered, corefilePoll = 2 * time.Minute, 2 * time.Second

// releaseCoreDNSConfigMap gives up the fields of the coredns ConfigMap that
// kind-aws owns, which a write on the direct path takes, so the store's
// manager may write them. Other managers' fields stay theirs.
func releaseCoreDNSConfigMap(ctx context.Context, c *kube.Client) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("reading the coredns ConfigMap: %w", err)
		}
		keep := make([]metav1.ManagedFieldsEntry, 0, len(cm.ManagedFields))
		for _, m := range cm.ManagedFields {
			if m.Manager != kube.FieldManager {
				keep = append(keep, m)
			}
		}
		if len(keep) == len(cm.ManagedFields) {
			return nil
		}
		if len(keep) == 0 {
			keep = []metav1.ManagedFieldsEntry{{}} // one empty entry clears them all
		}
		cm.ManagedFields = keep
		_, err = c.CS.CoreV1().ConfigMaps(kubeSystem).Update(ctx, cm, metav1.UpdateOptions{})
		return err
	})
}

// rendered reports whether the coredns ConfigMap holds namespace's section
// of corefile, exactly, or, when corefile has none, no section for it.
func rendered(ctx context.Context, c *kube.Client, namespace, corefile string) bool {
	cm, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
	return err == nil &&
		slices.Equal(CorefileSection(cm.Data["Corefile"], namespace), CorefileSection(corefile, namespace))
}

// waitRendered waits for the store's manager to write the stored Corefile's
// section into the ConfigMap CoreDNS reads: a store can take a change its
// manager then never applies.
func waitRendered(ctx context.Context, c *kube.Client, namespace, corefile string) error {
	wctx, cancel := context.WithTimeout(ctx, corefileRendered)
	defer cancel()
	for !rendered(wctx, c, namespace, corefile) {
		select {
		case <-wctx.Done():
			return fmt.Errorf("the CoreDNS add-on took instance %s's section, but the coredns ConfigMap CoreDNS "+
				"reads still does not have it as stored after %s; its field managers are %s, and one keeping "+
				"its own edit of the Corefile stops the add-on writing it (update the add-on once with "+
				"OVERWRITE to give it back)", namespace, corefileRendered, coreDNSManagers(ctx, c))
		case <-time.After(corefilePoll):
		}
	}
	return nil
}

func coreDNSManagers(ctx context.Context, c *kube.Client) string {
	cm, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	var names []string
	for _, m := range cm.ManagedFields {
		names = append(names, m.Manager)
	}
	return strings.Join(names, ", ")
}

// storeBase is the Corefile a section is set in: the store's, else, before
// it holds one, the one CoreDNS runs (the ConfigMap's, which holds any
// section written there before), so nothing the cluster already has is lost.
func storeBase(ctx context.Context, c *kube.Client, held string, has bool) (string, error) {
	if has {
		return held, nil
	}
	cm, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the coredns ConfigMap: %w", err)
	}
	return cm.Data["Corefile"], nil
}
