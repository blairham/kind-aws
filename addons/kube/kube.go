// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kube talks to the cluster: server-side apply of the add-ons'
// objects, and waiting for them to become ready.
//
// It is public only because kind-aws's own CLI and image use it: it is not
// the add-on bundle's API, and may change in any release.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/kindstack-io/kind-aws/addons/internal/output"
)

// FieldManager owns every field kind-aws applies.
const FieldManager = "kind-aws"

// Client is a typed and a dynamic client for one cluster.
type Client struct {
	CS kubernetes.Interface
	// Rest is the config the client was made from (nil for a fake), which
	// port forwarding needs.
	Rest   *rest.Config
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

// ConfigForContext loads a REST config for a named context, from kubeconfig
// or, when it is empty, from KUBECONFIG's files (else ~/.kube/config), as
// kubectl does. It never writes a kubeconfig or reads its current context.
func ConfigForContext(kubeconfig, kubeContext string) (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	cfg := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules,
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext})
	return cfg.ClientConfig()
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
	return &Client{CS: cs, Rest: cfg, dyn: dyn, mapper: mapper}, nil
}

// Apply server-side applies typed objects in order, forcing kind-aws's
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

// List lists the objects of apiVersion and kind in ns that match selector.
// A kind the cluster does not serve (a CRD that is not installed) has none.
func (c *Client) List(ctx context.Context, apiVersion, kind, ns, selector string) ([]unstructured.Unstructured, error) {
	r, ok, err := c.resource(apiVersion, kind, ns)
	if err != nil || !ok {
		return nil, err
	}
	l, err := r.List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", kind, err)
	}
	return l.Items, nil
}

// DeleteAll deletes the objects List finds, returning their names.
func (c *Client) DeleteAll(ctx context.Context, apiVersion, kind, ns, selector string) ([]string, error) {
	items, err := c.List(ctx, apiVersion, kind, ns, selector)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	r, _, err := c.resource(apiVersion, kind, ns)
	if err != nil {
		return nil, err
	}
	policy := metav1.DeletePropagationBackground
	names := make([]string, 0, len(items))
	for _, u := range items {
		err := r.Delete(ctx, u.GetName(), metav1.DeleteOptions{PropagationPolicy: &policy})
		if err != nil && !apierrors.IsNotFound(err) {
			return names, fmt.Errorf("deleting %s %s: %w", kind, name(&u), err)
		}
		names = append(names, u.GetName())
	}
	return names, nil
}

// resource is the dynamic client for apiVersion and kind in ns, and false
// when the cluster does not serve the kind.
func (c *Client) resource(apiVersion, kind, ns string) (dynamic.ResourceInterface, bool, error) {
	gvk := schema.FromAPIVersionAndKind(apiVersion, kind)
	m, err := c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		c.mapper.Reset()
		m, err = c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	}
	if meta.IsNoMatchError(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", kind, err)
	}
	if ns == "" {
		return c.dyn.Resource(m.Resource), true, nil
	}
	return c.dyn.Resource(m.Resource).Namespace(ns), true, nil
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
