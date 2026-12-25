// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package alb stands in for the Application Load Balancers the AWS Load
// Balancer Controller makes from Ingresses of class alb: one router in the
// cluster serves every such Ingress's HTTP listeners, with the controller's
// rule order, and its Service is published on this machine by the load
// balancer stand-in.
//
// It is public only because kind-aws's own CLI and image use it: it is not
// the add-on bundle's API, and may change in any release.
package alb

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
)

const (
	// ClassName is the IngressClass EKS's controller serves.
	ClassName = "alb"
	// Controller is that IngressClass's spec.controller.
	Controller = "ingress.k8s.aws/alb"

	annPrefix      = "alb.ingress.kubernetes.io/"
	annListenPorts = annPrefix + "listen-ports"
	annGroupName   = annPrefix + "group.name"
	annGroupOrder  = annPrefix + "group.order"
	annCertificate = annPrefix + "certificate-arn"
	annSSLRedirect = annPrefix + "ssl-redirect"
	annActions     = annPrefix + "actions."
	annConditions  = annPrefix + "conditions."
	legacyClass    = "kubernetes.io/ingress.class"

	// useAnnotation is the backend port name that means "the action is in
	// the actions.<service name> annotation".
	useAnnotation = "use-annotation"
)

// Table is every HTTP listener the Ingresses ask for: the rules for each
// port, in the order the load balancer evaluates them.
type Table struct {
	Ports map[int32][]Rule
	// Served are the Ingresses (namespace/name) with at least one listener
	// served; their status gets the address.
	Served []string
	// Problems are what was ignored, per Ingress, for the log.
	Problems []string
	// Secure are the HTTPS listeners.
	Secure map[int32]bool
	// Certs are the hosts each Ingress with an HTTPS listener needs a
	// certificate for, and PortCerts the Ingresses whose certificates an
	// HTTPS port offers, in rule order.
	Certs     map[string][]string
	PortCerts map[int32][]string
}

// Rule is one listener rule: conditions and an action.
type Rule struct {
	Source string // namespace/name of the Ingress
	Host   string // a host-header pattern; empty matches any host
	Path   string // a path pattern; empty matches any path
	Action Action
	Exact  bool // Path is an exact path, not a pattern
}

// Action is what a matched rule does.
type Action struct {
	Redirect *Redirect
	Fixed    *Fixed
	Forward  []Target
}

// Target is a Service port a forward sends to.
type Target struct {
	Addr   string // host:port, by the Service's cluster DNS name
	Weight int
}

// Redirect is ALB's redirect action; empty fields keep the request's value.
type Redirect struct {
	Protocol, Host, Port, Path, Query string
	Status                            int
}

// Fixed is ALB's fixed-response action.
type Fixed struct {
	ContentType string
	Body        string
	Status      int
}

// Lookup finds a Service, so a backend's port name can be resolved.
type Lookup func(namespace, name string) (*corev1.Service, bool)

// Serves reports whether the load balancer stand-in serves ing: class alb,
// by spec, by the legacy annotation, or by default when alb is the default
// class.
func Serves(ing *networkingv1.Ingress, albIsDefault bool) bool {
	switch {
	case ing.Spec.IngressClassName != nil:
		return *ing.Spec.IngressClassName == ClassName
	case ing.Annotations[legacyClass] != "":
		return ing.Annotations[legacyClass] == ClassName
	}
	return albIsDefault
}

