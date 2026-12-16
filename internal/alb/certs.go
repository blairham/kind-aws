// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package alb

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"hash/fnv"
	"net"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// certificateGVR is cert-manager's Certificate.
var certificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

const (
	// labelIngress marks the Certificates (and so their Secrets) the router
	// asked for, with the Ingress they serve in an annotation.
	labelIngress = "kind-eks.alb/certificate"
	annIngress   = "kind-eks.alb/ingress"
)

// certName is the Certificate and Secret for an Ingress's HTTPS listeners.
func certName(ingressKey string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(ingressKey)) //nolint:errcheck // a hash never fails
	name := strings.ReplaceAll(ingressKey, "/", "-")
	if len(name) > 40 {
		name = name[:40]
	}
	return fmt.Sprintf("alb-%s-%08x", strings.TrimSuffix(name, "-"), h.Sum32())
}

// certificate is the Certificate the stand-in issues for an Ingress: its
// hosts, or localhost and the address when it names none (an ALB answers
// any host, and the ARN's own names mean nothing here).
func (s *Server) certificate(ingressKey string, hosts []string) *unstructured.Unstructured {
	name := certName(ingressKey)
	spec := map[string]any{
		"secretName": name,
		"issuerRef":  map[string]any{"name": s.Issuer, "kind": "ClusterIssuer", "group": "cert-manager.io"},
		"privateKey": map[string]any{"algorithm": "ECDSA", "size": int64(256), "rotationPolicy": "Always"},
	}
	if len(hosts) > 0 {
		spec["dnsNames"] = toAny(hosts)
	} else {
		spec["dnsNames"] = []any{"localhost"}
		if ip := net.ParseIP(s.Address); ip != nil && !ip.IsUnspecified() {
			spec["ipAddresses"] = []any{s.Address}
		}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{
			"name": name, "namespace": s.Namespace,
			"labels":      map[string]any{labelIngress: "true", "app.kubernetes.io/managed-by": "kind-eks"},
			"annotations": map[string]any{annIngress: ingressKey},
		},
		"spec": spec,
	}}
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// syncCerts makes a Certificate for every Ingress t needs one for, removes
// the rest, and loads the issued ones. It returns each Ingress's certificate
// that is ready.
func (s *Server) syncCerts(ctx context.Context, t Table) (map[string]*tls.Certificate, error) {
	api := s.Dyn.Resource(certificateGVR).Namespace(s.Namespace)
	have, err := api.List(ctx, metav1.ListOptions{LabelSelector: labelIngress + "=true"})
	if err != nil {
		return nil, fmt.Errorf("listing certificates: %w", err)
	}
	existing := map[string]*unstructured.Unstructured{}
	for i := range have.Items {
		existing[have.Items[i].GetName()] = &have.Items[i]
	}
	ready := map[string]*tls.Certificate{}
	for ingressKey, hosts := range t.Certs {
		want := s.certificate(ingressKey, hosts)
		name := want.GetName()
		cur, ok := existing[name]
		delete(existing, name)
		switch {
		case !ok:
			if _, err := api.Create(ctx, want, metav1.CreateOptions{FieldManager: fieldManager}); err != nil {
				s.Log.Printf("%s: certificate: %v", ingressKey, err)
				continue
			}
			s.Log.Printf("%s: requested certificate %s for %v", ingressKey, name, hosts)
		case !sameSpec(cur, want):
			cur.Object["spec"] = want.Object["spec"]
			if _, err := api.Update(ctx, cur, metav1.UpdateOptions{FieldManager: fieldManager}); err != nil {
				s.Log.Printf("%s: certificate: %v", ingressKey, err)
				continue
			}
		}
		if c, ok := s.loadCert(ctx, name); ok {
			ready[ingressKey] = c
		}
	}
	for name := range existing {
		if err := api.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			s.Log.Printf("removing certificate %s: %v", name, err)
		}
		// cert-manager leaves the Secret behind.
		err := s.CS.CoreV1().Secrets(s.Namespace).Delete(ctx, name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			s.Log.Printf("removing secret %s: %v", name, err)
		}
		delete(s.certCache, name)
	}
	return ready, nil
}

func sameSpec(a, b *unstructured.Unstructured) bool {
	for _, f := range []string{"dnsNames", "ipAddresses"} {
		x, _, _ := unstructured.NestedStringSlice(a.Object, "spec", f) //nolint:errcheck // absent is empty
		y, _, _ := unstructured.NestedStringSlice(b.Object, "spec", f) //nolint:errcheck // absent is empty
		if !slices.Equal(x, y) {
			return false
		}
	}
	return true
}

type cachedCert struct {
	cert    *tls.Certificate
	version string
}

// loadCert reads an issued certificate's Secret, parsing it again only when
// it changed (cert-manager renews it in place).
func (s *Server) loadCert(ctx context.Context, name string) (*tls.Certificate, bool) {
	sec, err := s.CS.CoreV1().Secrets(s.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, false // not issued yet
	}
	if c, ok := s.certCache[name]; ok && c.version == sec.ResourceVersion {
		return c.cert, true
	}
	c, err := parseCert(sec)
	if err != nil {
		s.Log.Printf("certificate %s: %v", name, err)
		return nil, false
	}
	s.certCache[name] = cachedCert{version: sec.ResourceVersion, cert: c}
	return c, true
}

func parseCert(sec *corev1.Secret) (*tls.Certificate, error) {
	c, err := tls.X509KeyPair(sec.Data[corev1.TLSCertKey], sec.Data[corev1.TLSPrivateKeyKey])
	if err != nil {
		return nil, err
	}
	// The issuing CA rides along in ca.crt; clients that trust it need the
	// chain to name it, so serve it after the leaf.
	if ca := sec.Data["ca.crt"]; len(ca) > 0 {
		for _, der := range pemBlocks(ca) {
			if !slices.ContainsFunc(c.Certificate, func(b []byte) bool { return bytes.Equal(b, der) }) {
				c.Certificate = append(c.Certificate, der)
			}
		}
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return nil, err
	}
	c.Leaf = leaf
	return &c, nil
}

// pemBlocks are the DER bytes of every CERTIFICATE block in b.
func pemBlocks(b []byte) [][]byte {
	var out [][]byte
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			return out
		}
		if blk.Type == "CERTIFICATE" {
			out = append(out, blk.Bytes)
		}
	}
}

// pickCert chooses the certificate for a TLS hello: the first whose names cover
// the server name, else the first, as an ALB serves its default certificate.
func pickCert(certs []*tls.Certificate, serverName string) *tls.Certificate {
	if len(certs) == 0 {
		return nil
	}
	if serverName != "" {
		for _, c := range certs {
			if c.Leaf != nil && c.Leaf.VerifyHostname(serverName) == nil {
				return c
			}
		}
	}
	return certs[0]
}
