// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package alb

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

// foreverWeb is ForeverLauncher's Ingress as it runs on EKS.
const foreverWeb = `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web
  namespace: forever
  annotations:
    alb.ingress.kubernetes.io/load-balancer-name: forever-web
    alb.ingress.kubernetes.io/scheme: internet-facing
    alb.ingress.kubernetes.io/target-type: ip
    alb.ingress.kubernetes.io/listen-ports: '[{"HTTP": 80}]'
    alb.ingress.kubernetes.io/healthcheck-path: /healthz
spec:
  ingressClassName: alb
  rules:
    - http:
        paths:
          - path: /
            pathType: Prefix
            backend: { service: { name: web, port: { number: 8000 } } }
`

func ingress(t *testing.T, doc string) *networkingv1.Ingress {
	t.Helper()
	var ing networkingv1.Ingress
	if err := yaml.Unmarshal([]byte(doc), &ing); err != nil {
		t.Fatal(err)
	}
	return &ing
}

func noServices(string, string) (*corev1.Service, bool) { return nil, false }

// decide is the action the listener on port takes for a request.
func decide(t *testing.T, tbl Table, port int32, rawURL string) (*Rule, bool) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	r := &http.Request{Method: http.MethodGet, URL: u, Host: u.Host}
	for i := range tbl.Ports[port] {
		if tbl.Ports[port][i].Matches(r) {
			return &tbl.Ports[port][i], true
		}
	}
	return nil, false
}

func TestForeverWebIngress(t *testing.T) {
	ing := ingress(t, foreverWeb)
	if !Serves(ing, false) {
		t.Fatal("an ingressClassName: alb Ingress is not served")
	}
	tbl := Build([]*networkingv1.Ingress{ing}, noServices)
	if len(tbl.Ports) != 1 || len(tbl.Ports[80]) == 0 || len(tbl.Problems) != 0 {
		t.Fatalf("ports %v, problems %v; want rules on 80 only and no problems", tbl.Ports, tbl.Problems)
	}
	for _, p := range []string{"/", "/healthz", "/api/games"} {
		r, ok := decide(t, tbl, 80, "http://localhost"+p)
		if !ok || r.Action.Forward[0].Addr != "web.forever.svc:8000" {
			t.Errorf("%s: rule %+v, %v; want a forward to web.forever.svc:8000", p, r, ok)
		}
	}
	if tbl.Served[0] != "forever/web" {
		t.Errorf("served %v", tbl.Served)
	}
}

func TestServes(t *testing.T) {
	other := "nginx"
	alb := ClassName
	for _, tc := range []struct {
		class      *string
		legacy     string
		albDefault bool
		want       bool
	}{
		{class: &alb, want: true},
		{class: &other, albDefault: true, want: false},
		{legacy: "alb", want: true},
		{legacy: "nginx", albDefault: true, want: false},
		{want: false},
		{albDefault: true, want: true},
	} {
		ing := &networkingv1.Ingress{Spec: networkingv1.IngressSpec{IngressClassName: tc.class}}
		if tc.legacy != "" {
			ing.Annotations = map[string]string{legacyClass: tc.legacy}
		}
		if got := Serves(ing, tc.albDefault); got != tc.want {
			t.Errorf("%+v: Serves = %v", tc, got)
		}
	}
}

// Prefix /api matches /api and /api/..., never /apix; Exact only itself; and
// the first matching rule in written order wins, as on an ALB.
func TestPathsAndOrder(t *testing.T) {
	ing := ingress(t, `
metadata: {name: a, namespace: ns}
spec:
  ingressClassName: alb
  rules:
    - host: "*.example.com"
      http:
        paths:
          - {path: /api, pathType: Prefix, backend: {service: {name: api, port: {number: 1}}}}
          - {path: /login, pathType: Exact, backend: {service: {name: login, port: {number: 2}}}}
          - {path: /, pathType: Prefix, backend: {service: {name: site, port: {number: 3}}}}
    - http:
        paths:
          - {path: /*.png, pathType: ImplementationSpecific, backend: {service: {name: img, port: {number: 4}}}}
`)
	tbl := Build([]*networkingv1.Ingress{ing}, noServices)
	for _, tc := range []struct{ url, want string }{
		{"http://www.example.com/api", "api.ns.svc:1"},
		{"http://www.example.com/api/v1", "api.ns.svc:1"},
		{"http://www.example.com/apix", "site.ns.svc:3"},
		{"http://WWW.Example.com:8080/login", "login.ns.svc:2"},
		{"http://www.example.com/login/x", "site.ns.svc:3"},
		{"http://other.org/a/b.png", "img.ns.svc:4"},
		{"http://other.org/a", ""},
	} {
		r, ok := decide(t, tbl, 80, tc.url)
		got := ""
		if ok {
			got = r.Action.Forward[0].Addr
		}
		if got != tc.want {
			t.Errorf("%s: forwards to %q, want %q", tc.url, got, tc.want)
		}
	}
}

