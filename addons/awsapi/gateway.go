// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package awsapi is the AWS API gateway: one endpoint that answers the AWS
// APIs of kind-aws's stand-ins, as LocalStack's edge port does, so the AWS
// CLI and SDKs pointed at it (--endpoint-url, AWS_ENDPOINT_URL) work
// unchanged.
//
// A request is routed by the service its signature names (SigV4's credential
// scope), as AWS routes it by host name. Services with a server of their own
// are relayed to it with the request unchanged, so that server verifies the
// signature as AWS would: S3 to SeaweedFS, STS to localiam. The control plane
// of the data services (RDS, ElastiCache, MSK) is answered here, from the
// config the cluster's last install applied.
//
// It depends on neither the AWS SDK nor kind: the protocols (query, JSON,
// REST-JSON) are written out here, and the SDKs' own clients test them.
package awsapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/blairham/kind-aws/addons/config"
)

// HealthPath is the gateway's own status, beside the AWS APIs: an S3 bucket
// name cannot start with an underscore, so it shadows none.
const HealthPath = "/_kind-aws/health"

// maxFormBody is the most of a request body read to route it: a query
// protocol request is a small form.
const maxFormBody = 1 << 20

// Gateway is the AWS API gateway's handler.
type Gateway struct {
	// State is the config the stand-ins were installed from, read per
	// request, so an install is answered without restarting the gateway.
	State func(ctx context.Context) (*config.File, error)
	// Relays are the services answered by a server of their own (s3, sts),
	// by signing name.
	Relays map[string]http.Handler
	// Log, when set, logs each request's service and action.
	Log *log.Logger
	// Version is reported by the health endpoint.
	Version string
}

// service answers one AWS service's API.
type service interface {
	serve(w http.ResponseWriter, r *http.Request, f *config.File, region string)
}

// native are the services the gateway answers itself, by signing name.
var native = map[string]service{
	"rds":         rdsService{},
	"elasticache": elastiCacheService{},
	"kafka":       kafkaService{},
}

// ServeHTTP implements http.Handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == HealthPath && r.Header.Get("Authorization") == "" {
		g.health(w, r)
		return
	}
	name, region, err := identify(r)
	if err != nil {
		writeQueryError(w, "", http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	if region == "" {
		region = config.DefaultRegion
	}
	if g.Log != nil {
		g.Log.Printf("%s %s %s %s", name, region, r.Method, r.URL.Path)
	}
	if h, ok := g.Relays[name]; ok {
		h.ServeHTTP(w, r)
		return
	}
	s, ok := native[name]
	if !ok {
		notImplemented(w, r, name)
		return
	}
	f, err := g.State(r.Context())
	if err != nil {
		writeQueryError(w, "", http.StatusServiceUnavailable, "ServiceUnavailable",
			"kind-aws: the cluster's installed config is unreadable: "+err.Error())
		return
	}
	s.serve(w, r, f, region)
}

// identify is the service and region a request is for. A signed request
// names both in its credential scope (the Authorization header, or a
// presigned URL's X-Amz-Credential); SigV2's "AWS key:signature" is only
// ever S3's. An unsigned request is S3's (an anonymous GET of a public
// object), except STS's two calls that take no signature, which name their
// action in the form.
func identify(r *http.Request) (name, region string, err error) {
	auth := r.Header.Get("Authorization")
	if scope, ok := credentialScope(auth); ok {
		return scope[3], scope[2], nil
	}
	if strings.HasPrefix(auth, "AWS ") {
		return "s3", "", nil
	}
	if scope := strings.Split(r.URL.Query().Get("X-Amz-Credential"), "/"); len(scope) == 5 {
		return scope[3], scope[2], nil
	}
	if r.URL.Query().Get("AWSAccessKeyId") != "" {
		return "s3", "", nil // a SigV2 presigned URL
	}
	if r.Method == http.MethodPost && isForm(r) {
		action, err := formAction(r)
		if err != nil {
			return "", "", err
		}
		switch action {
		case "AssumeRoleWithWebIdentity", "AssumeRoleWithSAML":
			return "sts", "", nil
		}
	}
	return "s3", "", nil
}

// credentialScope splits a SigV4 Authorization header's Credential:
// key, date, region, service, aws4_request.
func credentialScope(auth string) ([]string, bool) {
	if !strings.HasPrefix(auth, "AWS4-") {
		return nil, false
	}
	_, rest, ok := strings.Cut(auth, "Credential=")
	if !ok {
		return nil, false
	}
	cred, _, _ := strings.Cut(rest, ",")
	scope := strings.Split(strings.TrimSpace(cred), "/")
	if len(scope) != 5 {
		return nil, false
	}
	return scope, true
}

func isForm(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded")
}

// formAction reads a query protocol request's Action, from the form body
// (which it puts back, for a relay to send on unchanged) or the URL.
func formAction(r *http.Request) (string, error) {
	v, err := queryParams(r)
	if err != nil {
		return "", err
	}
	return v.Get("Action"), nil
}

// queryParams are a query protocol request's parameters: the URL's, and
// the form body's. The body is put back for whoever reads it next.
func queryParams(r *http.Request) (url.Values, error) {
	v := r.URL.Query()
	if r.Body == nil || !isForm(r) {
		return v, nil
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, maxFormBody))
	if err != nil {
		return nil, err
	}
	if cerr := r.Body.Close(); cerr != nil {
		return nil, cerr
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	form, err := url.ParseQuery(string(b))
	if err != nil {
		return nil, err
	}
	for k, vs := range form {
		v[k] = append(v[k], vs...)
	}
	return v, nil
}

// notImplemented answers a service kind-aws has no stand-in for with an
// HTTP 501 in the request's protocol: the query protocol's XML for a form
// with an Action, else JSON, which the JSON and REST-JSON SDKs read.
func notImplemented(w http.ResponseWriter, r *http.Request, name string) {
	const code = "NotImplemented"
	msg := "kind-aws has no stand-in for the " + name + " API"
	if p, err := queryParams(r); err == nil && p.Get("Action") != "" {
		writeQueryError(w, "", http.StatusNotImplemented, code, msg)
		return
	}
	writeJSONError(w, http.StatusNotImplemented, code, msg)
}

// health reports which services the gateway answers, and how.
func (g *Gateway) health(w http.ResponseWriter, r *http.Request) {
	services := map[string]string{}
	for name := range g.Relays {
		services[name] = "running"
	}
	if f, err := g.State(r.Context()); err == nil {
		services["rds"] = availability(len(f.RDS))
		services["elasticache"] = availability(len(f.ElastiCache))
		services["kafka"] = availability(len(f.AllMSK()))
	} else {
		for name := range native {
			services[name] = "error"
		}
	}
	names := make([]string, 0, len(services))
	for n := range services {
		names = append(names, n)
	}
	sort.Strings(names)
	writeJSON(w, http.StatusOK, struct {
		Services map[string]string `json:"services"`
		Version  string            `json:"version,omitempty"`
	}{services, g.Version})
}

// statusAvailable is the status AWS reports for a resource ready for use,
// which every stand-in the cluster's install made is.
const statusAvailable = "available"

// availability is a native service's health: running with resources,
// available (answering, with none) without.
func availability(n int) string {
	if n > 0 {
		return "running"
	}
	return statusAvailable
}

// requestID is a fresh AWS request id.
func requestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
