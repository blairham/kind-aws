// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kube talks to the cluster: server-side apply of the add-ons'
// objects, and waiting for them to become ready.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/kind-eks/internal/output"
)

// FieldManager owns every field kind-eks applies.
const FieldManager = "kind-eks"

// Client is a typed and a dynamic client for one cluster.
type Client struct {
	CS     kubernetes.Interface
	dyn    dynamic.Interface
	mapper *restmapper.DeferredDiscoveryRESTMapper
}

// Config loads a REST config from a kubeconfig file, or in-cluster when the
// path is empty.
func Config(kubeconfig string) (*rest.Config, error) {
	if kubeconfig == "" {
		return rest.InClusterConfig()
	}
	return clientcmd.BuildConfigFromFlags("", kubeconfig)
}

// ConfigFromBytes loads a REST config from kubeconfig content.
func ConfigFromBytes(b []byte) (*rest.Config, error) {
	return clientcmd.RESTConfigFromKubeConfig(b)
}

// New returns a client for cfg.
func New(cfg *rest.Config) (*Client, error) {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(cs.Discovery()))
	return &Client{CS: cs, dyn: dyn, mapper: mapper}, nil
}

// Apply server-side applies typed objects in order, forcing kind-eks's
// ownership of the fields it sets.
func (c *Client) Apply(ctx context.Context, w io.Writer, objs ...runtime.Object) error {
	for _, o := range objs {
		u, err := toUnstructured(o)
		if err != nil {
			return err
		}
		gvk := u.GroupVersionKind()
		m, err := c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			c.mapper.Reset()
			if m, err = c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
				return fmt.Errorf("%s: %w", gvk.Kind, err)
			}
		}
		var r dynamic.ResourceInterface = c.dyn.Resource(m.Resource)
		if ns := u.GetNamespace(); ns != "" {
			r = c.dyn.Resource(m.Resource).Namespace(ns)
		}
		b, err := json.Marshal(u)
		if err != nil {
			return err
		}
		force := true
		if _, err := r.Patch(ctx, u.GetName(), types.ApplyPatchType, b,
			metav1.PatchOptions{FieldManager: FieldManager, Force: &force}); err != nil {
			return fmt.Errorf("applying %s %s: %w", gvk.Kind, name(u), err)
		}
		if w != nil {
			output.Progress(w, "  applied %s %s", gvk.Kind, name(u))
		}
	}
	return nil
}

func name(u *unstructured.Unstructured) string {
	if u.GetNamespace() == "" {
		return u.GetName()
	}
	return u.GetNamespace() + "/" + u.GetName()
}

// toUnstructured converts a typed object, filling in its kind and version
// from the scheme when they are not set.
func toUnstructured(o runtime.Object) (*unstructured.Unstructured, error) {
	if u, ok := o.(*unstructured.Unstructured); ok {
		return u, nil
	}
	if o.GetObjectKind().GroupVersionKind().Empty() {
		gvks, _, err := scheme.Scheme.ObjectKinds(o)
		if err != nil || len(gvks) == 0 {
			return nil, fmt.Errorf("unknown kind for %T: %w", o, err)
		}
		o.GetObjectKind().SetGroupVersionKind(gvks[0])
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(o)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{Object: m}
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(u.Object, "status")
	return u, nil
}

// Poll calls f every interval until it reports done, fails, or timeout
// passes.
func Poll(ctx context.Context, timeout time.Duration, f func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		done, err := f(ctx)
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// WaitDeployment waits for a Deployment to have every replica ready on its
// current revision.
func (c *Client) WaitDeployment(ctx context.Context, ns, n string, timeout time.Duration) error {
	err := Poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		d, err := c.CS.AppsV1().Deployments(ns).Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil // not created yet: keep waiting
		}
		if err != nil {
			return false, err
		}
		return deploymentReady(d), nil
	})
	if err != nil {
		return fmt.Errorf("waiting for deployment %s/%s: %w", ns, n, err)
	}
	return nil
}

func deploymentReady(d *appsv1.Deployment) bool {
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	s := d.Status
	return s.ObservedGeneration >= d.Generation && s.UpdatedReplicas == want && s.ReadyReplicas == want &&
		s.Replicas == want
}

// WaitStatefulSet waits for a StatefulSet's replicas to be ready.
func (c *Client) WaitStatefulSet(ctx context.Context, ns, n string, timeout time.Duration) error {
	err := Poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		s, err := c.CS.AppsV1().StatefulSets(ns).Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil // not created yet: keep waiting
		}
		if err != nil {
			return false, err
		}
		want := int32(1)
		if s.Spec.Replicas != nil {
			want = *s.Spec.Replicas
		}
		return s.Status.ObservedGeneration >= s.Generation && s.Status.ReadyReplicas == want &&
			s.Status.UpdatedReplicas == want, nil
	})
	if err != nil {
		return fmt.Errorf("waiting for statefulset %s/%s: %w", ns, n, err)
	}
	return nil
}

// WaitDaemonSet waits for a DaemonSet to be ready on every node it targets.
func (c *Client) WaitDaemonSet(ctx context.Context, ns, n string, timeout time.Duration) error {
	err := Poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		d, err := c.CS.AppsV1().DaemonSets(ns).Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil // not created yet: keep waiting
		}
		if err != nil {
			return false, err
		}
		s := d.Status
		return s.ObservedGeneration >= d.Generation && s.DesiredNumberScheduled > 0 &&
			s.NumberReady == s.DesiredNumberScheduled && s.UpdatedNumberScheduled == s.DesiredNumberScheduled, nil
	})
	if err != nil {
		return fmt.Errorf("waiting for daemonset %s/%s: %w", ns, n, err)
	}
	return nil
}
