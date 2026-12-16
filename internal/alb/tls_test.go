// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package alb

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// The HTTPS shape ForeverLauncher's k8s/README documents for a domain.
const httpsWeb = `
metadata:
  name: web
  namespace: forever
  annotations:
    alb.ingress.kubernetes.io/certificate-arn: arn:aws:acm:us-east-1:000000000000:certificate/abc
    alb.ingress.kubernetes.io/listen-ports: '[{"HTTP": 80}, {"HTTPS": 443}]'
    alb.ingress.kubernetes.io/ssl-redirect: "443"
spec:
  ingressClassName: alb
  rules:
    - host: example.com
      http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 8000}}}}]}
    - host: www.example.com
      http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 8000}}}}]}
`

func TestHTTPSListenersAndSSLRedirect(t *testing.T) {
	tbl := Build([]*networkingv1.Ingress{ingress(t, httpsWeb)}, noServices)
	if !tbl.Secure[443] || tbl.Secure[80] || len(tbl.Problems) != 0 {
		t.Fatalf("secure %v, problems %v", tbl.Secure, tbl.Problems)
	}
	if !slices.Equal(tbl.Certs["forever/web"], []string{"example.com", "www.example.com"}) ||
		!slices.Equal(tbl.PortCerts[443], []string{"forever/web"}) {
		t.Fatalf("certs %v, port certs %v", tbl.Certs, tbl.PortCerts)
	}
	// ssl-redirect: every HTTP request goes to HTTPS, first.
	r, ok := decide(t, tbl, 80, "http://example.com/x?y=1")
	if !ok || r.Action.Redirect == nil {
		t.Fatalf("port 80: %+v", r)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/x?y=1", nil) //nolint:noctx // a test
	if got := r.Action.Redirect.location(req, 80); got != "https://example.com/x?y=1" {
		t.Errorf("redirect to %q", got)
	}
	if r, _ := decide(t, tbl, 443, "https://www.example.com/"); r == nil || r.Action.Forward == nil {
		t.Errorf("port 443 does not forward: %+v", r)
	}
}

func TestHTTPSDefaultsAndDiscovery(t *testing.T) {
	// A certificate and no listen-ports: 443 only, as the controller does.
	arnOnly := ingress(t, `
metadata: {name: a, namespace: ns, annotations: {alb.ingress.kubernetes.io/certificate-arn: arn:x}}
spec: {ingressClassName: alb, rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: s, port: {number: 1}}}}]}}]}
`)
	// HTTPS with no ARN: ACM's discovery finds one by the hosts.
	discovered := ingress(t, `
metadata: {name: b, namespace: ns, annotations: {alb.ingress.kubernetes.io/listen-ports: '[{"HTTPS": 8443}]'}}
spec:
  ingressClassName: alb
  tls: [{hosts: [api.example.com]}]
  rules: [{host: api.example.com, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: s, port: {number: 1}}}}]}}]
`)
	// An HTTP listener on a port another Ingress serves HTTPS on is refused.
	clash := ingress(t, `
metadata: {name: c, namespace: ns, annotations: {alb.ingress.kubernetes.io/listen-ports: '[{"HTTP": 443}]'}}
spec: {ingressClassName: alb}
`)
	tbl := Build([]*networkingv1.Ingress{arnOnly, discovered, clash}, noServices)
	if !tbl.Secure[443] || !tbl.Secure[8443] || len(tbl.Ports) != 2 {
		t.Fatalf("ports %v, secure %v", tbl.Ports, tbl.Secure)
	}
	if hosts, ok := tbl.Certs["ns/a"]; !ok || len(hosts) != 0 {
		t.Errorf("ns/a needs a certificate with no hosts: %v, %v", hosts, ok)
	}
	if !slices.Equal(tbl.Certs["ns/b"], []string{"api.example.com"}) {
		t.Errorf("ns/b: %v", tbl.Certs["ns/b"])
	}
	if len(tbl.Problems) != 1 || !strings.Contains(tbl.Problems[0], "ns/c: port 443 is already an HTTPS listener") {
		t.Errorf("problems %v", tbl.Problems)
	}
}

func TestCertName(t *testing.T) {
	long := strings.Repeat("n", 60) + "/" + strings.Repeat("i", 60)
	for _, k := range []string{"forever/web", long} {
		n := certName(k)
		if len(n) > 63 || n != certName(k) || !strings.HasPrefix(n, "alb-") {
			t.Errorf("certName(%q) = %q", k, n)
		}
	}
	if certName("a/b-c") == certName("a-b/c") {
		t.Error("two Ingresses share a certificate name")
	}
}

// testCA issues certificates for names, signed by one CA.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kind-eks test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der) //nolint:errcheck // just made
	return &testCA{cert: c, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// secret is what cert-manager writes for a certificate of names.
func (ca *testCA) secret(t *testing.T, ns, name string, names ...string) *corev1.Secret {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, ResourceVersion: "1"},
		Data: map[string][]byte{
			corev1.TLSCertKey:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}),
			"ca.crt":                ca.pem,
		},
	}
}