// Build turns the served Ingresses into listener rules, in the AWS Load
// Balancer Controller's order: by group.order, then by namespace and name,
// then rules and paths as written.
func Build(ings []*networkingv1.Ingress, svc Lookup) Table {
	t := Table{
		Ports: map[int32][]Rule{}, Secure: map[int32]bool{},
		Certs: map[string][]string{}, PortCerts: map[int32][]string{},
	}
	ings = slices.Clone(ings)
	slices.SortStableFunc(ings, func(a, b *networkingv1.Ingress) int {
		if d := order(a) - order(b); d != 0 {
			if d < 0 {
				return -1
			}
			return 1
		}
		return strings.Compare(key(a), key(b))
	})
	var redirects []Rule
	redirectPorts := map[int32]bool{}
	for _, ing := range ings {
		src := key(ing)
		problem := func(format string, a ...any) {
			t.Problems = append(t.Problems, src+": "+fmt.Sprintf(format, a...))
		}
		ports, err := t.claimPorts(ing, problem)
		if err != nil {
			problem("%v", err)
			continue
		}
		if len(ports) == 0 {
			continue
		}
		for k := range ing.Annotations {
			if strings.HasPrefix(k, annConditions) {
				problem("%s is not supported: its rules match without those conditions", k)
			}
		}
		rules := ingressRules(ing, svc, problem)
		for _, p := range ports {
			t.Ports[p] = append(t.Ports[p], rules...)
		}
		if r, ok := sslRedirect(ing, problem); ok {
			for _, p := range ports {
				if !t.Secure[p] {
					redirects = append(redirects, r)
					redirectPorts[p] = true
				}
			}
		}
		t.Served = append(t.Served, src)
	}
	// ssl-redirect is the load balancer's highest-priority rule on its HTTP
	// listeners.
	for p := range redirectPorts {
		t.Ports[p] = append([]Rule{redirects[0]}, t.Ports[p]...)
	}
	defaultBackends(&t, ings, svc)
	return t
}

// claimPorts are the listeners ing gets: its HTTP ports, and its HTTPS ports
// when it has a certificate (an ARN, or hosts ACM's discovery would find one
// by). A port another Ingress already holds with the other protocol is
// refused: one listener has one protocol.
func (t *Table) claimPorts(ing *networkingv1.Ingress, problem func(string, ...any)) ([]int32, error) {
	httpPorts, httpsPorts, err := listenPorts(ing)
	if err != nil {
		return nil, err
	}
	hosts := ingressHosts(ing)
	if len(httpsPorts) > 0 && ing.Annotations[annCertificate] == "" && len(hosts) == 0 {
		problem("HTTPS listeners %v with no certificate-arn and no host to discover a certificate by: skipped", httpsPorts)
		httpsPorts = nil
	}
	var out []int32
	claim := func(p int32, secure bool) {
		if _, used := t.Ports[p]; used && t.Secure[p] != secure {
			problem("port %d is already an %s listener: skipped", p, scheme(t.Secure[p]))
			return
		}
		t.Secure[p] = secure
		out = append(out, p)
	}
	for _, p := range httpPorts {
		claim(p, false)
	}
	for _, p := range httpsPorts {
		claim(p, true)
		if t.Secure[p] && slices.Contains(out, p) {
			t.PortCerts[p] = append(t.PortCerts[p], key(ing))
			t.Certs[key(ing)] = hosts
		}
	}
	return out, nil
}

func scheme(secure bool) string {
	if secure {
		return "HTTPS"
	}
	return "HTTP"
}

