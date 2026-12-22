// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"fmt"
	"io"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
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
	base := held
	if !has {
		cm, gerr := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
		if gerr != nil {
			return fmt.Errorf("reading the coredns ConfigMap: %w", gerr)
		}
		base = cm.Data["Corefile"]
	}
	if len(lines) == 0 && CorefileSection(base, in.Namespace) == nil {
		return nil
	}
	updated, err := SetCorefileSection(base, in.Namespace, lines)
	if err != nil {
		return err
	}
	if has && updated == held {
		return nil
	}
	if err := writeStore(ctx, c, store, updated, has); err != nil {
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