func TestPickCertBySNI(t *testing.T) {
	ca := newCA(t)
	a, err := parseCert(ca.secret(t, "x", "a", "a.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseCert(ca.secret(t, "x", "b", "*.b.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Certificate) != 2 {
		t.Errorf("the chain has %d certificates; want the leaf and the CA", len(a.Certificate))
	}
	certs := []*tls.Certificate{a, b}
	for sni, want := range map[string]*tls.Certificate{"x.b.example.com": b, "a.example.com": a, "other": a, "": a} {
		if got := pickCert(certs, sni); got != want {
			t.Errorf("SNI %q picked the wrong certificate", sni)
		}
	}
}

// The server asks cert-manager for a certificate of the Ingress's hosts and,
// once the Secret exists, serves HTTPS with it, chained to the CA; when the
// Ingress goes, the Certificate and its Secret go too.
func TestServerHTTPS(t *testing.T) {
	ca := newCA(t)
	port := freePort(t)
	ing := ingress(t, strings.ReplaceAll(httpsWeb, `{"HTTPS": 443}`, `{"HTTPS": `+itoa(port)+`}`))
	ing.Annotations[annListenPorts] = `[{"HTTPS": ` + itoa(port) + `}]`
	delete(ing.Annotations, annSSLRedirect)
	cs := fake.NewClientset(ing)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"})
	s := &Server{
		CS: cs, Dyn: dyn, Issuer: "kind-eks-ca", Log: log.New(io.Discard, "", 0), Namespace: "kind-eks",
		Service: "alb", Class: "own", Address: "127.0.0.1",
		listeners: map[int32]*listener{}, certCache: map[string]cachedCert{},
	}
	defer s.closeAll(t.Context())
	if err := s.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	name := certName("forever/web")
	c, err := dyn.Resource(certificateGVR).Namespace("kind-eks").Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("no Certificate: %v", err)
	}
	dns, _, _ := unstructured.NestedStringSlice(c.Object, "spec", "dnsNames")        //nolint:errcheck // compared
	issuer, _, _ := unstructured.NestedString(c.Object, "spec", "issuerRef", "name") //nolint:errcheck // compared
	if !slices.Equal(dns, []string{"example.com", "www.example.com"}) || issuer != "kind-eks-ca" {
		t.Fatalf("certificate dnsNames %v, issuer %q", dns, issuer)
	}
	// Not issued yet: the port is open, and the handshake fails.
	if _, herr := tlsGet(t, port, "example.com", nil); herr == nil {
		t.Error("a handshake succeeded with no certificate issued")
	}
	// cert-manager issues it.
	if _, cerr := cs.CoreV1().Secrets("kind-eks").Create(t.Context(),
		ca.secret(t, "kind-eks", name, "example.com", "www.example.com"), metav1.CreateOptions{}); cerr != nil {
		t.Fatal(cerr)
	}
	if rerr := s.reconcile(t.Context()); rerr != nil {
		t.Fatal(rerr)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca.pem)
	state, err := tlsGet(t, port, "www.example.com", pool)
	if err != nil {
		t.Fatalf("HTTPS with the CA trusted: %v", err)
	}
	chain := state.PeerCertificates
	if len(chain) != 2 || chain[1].Subject.CommonName != "kind-eks test CA" {
		t.Errorf("chain %v; want the leaf, then the CA", chain)
	}
	svc, err := cs.CoreV1().Services("kind-eks").Get(t.Context(), "alb", metav1.GetOptions{})
	if err != nil || svc.Spec.Ports[0].Name != "https-"+itoa(port) {
		t.Errorf("service ports %v, %v", svc, err)
	}

	if err := cs.NetworkingV1().Ingresses("forever").Delete(t.Context(), "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(certificateGVR).
		Namespace("kind-eks").
		Get(t.Context(), name, metav1.GetOptions{}); err == nil {
		t.Error("the Certificate outlived its Ingress")
	}
	if _, err := cs.CoreV1().Secrets("kind-eks").Get(t.Context(), name, metav1.GetOptions{}); err == nil {
		t.Error("the Secret outlived its Ingress")
	}
}

// tlsGet makes an HTTPS request to the port with sni; pool nil skips
// verification but still needs a handshake.
func tlsGet(t *testing.T, port int32, sni string, pool *x509.CertPool) (*tls.ConnectionState, error) {
	t.Helper()
	d := &tls.Dialer{
		Config: &tls.Config{ServerName: sni, RootCAs: pool, InsecureSkipVerify: pool == nil},
	} //nolint:gosec // see above
	conn, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		return nil, err
	}
	defer conn.Close() //nolint:errcheck // a test
	tc, ok := conn.(*tls.Conn)
	if !ok {
		t.Fatal("not a TLS connection")
	}
	st := tc.ConnectionState()
	return &st, nil
}
