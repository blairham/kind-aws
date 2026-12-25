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

const (
	testPCAA = "arn:aws:acm-pca:us-east-1:111122223333:certificate-authority/11111111-2222-3333-4444-555555555555"
	testPCAB = "arn:aws:acm-pca:us-east-1:111122223333:certificate-authority/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

func mskMTLS(arns ...string) config.MSK {
	m := testMSK()
	m.ClientAuthentication = &config.MSKClientAuthentication{
		TLS: &config.MSKTLSAuthentication{CertificateAuthorityArns: arns},
	}
	m.ScramSecrets = nil
	return m
}

// Each private CA is a CA of its own and an issuer of its name: on a kind-aws
// cluster a ClusterIssuer (its Secret in cert-manager's namespace), in a
// services instance an Issuer in the instance's namespace; once each,
// however many clusters name it.
func TestPrivateCAsAreIssuers(t *testing.T) {
	t.Parallel()
	f := &config.File{MSK: []config.MSK{mskMTLS(testPCAA, testPCAB), mskMTLS(testPCAA)}}
	for _, tc := range []struct {
		in           Instance
		kind, certNS string
	}{
		{DefaultInstance(), kindClusterIssuer, CertManagerNamespace},
		{Instance{Namespace: "proj"}, kindIssuer, "proj"},
	} {
		objs := privateCAObjects(tc.in, f)
		if len(objs) != 4 {
			t.Fatalf("%s: %d objects, want a Certificate and an issuer per CA", tc.kind, len(objs))
		}
		cert, issuer := objs[0].(*unstructured.Unstructured), objs[1].(*unstructured.Unstructured) //nolint:forcetypeassert // privateCAObjects' order
		const n = "acm-pca-11111111-2222-3333-4444-555555555555"
		secret, _, _ := unstructured.NestedString(cert.Object, "spec", "secretName")
		isCA, _, _ := unstructured.NestedBool(cert.Object, "spec", "isCA")
		ref, _, _ := unstructured.NestedString(cert.Object, "spec", "issuerRef", "kind")
		if cert.GetKind() != kindCertificate || cert.GetName() != n || cert.GetNamespace() != tc.certNS ||
			secret != n || !isCA || ref != tc.kind {
			t.Errorf("%s: CA certificate %v", tc.kind, cert.Object)
		}
		caSecret, _, _ := unstructured.NestedString(issuer.Object, "spec", "ca", "secretName")
		if issuer.GetKind() != tc.kind || issuer.GetName() != n || caSecret != n ||
			(tc.kind == kindClusterIssuer) != (issuer.GetNamespace() == "") {
			t.Errorf("%s: issuer %v", tc.kind, issuer.Object)
		}
	}
	if objs := privateCAObjects(DefaultInstance(), &config.File{MSK: []config.MSK{testMSK()}}); len(objs) != 0 {
		t.Errorf("a cluster without mutual TLS made %d objects", len(objs))
	}
}

// 9094 is opened by mutual TLS alone, and asks for a client certificate from
// the client CAs only there: required, or requested beside unauthenticated
// access.
func TestMutualTLSListener(t *testing.T) {
	t.Parallel()
	m := mskMTLS(testPCAA)
	p := props(mskProperties(DefaultInstance(), m, true))
	if !strings.Contains(p["listeners"], "CLIENT_SECURE://:9094") ||
		p["listener.name.client_secure.ssl.client.auth"] != "required" ||
		p["listener.name.client_secure.ssl.truststore.type"] != "PEM" ||
		p["listener.name.client_secure.ssl.truststore.location"] != "/client-cas/ca.pem" ||
		p["ssl.client.auth"] != "none" {
		t.Errorf("properties: %v", p)
	}
	m.ClientAuthentication.Unauthenticated = true
	if p := props(
		mskProperties(DefaultInstance(), m, true),
	); p["listener.name.client_secure.ssl.client.auth"] != "requested" {
		t.Errorf("with unauthenticated: %q", p["listener.name.client_secure.ssl.client.auth"])
	}
	if p := props(
		mskProperties(DefaultInstance(), testMSK(), true),
	); p["listener.name.client_secure.ssl.client.auth"] != "" {
		t.Error("a cluster without mutual TLS asks for client certificates")
	}
}

// The brokers mount the client CAs, and a change of CAs rolls them.
func TestBrokersTrustTheClientCAs(t *testing.T) {
	t.Parallel()
	pod := func(pem string) corev1.PodTemplateSpec {
		objs := mskObjects(DefaultInstance(), mskMTLS(testPCAA), "1")
		withMSKMutualTLS(&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "msk-orders-client-cas"},
			Data:       map[string]string{mskClientCAFile: pem},
		}, objs)
		for _, o := range objs {
			if s, ok := o.(*appsv1.StatefulSet); ok {
				return s.Spec.Template
			}
		}
		t.Fatal("no StatefulSet")
		return corev1.PodTemplateSpec{}
	}
	a, b := pod("A"), pod("B")
	mounted := false
	for _, v := range a.Spec.Containers[0].VolumeMounts {
		mounted = mounted || (v.Name == mskVolClientCA && v.MountPath == mskClientCADir)
	}
	if !mounted || a.Annotations["kind-aws/client-cas-sha256"] == b.Annotations["kind-aws/client-cas-sha256"] {
		t.Errorf("mounted %v, annotations %v %v", mounted, a.Annotations, b.Annotations)
	}
}
