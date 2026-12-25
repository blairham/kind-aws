// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package alb

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func freePort(t *testing.T) int32 {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port //nolint:forcetypeassert // a TCP listener
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return int32(port)
}

// One reconcile opens the listener, publishes it through the Service on its
// host port, routes to the backend and writes the address; removing the
// Ingress closes the listener and removes the Service.
func TestServerLifecycle(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, "from the backend"); err != nil {
			t.Error(err)
		}
	}))
	defer backend.Close()
	_, bport, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	port := freePort(t)
	ing := ingress(t, `
metadata:
  name: web
  namespace: app
  annotations:
    alb.ingress.kubernetes.io/listen-ports: '[{"HTTP": `+itoa(port)+`}]'
spec:
  ingressClassName: alb
  rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]
`)
	httpsOnly := ingress(t, `
metadata:
  name: tls
  namespace: app
  annotations: {alb.ingress.kubernetes.io/listen-ports: '[{"HTTPS": 443}]'}
spec: {ingressClassName: alb}
status: {loadBalancer: {ingress: [{ip: 127.0.0.1}]}}
`)
	cs := fake.NewClientset(ing, httpsOnly)
	s := &Server{
		CS: cs, Log: log.New(io.Discard, "", 0), Namespace: "kind-aws", Service: "alb", Class: "own",
		Selector: map[string]string{"kind-aws/app": "alb"}, Address: "127.0.0.1",
		HostPorts: map[int32]int32{port: 18088}, listeners: map[int32]*listener{},
	}
	defer s.closeAll(t.Context())
	if err := s.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc, err := cs.CoreV1().Services("kind-aws").Get(t.Context(), "alb", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Type != corev1.ServiceTypeLoadBalancer || *svc.Spec.LoadBalancerClass != "own" ||
		len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != 18088 || svc.Spec.Ports[0].TargetPort.IntVal != port {
		t.Fatalf("service %+v", svc.Spec)
	}
	for name, want := range map[string]string{"web": "127.0.0.1", "tls": ""} {
		got, gerr := cs.NetworkingV1().Ingresses("app").Get(t.Context(), name, metav1.GetOptions{})
		if gerr != nil {
			t.Fatal(gerr)
		}
		ip := ""
		if lb := got.Status.LoadBalancer.Ingress; len(lb) > 0 {
			ip = lb[0].IP
		}
		if ip != want {
			t.Errorf("%s status: %q, want %q", name, ip, want)
		}
	}

	// The listener serves: point its rule at the test backend.
	s.listeners[port].handler.Load().Rules[0].Action.Forward[0].Addr = net.JoinHostPort("127.0.0.1", bport)
	res, err := http.Get("http://127.0.0.1:" + strconv.Itoa(int(port)) + "/anything") //nolint:noctx // a test
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body) //nolint:errcheck // compared below
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if string(body) != "from the backend" {
		t.Errorf("listener answered %q", body)
	}

	if err := cs.NetworkingV1().Ingresses("app").Delete(t.Context(), "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.listeners) != 0 {
		t.Errorf("listeners left: %v", s.listeners)
	}
	if _, err := cs.CoreV1().Services("kind-aws").Get(t.Context(), "alb", metav1.GetOptions{}); err == nil {
		t.Error("the Service outlived its last listener")
	}
	var d net.Dialer
	if c, err := d.DialContext(t.Context(), "tcp", "127.0.0.1:"+strconv.Itoa(int(port))); err == nil {
		_ = c.Close() //nolint:errcheck // a test
		t.Error("the closed listener still accepts")
	}
}

// On a cluster kind-aws did not make, the router's Service is the cluster's
// own load balancer's (no class), and a served Ingress's status is the
// address that load balancer gives the Service: none until it has one, then
// its IP or hostname.
func TestOnAnotherClusterTheClustersLoadBalancerPublishes(t *testing.T) {
	port := freePort(t)
	ing := ingress(t, `
metadata:
  name: web
  namespace: app
  annotations:
    alb.ingress.kubernetes.io/listen-ports: '[{"HTTP": `+itoa(port)+`}]'
spec:
  ingressClassName: alb
  rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]
`)
	cs := fake.NewClientset(ing)
	s := &Server{
		CS: cs, Log: log.New(io.Discard, "", 0), Namespace: "kind-aws", Service: "alb",
		Selector: map[string]string{"kind-aws/app": "alb"}, listeners: map[int32]*listener{},
	}
	defer s.closeAll(t.Context())
	status := func() []networkingv1.IngressLoadBalancerIngress {
		t.Helper()
		if err := s.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, err := cs.NetworkingV1().Ingresses("app").Get(t.Context(), "web", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return got.Status.LoadBalancer.Ingress
	}
	if got := status(); len(got) != 0 {
		t.Errorf("status before the Service has an address: %+v, want none", got)
	}
	svc, err := cs.CoreV1().Services("kind-aws").Get(t.Context(), "alb", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.LoadBalancerClass != nil {
		t.Errorf("the Service's class is %q, want the cluster's default", *svc.Spec.LoadBalancerClass)
	}
	for _, given := range []corev1.LoadBalancerIngress{{IP: "172.18.0.3"}, {Hostname: "lb.example.test"}} {
		svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{given}
		if svc, err = cs.CoreV1().Services("kind-aws").UpdateStatus(t.Context(), svc, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := status(); len(got) != 1 || got[0].IP != given.IP || got[0].Hostname != given.Hostname {
			t.Errorf("status with the Service at %+v: %+v", given, got)
		}
	}
}
