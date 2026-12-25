// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kindstack-io/kind-aws/addons/config"
)

func testCache() config.ElastiCache {
	return config.ElastiCache{
		PrimaryEndpoint:          "master.my-redis.abc123.use1.cache.amazonaws.com",
		ReaderEndpoint:           "replica.my-redis.abc123.use1.cache.amazonaws.com",
		Engine:                   "valkey",
		EngineVersion:            "8.0",
		Port:                     6380,
		NumCacheClusters:         3,
		TransitEncryptionEnabled: true,
		AuthToken:                "This-is-a-sample-token",
		Parameters:               map[string]string{"maxmemory-policy": "allkeys-lru"},
	}
}

type cacheObjs struct {
	svcs map[string]*corev1.Service
	deps map[string]*appsv1.Deployment
	cert *unstructured.Unstructured
}

func splitCacheObjects(t *testing.T, e config.ElastiCache) cacheObjs {
	t.Helper()
	o := cacheObjs{svcs: map[string]*corev1.Service{}, deps: map[string]*appsv1.Deployment{}}
	for _, obj := range elasticacheObjects(DefaultInstance(), e) {
		switch v := obj.(type) {
		case *corev1.Service:
			o.svcs[v.Name] = v
		case *appsv1.Deployment:
			o.deps[v.Name] = v
		case *unstructured.Unstructured:
			o.cert = v
		case *corev1.Secret:
		default:
			t.Fatalf("unexpected %T", obj)
		}
	}
	return o
}

// The reader Service reaches the replicas, which replicate from the
// primary's Service over TLS with the token; the primary serves TLS on the
// configured port, and the parameter group comes after ElastiCache's
// defaults so it wins.
func TestElastiCacheReplicasAndTLS(t *testing.T) {
	o := splitCacheObjects(t, testCache())
	if got := o.svcs["elasticache-my-redis-ro"].Spec.Selector[cacheRole]; got != "replica" {
		t.Errorf("reader selects %q, want the replicas", got)
	}
	if got := o.svcs["elasticache-my-redis"].Spec.Selector[cacheRole]; got != "primary" {
		t.Errorf("primary selects %q", got)
	}
	rep := o.deps["elasticache-my-redis-ro"]
	if rep == nil || *rep.Spec.Replicas != 2 {
		t.Fatalf("replicas: %+v", rep)
	}
	args := strings.Join(rep.Spec.Template.Spec.Containers[0].Args, " ")
	for _, want := range []string{
		"valkey-server ", "--port 0 --tls-port 6380", "--tls-replication yes", "--tls-auth-clients no",
		"--requirepass $(AUTH_TOKEN)", "--masterauth $(AUTH_TOKEN)",
		"--replicaof elasticache-my-redis.kind-aws.svc.cluster.local 6380",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("replica args %q lack %q", args, want)
		}
	}
	pargs := o.deps["elasticache-my-redis"].Spec.Template.Spec.Containers[0].Args
	if strings.Contains(strings.Join(pargs, " "), "replicaof") {
		t.Errorf("the primary replicates: %q", pargs)
	}
	if i, j := slices.Index(pargs, "volatile-lru"), slices.Index(pargs, "allkeys-lru"); i < 0 || j < i {
		t.Errorf("the parameter group does not follow the defaults: %q", pargs)
	}
	probe := rep.Spec.Template.Spec.Containers[0].ReadinessProbe.Exec.Command[2]
	if !strings.Contains(probe, "master_link_status:up") || !strings.Contains(probe, "--tls") {
		t.Errorf("replica probe %q", probe)
	}
	names, _, _ := unstructured.NestedStringSlice(o.cert.Object, "spec", "dnsNames")
	for _, want := range []string{
		testCache().PrimaryEndpoint, testCache().ReaderEndpoint,
		"elasticache-my-redis.kind-aws.svc.cluster.local",
	} {
		if !slices.Contains(names, want) {
			t.Errorf("certificate names %q lack %q", names, want)
		}
	}
	if issuer, _, _ := unstructured.NestedString(o.cert.Object, "spec", "issuerRef", "name"); issuer != CAIssuer {
		t.Errorf("issuer %q", issuer)
	}
}

// With no replicas the reader endpoint reaches the primary, as AWS's does;
// without transit encryption there is no TLS, token or Certificate.
func TestElastiCachePrimaryOnly(t *testing.T) {
	e := testCache()
	e.NumCacheClusters, e.TransitEncryptionEnabled, e.AuthToken = 1, false, ""
	e.Engine, e.EngineVersion = "redis", "4.0.10"
	o := splitCacheObjects(t, e)
	if got := o.svcs["elasticache-my-redis-ro"].Spec.Selector[cacheRole]; got != "primary" {
		t.Errorf("reader selects %q, want the primary", got)
	}
	if _, ok := o.deps["elasticache-my-redis-ro"]; ok || len(o.deps) != 1 {
		t.Errorf("deployments %v, want the primary alone", o.deps)
	}
	if o.cert != nil {
		t.Error("a Certificate without transit encryption")
	}
	c := o.deps["elasticache-my-redis"].Spec.Template.Spec.Containers[0]
	args := strings.Join(c.Args, " ")
	if !strings.HasPrefix(args, "redis-server ") || strings.Contains(args, "tls") ||
		strings.Contains(args, "requirepass") || !strings.Contains(args, "--port 6380") {
		t.Errorf("args %q", args)
	}
	if c.Image != "redis:4.0.14" || len(c.Env) != 0 {
		t.Errorf("image %s env %v", c.Image, c.Env)
	}
}

// Both endpoint names join RDS's in the one managed block.
func TestCorefileElastiCacheEndpoints(t *testing.T) {
	f := &config.File{
		RDS:         []config.RDS{{Endpoint: "app-db.abc123.us-east-1.rds.amazonaws.com"}},
		ElastiCache: []config.ElastiCache{testCache()},
	}
	got := strings.Join(rewriteBlock(DefaultInstance(), dataEndpoints(f)), "\n")
	for _, want := range []string{
		`name regex ^app-db\.abc123\.us-east-1\.rds\.amazonaws\.com\.$ rds-app-db.kind-aws.svc.cluster.local.`,
		`name regex ^master\.my-redis\.abc123\.use1\.cache\.amazonaws\.com\.$ elasticache-my-redis.kind-aws.svc.cluster.local.`,
		`name regex ^replica\.my-redis\.abc123\.use1\.cache\.amazonaws\.com\.$ elasticache-my-redis-ro.kind-aws.svc.cluster.local.`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("block lacks %s:\n%s", want, got)
		}
	}
}
