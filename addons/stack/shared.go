// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/addons/kube"
)

// cert-manager and metrics-server are cluster-wide, and a cluster kind-aws
// did not make may run its own: k3s ships metrics-server under the same name
// in the same namespace, and many clusters run cert-manager. Applying
// kind-aws's copy over either would take it over, so each is installed only
// when the cluster has none, or when the one it has is kind-aws's own (which
// install then upgrades). Ownership is the field manager that applied it,
// since kind-aws's copy carries the upstream release's names and labels.

// certManagerController selects cert-manager's controller Deployment, as
// both the upstream manifest and its Helm chart label it.
const certManagerController = "app.kubernetes.io/name=cert-manager,app.kubernetes.io/component=controller"

// clusterResourceNamespaceFlag is the controller's flag for where a
// ClusterIssuer's Secrets live; it defaults to the controller's namespace.
const clusterResourceNamespaceFlag = "--cluster-resource-namespace="

// shouldInstallCertManager reports whether install applies kind-aws's
// cert-manager: when the cluster serves no cert-manager API, or the
// controller it runs is kind-aws's. Another cert-manager is used as it is,
// provided its ClusterIssuers keep their Secrets in cert-manager's
// namespace, where kind-aws's CA (the kind-aws-ca ClusterIssuer) and the
// pods that trust it look for it.
func shouldInstallCertManager(ctx context.Context, c *kube.Client) (bool, error) {
	served, err := hasCertManager(c)
	if err != nil || !served {
		return !served, err
	}
	ds, err := c.CS.AppsV1().Deployments(metav1.NamespaceAll).List(ctx,
		metav1.ListOptions{LabelSelector: certManagerController})
	if err != nil {
		return false, fmt.Errorf("looking for cert-manager's controller: %w", err)
	}
	if len(ds.Items) == 0 {
		return false, fmt.Errorf("the cluster serves cert-manager's API, but no Deployment labeled %s was found; "+
			"kind-aws does not install a second cert-manager beside one it cannot see", certManagerController)
	}
	for i := range ds.Items {
		if kube.AppliedByKindAWS(&ds.Items[i]) {
			return true, nil
		}
	}
	d := &ds.Items[0]
	if ns := clusterResourceNamespace(d); ns != CertManagerNamespace {
		return false, fmt.Errorf("the cluster's cert-manager (%s/%s) keeps ClusterIssuer Secrets in namespace %s; "+
			"kind-aws's CA needs them in %s", d.Namespace, d.Name, ns, CertManagerNamespace)
	}
	return false, nil
}

// clusterResourceNamespace is where cert-manager's controller d keeps its
// ClusterIssuers' Secrets.
func clusterResourceNamespace(d *appsv1.Deployment) string {
	for _, ctr := range d.Spec.Template.Spec.Containers {
		for _, a := range ctr.Args {
			if ns, ok := strings.CutPrefix(a, clusterResourceNamespaceFlag); ok {
				return ns
			}
		}
	}
	return d.Namespace
}

// metricsAPI is the API a metrics server serves.
const metricsAPI = "metrics.k8s.io/v1beta1"

// shouldInstallMetricsServer reports whether install applies kind-aws's
// metrics-server: when kube-system/metrics-server is kind-aws's, or when
// there is none and the cluster serves no metrics API. The Deployment is
// looked at first: a cluster's own copy (k3s ships one under that name)
// exists before its API is registered, and applying over it in that window
// would take it over.
func shouldInstallMetricsServer(ctx context.Context, c *kube.Client) (bool, error) {
	d, err := c.CS.AppsV1().Deployments(metricsServerNamespace).Get(ctx, metricsServerName, metav1.GetOptions{})
	switch {
	case err == nil:
		return kube.AppliedByKindAWS(d), nil
	case !apierrors.IsNotFound(err):
		return false, fmt.Errorf("looking for a metrics server: %w", err)
	}
	_, err = c.CS.Discovery().ServerResourcesForGroupVersion(metricsAPI)
	switch {
	case apierrors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("looking for a metrics server: %w", err)
	}
	return false, nil
}

// certManagerIsKindAWSs reports whether the cluster runs a cert-manager
// controller that kind-aws applied: what Uninstall may remove.
func certManagerIsKindAWSs(ctx context.Context, c *kube.Client) (bool, error) {
	ds, err := c.CS.AppsV1().Deployments(metav1.NamespaceAll).List(ctx,
		metav1.ListOptions{LabelSelector: certManagerController})
	if err != nil {
		return false, fmt.Errorf("looking for cert-manager's controller: %w", err)
	}
	for i := range ds.Items {
		if kube.AppliedByKindAWS(&ds.Items[i]) {
			return true, nil
		}
	}
	return false, nil
}

// metricsServerIsKindAWSs reports whether the cluster runs the
// metrics-server kind-aws applied: what Uninstall may remove.
func metricsServerIsKindAWSs(ctx context.Context, c *kube.Client) (bool, error) {
	d, err := c.CS.AppsV1().Deployments(metricsServerNamespace).Get(ctx, metricsServerName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("looking for a metrics server: %w", err)
	}
	return kube.AppliedByKindAWS(d), nil
}
