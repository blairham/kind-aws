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

	"github.com/kindstack-io/kind-aws/addons/config"
)

func testRDS() config.RDS {
	return config.RDS{
		Endpoint: "app-db.abc123.us-east-1.rds.amazonaws.com", Version: "8.4", MasterUsername: "admin",
		MasterPassword: "x", Storage: "1Gi", Port: 3306,
	}
}

func rdsStatefulSet(t *testing.T, in Instance) *appsv1.StatefulSet {
	t.Helper()
	for _, o := range rdsObjects(in, testRDS()) {
		if s, ok := o.(*appsv1.StatefulSet); ok {
			return s
		}
	}
	t.Fatal("no StatefulSet")
	return nil
}

// The kind-aws cluster's own install is as it was before instances existed:
// a changed volume claim template would make every existing cluster's next
// install fail (StatefulSets refuse it).
func TestDefaultInstanceIsUnchanged(t *testing.T) {
	s := rdsStatefulSet(t, DefaultInstance())
	if s.Namespace != "kind-aws" {
		t.Errorf("namespace %s", s.Namespace)
	}
	if c := s.Spec.VolumeClaimTemplates[0].Spec.StorageClassName; c != nil {
		t.Errorf("storageClassName %q, want none (the cluster's default)", *c)
	}
	p := s.Spec.Template.Spec
	if p.Containers[0].Image != "mysql:8.4" || p.NodeSelector != nil || p.Tolerations != nil {
		t.Errorf("pod image %s nodeSelector %v tolerations %v", p.Containers[0].Image, p.NodeSelector, p.Tolerations)
	}
	ref := func(c *unstructured.Unstructured) (string, string) {
		kind, _, _ := unstructured.NestedString(c.Object, "spec", "issuerRef", "kind")
		return c.GetNamespace(), kind
	}
	if ns, kind := ref(cacheCertificate(DefaultInstance(), testCache())); ns != "kind-aws" || kind != "ClusterIssuer" {
		t.Errorf("certificate in %s from a %s", ns, kind)
	}
}

// A services instance lives in its namespace, pulls through its registry,
// uses its storage class and scheduling constraints, and gets its
// certificates from a namespaced Issuer of its own.
func TestInstanceFitsTheCluster(t *testing.T) {
	in := Instance{
		Namespace: "team-a", ImageRegistry: "123456789012.dkr.ecr.us-east-1.amazonaws.com/docker-hub/",
		StorageClass: "gp3", NodeSelector: map[string]string{"pool": "data"},
		Tolerations: []corev1.Toleration{{Key: "data", Operator: corev1.TolerationOpExists}},
	}
	s := rdsStatefulSet(t, in)
	p := s.Spec.Template.Spec
	if s.Namespace != "team-a" || p.NodeSelector["pool"] != "data" || len(p.Tolerations) != 1 {
		t.Errorf("namespace %s nodeSelector %v tolerations %v", s.Namespace, p.NodeSelector, p.Tolerations)
	}
	if want := "123456789012.dkr.ecr.us-east-1.amazonaws.com/docker-hub/library/mysql:8.4"; p.Containers[0].Image != want {
		t.Errorf("image %s, want %s", p.Containers[0].Image, want)
	}
	if c := s.Spec.VolumeClaimTemplates[0].Spec.StorageClassName; c == nil || *c != "gp3" {
		t.Errorf("storageClassName %v", c)
	}
	m := mskStatefulSet(in, testMSK(), labels("msk"), "1")
	if m.Namespace != "team-a" || !strings.HasPrefix(m.Spec.Template.Spec.Containers[0].Image,
		"123456789012.dkr.ecr.us-east-1.amazonaws.com/docker-hub/apache/kafka:") {
		t.Errorf("msk in %s with image %s", m.Namespace, m.Spec.Template.Spec.Containers[0].Image)
	}
	for _, c := range []*unstructured.Unstructured{cacheCertificate(in, testCache()), mskCertificate(in, testMSK())} {
		kind, _, _ := unstructured.NestedString(c.Object, "spec", "issuerRef", "kind")
		if c.GetNamespace() != "team-a" || kind != "Issuer" {
			t.Errorf("certificate in %s from a %s", c.GetNamespace(), kind)
		}
	}
	for _, o := range instanceCA(in) {
		u, ok := o.(*unstructured.Unstructured)
		if !ok {
			t.Fatalf("unexpected %T", o)
		}
		if u.GetNamespace() != "team-a" || u.GetKind() == "ClusterIssuer" {
			t.Errorf("CA %s %s/%s: not namespaced", u.GetKind(), u.GetNamespace(), u.GetName())
		}
		if u.GetLabels()["app.kubernetes.io/component"] != componentCA {
			t.Errorf("CA %s: uninstall would not find it (labels %v)", u.GetName(), u.GetLabels())
		}
	}
}

func TestInstanceImage(t *testing.T) {
	in := Instance{ImageRegistry: "mirror.example.com/hub"}
	for ref, want := range map[string]string{
		"mysql:8.4":                "mirror.example.com/hub/library/mysql:8.4",
		"valkey/valkey:8.0":        "mirror.example.com/hub/valkey/valkey:8.0",
		"docker.io/redis:7":        "mirror.example.com/hub/library/redis:7",
		"docker.io/apache/kafka:4": "mirror.example.com/hub/apache/kafka:4",
		"quay.io/x/y:1":            "quay.io/x/y:1",
		"localhost:5001/x:1":       "localhost:5001/x:1",
	} {
		if got := in.image(ref); got != want {
			t.Errorf("image(%s) = %s, want %s", ref, got, want)
		}
	}
	if got := (Instance{}).image("mysql:8.4"); got != "mysql:8.4" {
		t.Errorf("without a registry: %s", got)
	}
}

func TestParseToleration(t *testing.T) {
	for s, want := range map[string]corev1.Toleration{
		"dedicated=db:NoSchedule": {
			Key: "dedicated", Value: "db", Operator: corev1.TolerationOpEqual, Effect: corev1.TaintEffectNoSchedule,
		},
		"dedicated:NoExecute": {
			Key: "dedicated", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute,
		},
		"dedicated": {Key: "dedicated", Operator: corev1.TolerationOpExists},
		"*":         {Operator: corev1.TolerationOpExists},
	} {
		if got, err := ParseToleration(s); err != nil || got != want {
			t.Errorf("ParseToleration(%s) = %+v, %v; want %+v", s, got, err, want)
		}
	}
	for _, s := range []string{"dedicated=db:Sometimes", "=db:NoSchedule", ""} {
		if _, err := ParseToleration(s); err == nil {
			t.Errorf("ParseToleration(%q) accepted", s)
		}
	}
}

// EKS's managed add-on applies with field manager "eks"; kubectl's and
// kind-aws's own edits are not the add-on.
func TestEKSManagedCoreDNS(t *testing.T) {
	cm := func(managers ...string) *corev1.ConfigMap {
		o := &corev1.ConfigMap{}
		for _, m := range managers {
			o.ManagedFields = append(o.ManagedFields, metav1.ManagedFieldsEntry{Manager: m})
		}
		return o
	}
	if !eksManaged(cm("kubectl-client-side-apply", "eks")) {
		t.Error("the add-on's ConfigMap was not detected")
	}
	if eksManaged(cm("kubectl-client-side-apply", "kind-aws"), cm()) {
		t.Error("a self-managed CoreDNS was taken for the add-on")
	}
}
