// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// namespaceGoneTimeout bounds Uninstall's wait for kind-aws's namespace to
// finish terminating.
const namespaceGoneTimeout = 5 * time.Minute

// ErrInstancesRemain is Uninstall's error, with errors.Is, while services
// instances other than the cluster's own remain.
var ErrInstancesRemain = fmt.Errorf("services instances remain")

// Uninstall removes what Install made, and only that: the Pod Identity
// webhook first, so no pod is refused while its server goes; the cluster's
// CoreDNS section; the GPU capacity it advertised; kind-aws's namespace and
// everything in it; the cluster-wide objects it labeled (storage classes,
// the alb IngressClass, ClusterRoles and their bindings, ClusterIssuers);
// its CA in cert-manager's namespace; and cert-manager and metrics-server
// themselves only when they are kind-aws's own (shared.go). It refuses
// while another services instance remains, since those may use the
// cert-manager it would remove.
//
// The Pod Identity agent's link-local address stays on each node's
// loopback: the agent adds it and nothing removes it. EKS reserves it, so it
// answers nothing once the agent is gone.
func Uninstall(ctx context.Context, w io.Writer, c *kube.Client) error {
	others, err := otherInstances(ctx, c)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		return fmt.Errorf("%w in namespaces %s: uninstall them first (kind-aws services uninstall)",
			ErrInstancesRemain, strings.Join(others, ", "))
	}
	output.Progress(w, "uninstalling kind-aws's add-ons")
	ourCertManager, err := certManagerIsKindAWSs(ctx, c)
	if err != nil {
		return err
	}
	ourMetrics, err := metricsServerIsKindAWSs(ctx, c)
	if err != nil {
		return err
	}
	if err := deleteLabeled(ctx, w, c, "admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", ""); err != nil {
		return err
	}
	if err := corednsRewrite(ctx, w, c, DefaultInstance(), nil); err != nil {
		return err
	}
	if err := withdrawGPUs(ctx, w, c); err != nil {
		return err
	}
	if err := deleteNamespace(ctx, w, c, Namespace); err != nil {
		return err
	}
	if err := deleteClusterScoped(ctx, w, c); err != nil {
		return err
	}
	if err := deleteCA(ctx, w, c); err != nil {
		return err
	}
	if ourCertManager {
		if err := deleteCertManager(ctx, w, c); err != nil {
			return err
		}
	}
	if ourMetrics {
		objs, err := MetricsServerObjects()
		if err != nil {
			return err
		}
		return c.Delete(ctx, w, objs...)
	}
	return nil
}

// deleteClusterScoped deletes the cluster-scoped objects kind-aws labeled.
func deleteClusterScoped(ctx context.Context, w io.Writer, c *kube.Client) error {
	const rbacAPI = "rbac.authorization.k8s.io/v1"
	for _, k := range []struct{ apiVersion, kind string }{
		{"storage.k8s.io/v1", "StorageClass"},
		{"networking.k8s.io/v1", "IngressClass"},
		{rbacAPI, "ClusterRoleBinding"},
		{rbacAPI, kindClusterRole},
		{certManagerAPI, kindClusterIssuer},
	} {
		if err := deleteLabeled(ctx, w, c, k.apiVersion, k.kind, ""); err != nil {
			return err
		}
	}
	return nil
}

// kindClusterRole is the ClusterRole kind.
const kindClusterRole = "ClusterRole"

// deleteCertManager deletes kind-aws's own cert-manager and waits for its
// namespace to finish terminating.
func deleteCertManager(ctx context.Context, w io.Writer, c *kube.Client) error {
	objs, err := CertManagerObjects()
	if err != nil {
		return err
	}
	if err := c.Delete(ctx, w, objs...); err != nil {
		return err
	}
	return deleteNamespace(ctx, w, c, CertManagerNamespace)
}

// managedBySelector selects what kind-aws labeled as its own.
var managedBySelector = managedByLabel + "=kind-aws"

