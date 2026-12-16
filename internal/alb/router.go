// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package alb

import (
	"crypto/tls"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
)

// Listener serves one port's rules: the first rule that matches decides, and
// a request no rule matches gets ALB's default 404.
type Listener struct {
	Log   *log.Logger
	Rules []Rule
	// Certs are an HTTPS listener's certificates, chosen by SNI.
	Certs []*tls.Certificate
	Port  int32
}

// ServeHTTP implements http.Handler.
func (l *Listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	for i := range l.Rules {
		if l.Rules[i].Matches(r) {
			l.do(w, r, &l.Rules[i])
			return
		}
	}
	http.Error(w, "Not Found", http.StatusNotFound)
}

// Matches reports whether the request meets the rule's host and path
// conditions. Patterns are ALB's: * is any run of characters, ? one, and the
// host is compared without case.
func (r *Rule) Matches(req *http.Request) bool {
	if r.Host != "" {
		host := req.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !glob(strings.ToLower(r.Host), strings.ToLower(host)) {
			return false
		}
	}
	switch {
	case r.Path == "":
		return true
	case r.Exact:
		return req.URL.Path == r.Path
	}
	return glob(r.Path, req.URL.Path)
}

// glob matches s against an ALB pattern.
func glob(pattern, s string) bool {
	// Iterative wildcard matching with backtracking to the last *.
	p, i, star, mark := 0, 0, -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == s[i]):
			p++
			i++
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case star >= 0:
			p, mark = star+1, mark+1
			i = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

func (l *Listener) do(w http.ResponseWriter, r *http.Request, rule *Rule) {
	a := rule.Action
	switch {
	case a.Fixed != nil:
		if a.Fixed.ContentType != "" {
			w.Header().Set("Content-Type", a.Fixed.ContentType)
		}
		w.WriteHeader(a.Fixed.Status)
		if _, err := w.Write([]byte(a.Fixed.Body)); err != nil {
			l.Log.Printf("%s: writing a fixed response: %v", rule.Source, err)
		}
	case a.Redirect != nil:
		// The redirect is the Ingress author's, as on an ALB: placeholders keep
		// the request's own host and path, by design.
		http.Redirect(w, r, a.Redirect.location(r, l.Port), a.Redirect.Status) //nolint:gosec // ALB redirect semantics
	default:
		target := pick(a.Forward)
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host = "http", target
				pr.SetXForwarded()
				pr.Out.Host = pr.In.Host // ALB keeps the client's Host
				pr.Out.Header.Set("X-Forwarded-Port", itoa(l.Port))
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				l.Log.Printf("%s: %s: %v", rule.Source, target, err)
				http.Error(w, "Bad Gateway", http.StatusBadGateway) // ALB's 502 for a target it cannot reach
			},
		}
		proxy.ServeHTTP(w, r)
	}
}

// pick chooses a target by weight; a zero weight is never picked unless all
// are zero.
func pick(ts []Target) string {
	total := 0
	for _, t := range ts {
		total += max(t.Weight, 0)
	}
	if total == 0 {
		return ts[0].Addr
	}
	n := rand.IntN(total) //nolint:gosec // load spreading, not security
	for _, t := range ts {
		if n < max(t.Weight, 0) {
			return t.Addr
		}
		n -= max(t.Weight, 0)
	}
	return ts[len(ts)-1].Addr
}

// location is the redirect's target: every empty field and every #{...}
// keeps the request's own value, as ALB does.
func (rd *Redirect) location(r *http.Request, port int32) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	reqProto := "http"
	if r.TLS != nil {
		reqProto = "https"
	}
	vars := strings.NewReplacer(
		"#{protocol}", reqProto, "#{host}", host, "#{port}", itoa(port),
		"#{path}", strings.TrimPrefix(r.URL.Path, "/"), "#{query}", r.URL.RawQuery,
	)
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return vars.Replace(v)
	}
	proto := strings.ToLower(or(rd.Protocol, reqProto))
	p := or(rd.Port, itoa(port))
	hostport := or(rd.Host, host)
	if (proto != "http" || p != "80") && (proto != "https" || p != "443") {
		hostport = net.JoinHostPort(hostport, p)
	}
	path := or(rd.Path, r.URL.Path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := proto + "://" + hostport + path
	if q := or(rd.Query, r.URL.RawQuery); q != "" {
		u += "?" + q
	}
	return u
}

func itoa(n int32) string { return strconv.Itoa(int(n)) }