// Ingresses are ordered by group.order, then namespace/name; an Ingress
// listens on its listen-ports' HTTP entries only.
func TestGroupOrderAndListenPorts(t *testing.T) {
	mk := func(name, order, ports string, port int32) *networkingv1.Ingress {
		return ingress(t, `
metadata:
  name: `+name+`
  namespace: ns
  annotations:
    alb.ingress.kubernetes.io/group.order: "`+order+`"
    alb.ingress.kubernetes.io/listen-ports: '`+ports+`'
spec:
  ingressClassName: alb
  rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: `+name+`, port: {number: `+itoa(port)+`}}}}]}}]
`)
	}
	tbl := Build([]*networkingv1.Ingress{
		mk("b", "1", `[{"HTTP": 80}]`, 1),
		mk("a", "2", `[{"HTTP": 80}, {"HTTP": 8080}, {"HTTPS": 443}]`, 2),
	}, noServices)
	if r, _ := decide(t, tbl, 80, "http://h/"); r.Source != "ns/b" {
		t.Errorf("port 80 is decided by %s; group.order 1 comes first", r.Source)
	}
	if r, _ := decide(t, tbl, 8080, "http://h/"); r == nil || r.Source != "ns/a" {
		t.Errorf("port 8080: %+v", r)
	}
	if _, ok := tbl.Ports[443]; ok {
		t.Error("an HTTPS listener was opened without a certificate")
	}
	only := Build([]*networkingv1.Ingress{mk("c", "0", `[{"HTTPS": 443}]`, 3)}, noServices)
	if len(only.Ports) != 0 || len(only.Served) != 0 || len(only.Problems) != 1 {
		t.Errorf("an HTTPS-only Ingress: ports %v, served %v, problems %v", only.Ports, only.Served, only.Problems)
	}
}

func TestAnnotationActionsAndNamedPorts(t *testing.T) {
	svcs := func(ns, n string) (*corev1.Service, bool) {
		if ns == "ns" && n == "named" {
			return &corev1.Service{Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "http", Port: 8080}}}}, true
		}
		return nil, false
	}
	ing := ingress(t, `
metadata:
  name: a
  namespace: ns
  annotations:
    alb.ingress.kubernetes.io/actions.gone: '{"type":"fixed-response","fixedResponseConfig":{"contentType":"text/plain","statusCode":"410","messageBody":"gone"}}'
    alb.ingress.kubernetes.io/actions.moved: '{"type":"redirect","redirectConfig":{"path":"/new/#{path}","statusCode":"HTTP_301"}}'
    alb.ingress.kubernetes.io/actions.split: '{"type":"forward","forwardConfig":{"targetGroups":[{"serviceName":"named","servicePort":"http","weight":100},{"serviceName":"zero","servicePort":81,"weight":0}]}}'
spec:
  ingressClassName: alb
  rules:
    - http:
        paths:
          - {path: /gone, pathType: Exact, backend: {service: {name: gone, port: {name: use-annotation}}}}
          - {path: /old, pathType: Prefix, backend: {service: {name: moved, port: {name: use-annotation}}}}
          - {path: /split, pathType: Exact, backend: {service: {name: split, port: {name: use-annotation}}}}
          - {path: /named, pathType: Exact, backend: {service: {name: named, port: {name: http}}}}
          - {path: /missing, pathType: Exact, backend: {service: {name: missing, port: {name: http}}}}
`)
	tbl := Build([]*networkingv1.Ingress{ing}, svcs)
	if len(tbl.Problems) != 1 || !strings.Contains(tbl.Problems[0], "missing") {
		t.Errorf("problems %v; want the missing Service only", tbl.Problems)
	}
	l := &Listener{Port: 80, Rules: tbl.Ports[80], Log: log.New(io.Discard, "", 0)}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest("GET", "http://h/gone", nil))
	if rec.Code != 410 || rec.Body.String() != "gone" || rec.Header().Get("Content-Type") != "text/plain" {
		t.Errorf("fixed response: %d %q %q", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	rec = httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest("GET", "http://h:80/old/page?x=1", nil))
	if rec.Code != 301 || rec.Header().Get("Location") != "http://h/new/old/page?x=1" {
		t.Errorf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for range 20 {
		if r, _ := decide(t, tbl, 80, "http://h/split"); pick(r.Action.Forward) != "named.ns.svc:8080" {
			t.Fatal("a weight-0 target group was picked")
		}
	}
	if r, _ := decide(t, tbl, 80, "http://h/named"); r.Action.Forward[0].Addr != "named.ns.svc:8080" {
		t.Errorf("a named port resolved to %s", r.Action.Forward[0].Addr)
	}
	rec = httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest("GET", "http://h/nothing", nil))
	if rec.Code != 404 {
		t.Errorf("unmatched: %d, want ALB's 404", rec.Code)
	}
}

// The forward keeps the client's Host and says where the request came in.
func TestForwardHeaders(t *testing.T) {
	var got *http.Request
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r }))
	defer backend.Close()
	addr := strings.TrimPrefix(backend.URL, "http://")
	l := &Listener{Port: 80, Log: log.New(io.Discard, "", 0), Rules: []Rule{{Path: "/*", Action: Action{
		Forward: []Target{{Addr: addr, Weight: 1}},
	}}}}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest("GET", "http://site.example/x", nil))
	if rec.Code != 200 || got == nil {
		t.Fatalf("forward: %d", rec.Code)
	}
	if got.Host != "site.example" || got.Header.Get("X-Forwarded-Port") != "80" ||
		got.Header.Get("X-Forwarded-Proto") != "http" || got.Header.Get("X-Forwarded-For") == "" {
		t.Errorf("host %q, headers %v", got.Host, got.Header)
	}
	l.Rules[0].Action.Forward[0].Addr = "127.0.0.1:1"
	rec = httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest("GET", "http://site.example/x", nil))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("an unreachable target: %d, want 502", rec.Code)
	}
}

func TestGlob(t *testing.T) {
	for _, tc := range []struct {
		p, s string
		want bool
	}{
		{"/*", "/", true},
		{"/*", "/a/b", true},
		{"/a?c", "/abc", true},
		{"/a?c", "/ac", false},
		{"*.x.com", "a.b.x.com", true},
		{"*.x.com", "x.com", false},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbY", false},
	} {
		if got := glob(tc.p, tc.s); got != tc.want {
			t.Errorf("glob(%q, %q) = %v", tc.p, tc.s, got)
		}
	}
}
