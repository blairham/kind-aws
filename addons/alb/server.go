// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package alb

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// fieldManager is the router's name in managedFields.
const fieldManager = "kind-aws-alb"

// isDefaultClass is the annotation that makes an IngressClass the default.
const isDefaultClass = "ingressclass.kubernetes.io/is-default-class"

// Server is the router: it opens a listener for every HTTP port the served
// Ingresses ask for, keeps its own Service's ports equal to them, and writes
// Address into each served Ingress's status.
type Server struct {
	CS  kubernetes.Interface
	Log *log.Logger
	// Namespace and Service name the router's own LoadBalancer Service, and
	// Selector its pods.
	Namespace, Service string
	Selector           map[string]string
	Labels             map[string]string
	// Class is the Service's loadBalancerClass, the one that publishes it;
	// empty is the cluster's default load balancer.
	Class string
	// Address is what the Ingresses' status says; empty is the address the
	// Service is given, once it has one.
	Address string
	// HostPorts maps a listener port to the port it is published on, where
	// they differ.
	HostPorts map[int32]int32
	// Dyn and Issuer are for HTTPS: cert-manager's Certificates, from the
	// ClusterIssuer that stands in for ACM.
	Dyn    dynamic.Interface
	Issuer string

	certCache map[string]cachedCert

	listeners map[int32]*listener
	problems  []string
}

type listener struct {
	srv     *http.Server
	handler atomic.Pointer[Listener]
	secure  bool
}

func (l *listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.handler.Load().ServeHTTP(w, r)
}

// Run reconciles every interval until ctx ends, then closes the listeners.
func (s *Server) Run(ctx context.Context, every time.Duration) error {
	s.listeners = map[int32]*listener{}
	s.certCache = map[string]cachedCert{}
	defer s.closeAll(context.WithoutCancel(ctx))
	for {
		if err := s.reconcile(ctx); err != nil && ctx.Err() == nil {
			s.Log.Printf("reconcile: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

func (s *Server) reconcile(ctx context.Context) error {
	ings, err := s.CS.NetworkingV1().Ingresses("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	albDefault := false
	if ic, gerr := s.CS.NetworkingV1().IngressClasses().Get(ctx, ClassName, metav1.GetOptions{}); gerr == nil {
		albDefault = ic.Annotations[isDefaultClass] == "true"
	}
	svcs, err := s.CS.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	byName := map[string]*corev1.Service{}
	for i := range svcs.Items {
		byName[svcs.Items[i].Namespace+"/"+svcs.Items[i].Name] = &svcs.Items[i]
	}
	var served []*networkingv1.Ingress
	for i := range ings.Items {
		if Serves(&ings.Items[i], albDefault) {
			served = append(served, &ings.Items[i])
		}
	}
	t := Build(served, func(ns, n string) (*corev1.Service, bool) {
		svc, ok := byName[ns+"/"+n]
		return svc, ok
	})
	if !slices.Equal(t.Problems, s.problems) {
		for _, p := range t.Problems {
			s.Log.Print(p)
		}
		s.problems = t.Problems
	}
	certs := map[string]*tls.Certificate{}
	if len(t.Certs) > 0 || s.Dyn != nil {
		if s.Dyn == nil {
			s.Log.Print("HTTPS listeners need cert-manager, and this router has no client for it")
		} else if certs, err = s.syncCerts(ctx, t); err != nil {
			s.Log.Printf("certificates: %v", err)
		}
	}
	s.listen(ctx, t, certs)
	if err := s.syncService(ctx); err != nil {
		return fmt.Errorf("service: %w", err)
	}
	addr, err := s.address(ctx)
	if err != nil {
		return fmt.Errorf("service: %w", err)
	}
	for _, ing := range served {
		var want networkingv1.IngressLoadBalancerIngress
		if slices.Contains(t.Served, key(ing)) {
			want = addr
		}
		s.setStatus(ctx, ing, want)
	}
	return nil
}

// listen opens the ports t has and the router does not, swaps the rules of
// those it has, and closes the rest.
func (s *Server) listen(ctx context.Context, t Table, certs map[string]*tls.Certificate) {
	for port, rules := range t.Ports {
		h := &Listener{Port: port, Rules: rules, Log: s.Log}
		for _, ingressKey := range t.PortCerts[port] {
			if c, ok := certs[ingressKey]; ok {
				h.Certs = append(h.Certs, c)
			}
		}
		if l, ok := s.listeners[port]; ok {
			if l.secure == t.Secure[port] {
				l.handler.Store(h)
				continue
			}
			s.close(ctx, port, l) // the protocol changed: reopen
		}
		s.open(ctx, port, t.Secure[port], h)
	}
	for port, l := range s.listeners {
		if _, ok := t.Ports[port]; !ok {
			s.close(ctx, port, l)
		}
	}
}

// open starts a listener on port serving h, over TLS when secure.
func (s *Server) open(ctx context.Context, port int32, secure bool, h *Listener) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(int(port)))
	if err != nil {
		s.Log.Printf("listening on %d: %v", port, err)
		return
	}
	l := &listener{secure: secure}
	l.handler.Store(h)
	l.srv = &http.Server{Handler: l, ReadHeaderTimeout: 30 * time.Second}
	if secure {
		l.srv.TLSConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
				if c := pickCert(l.handler.Load().Certs, hello.ServerName); c != nil {
					return c, nil
				}
				return nil, fmt.Errorf("port %d has no certificate issued yet", port)
			},
		}
		ln = tls.NewListener(ln, l.srv.TLSConfig)
	}
	go func() {
		if err := l.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.Log.Printf("port %d: %v", port, err)
		}
	}()
	s.listeners[port] = l
	s.Log.Printf("listening on %d (%s)", port, scheme(secure))
}