// deleteLabeled deletes every object of a kind that kind-aws labeled, in
// namespace ns (empty for a cluster-scoped kind).
func deleteLabeled(ctx context.Context, w io.Writer, c *kube.Client, apiVersion, kind, ns string) error {
	names, err := c.DeleteAll(ctx, apiVersion, kind, ns, managedBySelector)
	for _, n := range names {
		output.Progress(w, "  deleted %s %s", kind, n)
	}
	return err
}

// deleteCA deletes the cluster's CA in cert-manager's namespace: the
// labeled Certificate and Issuer, and the Secret cert-manager made for the
// Certificate, which carries no kind-aws label.
func deleteCA(ctx context.Context, w io.Writer, c *kube.Client) error {
	for _, kind := range []string{kindCertificate, kindIssuer} {
		if err := deleteLabeled(ctx, w, c, certManagerAPI, kind, CertManagerNamespace); err != nil {
			return err
		}
	}
	err := c.CS.CoreV1().Secrets(CertManagerNamespace).Delete(ctx, CASecret, metav1.DeleteOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("deleting Secret %s/%s: %w", CertManagerNamespace, CASecret, err)
	}
	output.Progress(w, "  deleted Secret %s/%s", CertManagerNamespace, CASecret)
	return nil
}

// otherInstances are the namespaces of the services instances other than
// the cluster's own.
func otherInstances(ctx context.Context, c *kube.Client) ([]string, error) {
	cms, err := c.CS.CoreV1().ConfigMaps(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: "metadata.name=" + StateConfigMap,
	})
	if err != nil {
		return nil, fmt.Errorf("looking for services instances: %w", err)
	}
	var out []string
	for _, cm := range cms.Items {
		if cm.Name == StateConfigMap && cm.Namespace != Namespace {
			out = append(out, cm.Namespace)
		}
	}
	slices.Sort(out)
	return out, nil
}

// withdrawGPUs removes the GPU capacity install advertised: from each node
// whose GPU capacity kind-aws's field manager owns, never from one a device
// plugin advertises on.
func withdrawGPUs(ctx context.Context, w io.Writer, c *kube.Client) error {
	nodes, err := c.CS.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	patch := fmt.Sprintf(`{"status":{"capacity":{%q:null}}}`, GPUResource)
	for _, n := range nodes.Items {
		if _, ok := n.Status.Capacity[GPUResource]; !ok || !advertisedGPUs(n.ManagedFields) {
			continue
		}
		if _, err := c.CS.CoreV1().Nodes().Patch(ctx, n.Name, types.MergePatchType, []byte(patch),
			metav1.PatchOptions{FieldManager: kube.FieldManager}, "status"); err != nil {
			return fmt.Errorf("withdrawing GPUs from %s: %w", n.Name, err)
		}
		output.Progress(w, "  withdrew %s from node %s", GPUResource, n.Name)
	}
	return nil
}

// advertisedGPUs reports whether kind-aws's field manager owns a node's
// GPU capacity: the field itself, so a node whose capacity a device plugin
// reports through the kubelet is never touched.
func advertisedGPUs(fields []metav1.ManagedFieldsEntry) bool {
	gpu := []byte(`"f:` + GPUResource + `"`)
	return slices.ContainsFunc(fields, func(m metav1.ManagedFieldsEntry) bool {
		return m.Manager == kube.FieldManager && m.FieldsV1 != nil && bytes.Contains(m.FieldsV1.GetRawBytes(), gpu)
	})
}

// deleteNamespace deletes ns and waits for it to be gone.
func deleteNamespace(ctx context.Context, w io.Writer, c *kube.Client, ns string) error {
	err := c.CS.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("deleting namespace %s: %w", ns, err)
	}
	err = kube.Poll(ctx, namespaceGoneTimeout, func(ctx context.Context) (bool, error) {
		_, gerr := c.CS.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		if apierrors.IsNotFound(gerr) {
			return true, nil
		}
		return false, gerr
	})
	if err != nil {
		return fmt.Errorf("waiting for namespace %s to go: %w", ns, err)
	}
	output.Progress(w, "  deleted namespace %s", ns)
	return nil
}

// WithdrawGPUs is the GPU step of Uninstall alone, for tests outside this
// package.
func WithdrawGPUs(ctx context.Context, c *kube.Client) error { return withdrawGPUs(ctx, io.Discard, c) }
