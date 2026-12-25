// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/kind-aws/addons/kube"
)

// clusterWith is a fake cluster serving the API groups given, with objs.
func clusterWith(t *testing.T, groupVersions []string, objs ...runtime.Object) *kube.Client {
	t.Helper()
	cs := fake.NewClientset(objs...)
	disc, ok := cs.Discovery().(*fakediscovery.FakeDiscovery)
	if !ok {
		t.Fatalf("discovery is %T", cs.Discovery())
	}
	for _, gv := range groupVersions {
		disc.Resources = append(disc.Resources, &metav1.APIResourceList{GroupVersion: gv})
	}
	return &kube.Client{CS: cs}
}

// deployment is a Deployment applied by manager, with the container args.
func deployment(ns, name, manager string, lbl map[string]string, args ...string) *appsv1.Deployment {
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: lbl},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: name, Args: args}},
		}}},
	}
	if manager != "" {
		d.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: manager, Operation: metav1.ManagedFieldsOperationApply}}
	}
	return d
}

var certManagerLabels = map[string]string{
	"app.kubernetes.io/name": "cert-manager", "app.kubernetes.io/component": "controller",
}

// The selector that finds a cluster's cert-manager must find kind-aws's own,
// or install would refuse every cluster it made.
func TestCertManagerControllerSelectsTheEmbeddedRelease(t *testing.T) {
	objs, err := CertManagerObjects()
	if err != nil {
		t.Fatal(err)
	}
	sel, err := k8slabels.Parse(certManagerController)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, o := range objs {
		u, ok := o.(*unstructured.Unstructured)
		if ok && u.GetKind() == "Deployment" && sel.Matches(k8slabels.Set(u.GetLabels())) {
			found = append(found, u.GetNamespace()+"/"+u.GetName())
		}
	}
	if len(found) != 1 || found[0] != CertManagerNamespace+"/cert-manager" {
		t.Errorf("selector %q matches %v, want only %s/cert-manager", certManagerController, found, CertManagerNamespace)
	}
}

func TestCertManagerIsInstalledOnlyWhenNoneOrKindAWSs(t *testing.T) {
	const api = certManagerAPI
	for name, tc := range map[string]struct {
		c       *kube.Client
		err     string
		install bool
	}{
		"none":                     {c: clusterWith(t, nil), install: true},
		"kind-aws's":               {c: clusterWith(t, []string{api}, deployment("cert-manager", "cert-manager", kube.FieldManager, certManagerLabels)), install: true},
		"another, in cert-manager": {c: clusterWith(t, []string{api}, deployment("cert-manager", "cert-manager", "helm", certManagerLabels))},
		"another, keeping Secrets elsewhere": {c: clusterWith(t, []string{api}, deployment("security", "cm", "helm", certManagerLabels,
			"--v=2", clusterResourceNamespaceFlag+"security")), err: "keeps ClusterIssuer Secrets in namespace security"},
		"another, unlabeled": {c: clusterWith(t, []string{api}, deployment("cert-manager", "cert-manager", "helm", nil)), err: "no Deployment labeled"},
	} {
		t.Run(name, func(t *testing.T) {
			install, err := shouldInstallCertManager(t.Context(), tc.c)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one saying %q", err, tc.err)
				}
				return
			}
			if err != nil || install != tc.install {
				t.Errorf("install = %t, %v; want %t", install, err, tc.install)
			}
		})
	}
}

// k3s ships metrics-server as kube-system/metrics-server, the name kind-aws's
// copy has: applying over it would take it over.
func TestMetricsServerIsInstalledOnlyWhenNoneOrKindAWSs(t *testing.T) {
	for name, tc := range map[string]struct {
		c       *kube.Client
		install bool
	}{
		"none": {c: clusterWith(t, nil), install: true},
		"kind-aws's": {c: clusterWith(t, []string{metricsAPI},
			deployment(metricsServerNamespace, metricsServerName, kube.FieldManager, nil)), install: true},
		"k3s's": {c: clusterWith(t, []string{metricsAPI},
			deployment(metricsServerNamespace, metricsServerName, "deploy@k3s-server", nil))},
		// A new k3s server: its copy is deployed, its API not yet registered.
		"k3s's, before its API is served": {c: clusterWith(t, nil,
			deployment(metricsServerNamespace, metricsServerName, "deploy@k3s-server", nil))},
		"another, named otherwise": {c: clusterWith(t, []string{metricsAPI},
			deployment("monitoring", "prometheus-adapter", "helm", nil))},
	} {
		t.Run(name, func(t *testing.T) {
			install, err := shouldInstallMetricsServer(t.Context(), tc.c)
			if err != nil || install != tc.install {
				t.Errorf("install = %t, %v; want %t", install, err, tc.install)
			}
		})
	}
}