// ingressHosts are the hosts an Ingress names, in its TLS section and its
// rules, each once.
func ingressHosts(ing *networkingv1.Ingress) []string {
	var out []string
	add := func(h string) {
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, tls := range ing.Spec.TLS {
		for _, h := range tls.Hosts {
			add(h)
		}
	}
	for _, r := range ing.Spec.Rules {
		add(r.Host)
	}
	return out
}

// sslRedirect is the rule alb.ingress.kubernetes.io/ssl-redirect asks for:
// every HTTP request to HTTPS on that port, with a 301.
func sslRedirect(ing *networkingv1.Ingress, problem func(string, ...any)) (Rule, bool) {
	v, ok := ing.Annotations[annSSLRedirect]
	if !ok {
		return Rule{}, false
	}
	if n, err := strconv.ParseInt(v, 10, 32); err != nil || n < 1 || n > 65535 {
		problem("%s: %q is not a port", annSSLRedirect, v)
		return Rule{}, false
	}
	return Rule{Source: key(ing), Action: Action{Redirect: &Redirect{
		Protocol: "HTTPS", Port: v, Status: http.StatusMovedPermanently,
	}}}, true
}

// defaultBackends makes each port's default action the first served
// Ingress's defaultBackend, after every rule.
func defaultBackends(t *Table, ings []*networkingv1.Ingress, svc Lookup) {
	for _, ing := range ings {
		if ing.Spec.DefaultBackend == nil || !slices.Contains(t.Served, key(ing)) {
			continue
		}
		httpPorts, httpsPorts, _ := listenPorts(ing) //nolint:errcheck // checked above, for a served Ingress
		ports := slices.Concat(httpPorts, httpsPorts)
		a, err := action(ing, *ing.Spec.DefaultBackend, svc)
		if err != nil {
			t.Problems = append(t.Problems, key(ing)+": default backend: "+err.Error())
			continue
		}
		for _, p := range ports {
			if !hasDefault(t.Ports[p]) {
				t.Ports[p] = append(t.Ports[p], Rule{Source: key(ing), Action: a})
			}
		}
	}
}

func hasDefault(rules []Rule) bool {
	return slices.ContainsFunc(rules, func(r Rule) bool { return r.Host == "" && r.Path == "" })
}

func key(ing *networkingv1.Ingress) string { return ing.Namespace + "/" + ing.Name }

func order(ing *networkingv1.Ingress) int64 {
	n, err := strconv.ParseInt(ing.Annotations[annGroupOrder], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// listenPorts are the Ingress's HTTP and HTTPS listener ports. Without the
// annotation the controller listens on 80, or on 443 when a certificate is
// set.
func listenPorts(ing *networkingv1.Ingress) (httpPorts, httpsPorts []int32, err error) {
	raw, ok := ing.Annotations[annListenPorts]
	if !ok {
		if ing.Annotations[annCertificate] != "" {
			return nil, []int32{443}, nil
		}
		return []int32{80}, nil, nil
	}
	var entries []map[string]int32
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", annListenPorts, err)
	}
	for _, e := range entries {
		for proto, port := range e {
			switch {
			case strings.EqualFold(proto, "HTTP") && !slices.Contains(httpPorts, port):
				httpPorts = append(httpPorts, port)
			case strings.EqualFold(proto, "HTTPS") && !slices.Contains(httpsPorts, port):
				httpsPorts = append(httpsPorts, port)
			}
		}
	}
	slices.Sort(httpPorts)
	slices.Sort(httpsPorts)
	return httpPorts, httpsPorts, nil
}

func ingressRules(ing *networkingv1.Ingress, svc Lookup, problem func(string, ...any)) []Rule {
	var out []Rule
	for _, r := range ing.Spec.Rules {
		if r.HTTP == nil {
			continue
		}
		for _, p := range r.HTTP.Paths {
			a, err := action(ing, p.Backend, svc)
			if err != nil {
				problem("%s%s: %v", r.Host, p.Path, err)
				continue
			}
			for _, rule := range pathRules(p) {
				rule.Source, rule.Host, rule.Action = key(ing), r.Host, a
				out = append(out, rule)
			}
		}
	}
	return out
}

// pathRules are the conditions the controller writes for an Ingress path:
// Exact is the path itself; Prefix /p is /p and /p/* (/ is /*);
// ImplementationSpecific is an ALB path pattern as written.
func pathRules(p networkingv1.HTTPIngressPath) []Rule {
	path := p.Path
	if path == "" {
		path = "/"
	}
	kind := networkingv1.PathTypeImplementationSpecific
	if p.PathType != nil {
		kind = *p.PathType
	}
	switch kind {
	case networkingv1.PathTypeExact:
		return []Rule{{Path: path, Exact: true}}
	case networkingv1.PathTypePrefix:
		trimmed := strings.TrimSuffix(path, "/")
		if trimmed == "" {
			return []Rule{{Path: "/*"}}
		}
		return []Rule{{Path: trimmed, Exact: true}, {Path: trimmed + "/*"}}
	}
	return []Rule{{Path: path}}
}

func action(ing *networkingv1.Ingress, b networkingv1.IngressBackend, svc Lookup) (Action, error) {
	if b.Service == nil {
		return Action{}, fmt.Errorf("only Service backends are supported")
	}
	if b.Service.Port.Name == useAnnotation {
		raw, ok := ing.Annotations[annActions+b.Service.Name]
		if !ok {
			return Action{}, fmt.Errorf("port use-annotation without %s%s", annActions, b.Service.Name)
		}
		return annotationAction(ing.Namespace, raw, svc)
	}
	addr, err := serviceAddr(ing.Namespace, b.Service.Name, b.Service.Port.Name, b.Service.Port.Number, svc)
	if err != nil {
		return Action{}, err
	}
	return Action{Forward: []Target{{Addr: addr, Weight: 1}}}, nil
}

// serviceAddr is a Service port's address by its cluster DNS name; a named
// port is resolved on the Service.
func serviceAddr(ns, name, portName string, port int32, svc Lookup) (string, error) {
	if portName != "" {
		s, ok := svc(ns, name)
		if !ok {
			return "", fmt.Errorf("service %s/%s not found", ns, name)
		}
		i := slices.IndexFunc(s.Spec.Ports, func(p corev1.ServicePort) bool { return p.Name == portName })
		if i < 0 {
			return "", fmt.Errorf("service %s/%s has no port %q", ns, name, portName)
		}
		port = s.Spec.Ports[i].Port
	}
	return net.JoinHostPort(name+"."+ns+".svc", strconv.Itoa(int(port))), nil
}

type redirectConfig struct {
	Protocol   string `json:"protocol"`
	Host       string `json:"host"`
	Port       string `json:"port"`
	Path       string `json:"path"`
	Query      string `json:"query"`
	StatusCode string `json:"statusCode"`
}

type fixedResponseConfig struct {
	ContentType string `json:"contentType"`
	StatusCode  string `json:"statusCode"`
	MessageBody string `json:"messageBody"`
}

type forwardConfig struct {
	TargetGroups []struct {
		Weight         *int            `json:"weight"`
		ServiceName    string          `json:"serviceName"`
		TargetGroupARN string          `json:"targetGroupARN"`
		ServicePort    json.RawMessage `json:"servicePort"`
	} `json:"targetGroups"`
}

// annotationAction reads an actions.<name> annotation.
func annotationAction(ns, raw string, svc Lookup) (Action, error) {
	var a struct {
		RedirectConfig      *redirectConfig      `json:"redirectConfig"`
		FixedResponseConfig *fixedResponseConfig `json:"fixedResponseConfig"`
		ForwardConfig       *forwardConfig       `json:"forwardConfig"`
		Type                string               `json:"type"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return Action{}, fmt.Errorf("action: %w", err)
	}
	switch {
	case a.Type == "redirect" && a.RedirectConfig != nil:
		rc := a.RedirectConfig
		code, err := statusCode(strings.TrimPrefix(rc.StatusCode, "HTTP_"))
		if err != nil {
			return Action{}, err
		}
		return Action{Redirect: &Redirect{
			Protocol: rc.Protocol, Host: rc.Host, Port: rc.Port, Path: rc.Path, Query: rc.Query, Status: code,
		}}, nil
	case a.Type == "fixed-response" && a.FixedResponseConfig != nil:
		fc := a.FixedResponseConfig
		code, err := statusCode(fc.StatusCode)
		if err != nil {
			return Action{}, err
		}
		return Action{Fixed: &Fixed{Status: code, ContentType: fc.ContentType, Body: fc.MessageBody}}, nil
	case a.Type == "forward" && a.ForwardConfig != nil:
		return forwardAction(ns, a.ForwardConfig, svc)
	}
	return Action{}, fmt.Errorf("action type %q is not supported", a.Type)
}

func forwardAction(ns string, fc *forwardConfig, svc Lookup) (Action, error) {
	var out Action
	for _, tg := range fc.TargetGroups {
		if tg.ServiceName == "" {
			return Action{}, fmt.Errorf("forward to a target group ARN is not supported, only to a Service")
		}
		num, name, err := servicePort(tg.ServicePort)
		if err != nil {
			return Action{}, err
		}
		addr, err := serviceAddr(ns, tg.ServiceName, name, num, svc)
		if err != nil {
			return Action{}, err
		}
		w := 1
		if tg.Weight != nil {
			w = *tg.Weight
		}
		out.Forward = append(out.Forward, Target{Addr: addr, Weight: w})
	}
	if len(out.Forward) == 0 {
		return Action{}, fmt.Errorf("forward has no target groups")
	}
	return out, nil
}

// servicePort reads a target group's servicePort: a number, a numeric
// string or a port name.
func servicePort(raw json.RawMessage) (int32, string, error) {
	var num int32
	if json.Unmarshal(raw, &num) == nil {
		return num, "", nil
	}
	var name string
	if err := json.Unmarshal(raw, &name); err != nil {
		return 0, "", fmt.Errorf("servicePort: %w", err)
	}
	if n, err := strconv.ParseInt(name, 10, 32); err == nil {
		return int32(n), "", nil
	}
	return 0, name, nil
}

func statusCode(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 100 || n > 599 {
		return 0, fmt.Errorf("status code %q", s)
	}
	return n, nil
}