func (s *Server) close(ctx context.Context, port int32, l *listener) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := l.srv.Shutdown(ctx); err != nil {
		s.Log.Printf("closing %d: %v", port, err)
	}
	delete(s.listeners, port)
	s.Log.Printf("closed %d", port)
}

func (s *Server) closeAll(ctx context.Context) {
	for port, l := range s.listeners {
		s.close(ctx, port, l)
	}
}

// ports are the Service ports for the open listeners.
func (s *Server) ports() []corev1.ServicePort {
	out := make([]corev1.ServicePort, 0, len(s.listeners))
	for _, port := range slices.Sorted(maps.Keys(s.listeners)) {
		host := port
		if p, ok := s.HostPorts[port]; ok {
			host = p
		}
		out = append(out, corev1.ServicePort{
			Name: strings.ToLower(
				scheme(s.listeners[port].secure),
			) + "-" + strconv.Itoa(
				int(port),
			),
			Protocol:   corev1.ProtocolTCP,
			Port:       host,
			TargetPort: intstr.FromInt32(port),
		})
	}
	return out
}

// syncService keeps the router's Service publishing exactly its listeners,
// and removes it when there are none (a LoadBalancer Service needs a port).
func (s *Server) syncService(ctx context.Context) error {
	api := s.CS.CoreV1().Services(s.Namespace)
	want := s.ports()
	cur, err := api.Get(ctx, s.Service, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if len(want) == 0 {
			return nil
		}
		spec := corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, Selector: s.Selector, Ports: want}
		if s.Class != "" {
			class := s.Class
			spec.LoadBalancerClass = &class
		}
		_, err = api.Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: s.Service, Namespace: s.Namespace, Labels: s.Labels},
			Spec:       spec,
		}, metav1.CreateOptions{FieldManager: fieldManager})
		return err
	case err != nil:
		return err
	case len(want) == 0:
		return api.Delete(ctx, s.Service, metav1.DeleteOptions{})
	case samePorts(cur.Spec.Ports, want):
		return nil
	}
	cur.Spec.Ports = want
	_, err = api.Update(ctx, cur, metav1.UpdateOptions{FieldManager: fieldManager})
	return err
}

func samePorts(a, b []corev1.ServicePort) bool {
	return slices.EqualFunc(a, b, func(x, y corev1.ServicePort) bool {
		return x.Name == y.Name && x.Port == y.Port && x.TargetPort == y.TargetPort
	})
}

// address is what a served Ingress's status says: Address, or without one
// the router's Service's own, the zero value until it has one.
func (s *Server) address(ctx context.Context) (networkingv1.IngressLoadBalancerIngress, error) {
	if s.Address != "" {
		return networkingv1.IngressLoadBalancerIngress{IP: s.Address}, nil
	}
	svc, err := s.CS.CoreV1().Services(s.Namespace).Get(ctx, s.Service, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return networkingv1.IngressLoadBalancerIngress{}, nil
	case err != nil:
		return networkingv1.IngressLoadBalancerIngress{}, err
	}
	for _, in := range svc.Status.LoadBalancer.Ingress {
		if in.IP != "" || in.Hostname != "" {
			return networkingv1.IngressLoadBalancerIngress{IP: in.IP, Hostname: in.Hostname}, nil
		}
	}
	return networkingv1.IngressLoadBalancerIngress{}, nil
}

// setStatus makes addr the Ingress's only load balancer ingress, or clears
// it when addr is the zero value.
func (s *Server) setStatus(
	ctx context.Context,
	ing *networkingv1.Ingress,
	addr networkingv1.IngressLoadBalancerIngress,
) {
	var want []networkingv1.IngressLoadBalancerIngress
	if addr.IP != "" || addr.Hostname != "" {
		want = []networkingv1.IngressLoadBalancerIngress{addr}
	}
	cur := ing.Status.LoadBalancer.Ingress
	if len(cur) == len(want) && (len(want) == 0 || (cur[0].IP == addr.IP && cur[0].Hostname == addr.Hostname)) {
		return
	}
	ing.Status.LoadBalancer.Ingress = want
	_, err := s.CS.NetworkingV1().Ingresses(ing.Namespace).UpdateStatus(ctx, ing,
		metav1.UpdateOptions{FieldManager: fieldManager})
	if err != nil {
		s.Log.Printf("%s: status: %v", key(ing), err)
	}
}
