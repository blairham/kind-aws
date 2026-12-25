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

func testCacheCluster() config.ElastiCache {
	return config.ElastiCache{
		ConfigurationEndpoint:    "clustercfg.sessions.abc123.use1.cache.amazonaws.com",
		ClusterMode:              config.ClusterModeEnabled,
		NumNodeGroups:            3,
		ReplicasPerNodeGroup:     1,
		Engine:                   "valkey",
		EngineVersion:            "8.0",
		Port:                     6379,
		TransitEncryptionEnabled: true,
		AuthToken:                "This-is-a-sample-token",
		Parameters:               map[string]string{"maxmemory-policy": "allkeys-lru"},
	}
}

type cacheClusterObjs struct {
	svcs map[string]*corev1.Service
	sts  *appsv1.StatefulSet
	cert *unstructured.Unstructured
	cm   *corev1.ConfigMap
}

func splitCacheClusterObjects(t *testing.T, e config.ElastiCache) cacheClusterObjs {
	t.Helper()
	o := cacheClusterObjs{svcs: map[string]*corev1.Service{}}
	for _, obj := range cacheClusterObjects(DefaultInstance(), e) {
		switch v := obj.(type) {
		case *corev1.Service:
			o.svcs[v.Name] = v
		case *appsv1.StatefulSet:
			o.sts = v
		case *unstructured.Unstructured:
			o.cert = v
		case *corev1.ConfigMap:
			o.cm = v
		case *corev1.Secret:
		default:
			t.Fatalf("unexpected %T", obj)
		}
	}
	return o
}

// A pod per node, all started at once, each told its shard layout; with
// transit encryption the cluster bus and replication are TLS and nodes are
// named to clients by their AWS names, as AWS names them.
func TestACacheClusterIsAStatefulSetOfItsNodes(t *testing.T) {
	t.Parallel()
	e := testCacheCluster()
	o := splitCacheClusterObjects(t, e)
	if o.sts == nil || *o.sts.Spec.Replicas != 6 || o.sts.Spec.PodManagementPolicy != appsv1.ParallelPodManagement ||
		o.sts.Spec.ServiceName != "elasticache-sessions-nodes" || o.sts.Annotations[cacheClusterShape] != "3x1" {
		t.Fatalf("StatefulSet: %+v", o.sts)
	}
	c := o.sts.Spec.Template.Spec.Containers[0]
	for k, want := range map[string]string{
		"GROUP": "sessions", "NODE_DOMAIN": "sessions.abc123.use1.cache.amazonaws.com", "SHARDS": "3",
		"REPLICAS": "1", "PORT": "6379", "TLS": "yes", "CLI": "valkey-cli", "SERVER": "valkey-server",
	} {
		if got := envOf(c, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	args := strings.Join(c.Command, " ")
	for _, want := range []string{
		"sh /conf/cluster.sh start", "--cluster-enabled yes", "--tls-port 6379", "--tls-cluster yes",
		"--tls-replication yes", "--cluster-preferred-endpoint-type hostname", "--masterauth $(AUTH_TOKEN)",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("command lacks %q: %s", want, args)
		}
	}
	// The parameter group wins over ElastiCache's default.
	if strings.LastIndex(args, "allkeys-lru") < strings.LastIndex(args, "volatile-lru") {
		t.Errorf("parameters come before the defaults: %s", args)
	}
	if o.cm == nil || o.cm.Data["cluster.sh"] != cacheClusterScript {
		t.Error("the entrypoint is not in the ConfigMap")
	}
	nodes := o.svcs["elasticache-sessions-nodes"]
	if nodes == nil || nodes.Spec.ClusterIP != corev1.ClusterIPNone || !nodes.Spec.PublishNotReadyAddresses {
		t.Errorf("nodes Service: %+v", nodes)
	}
	if cfg := o.svcs["elasticache-sessions"]; cfg == nil || cfg.Spec.ClusterIP == corev1.ClusterIPNone {
		t.Errorf("configuration endpoint Service: %+v", cfg)
	}
	names, _, _ := unstructured.NestedStringSlice(o.cert.Object, "spec", "dnsNames")
	if !slices.Equal(names, []string{e.ConfigurationEndpoint, "*.sessions.abc123.use1.cache.amazonaws.com"}) {
		t.Errorf("certificate names %v", names)
	}
}

// Without transit encryption AWS names nodes by address.
func TestAPlaintextCacheClusterNamesNodesByAddress(t *testing.T) {
	t.Parallel()
	e := testCacheCluster()
	e.TransitEncryptionEnabled, e.AuthToken = false, ""
	o := splitCacheClusterObjects(t, e)
	args := strings.Join(o.sts.Spec.Template.Spec.Containers[0].Command, " ")
	if !strings.Contains(args, "--port 6379 --cluster-preferred-endpoint-type ip") || strings.Contains(args, "tls") ||
		strings.Contains(args, "requirepass") || o.cert != nil {
		t.Errorf("plaintext command: %s", args)
	}
}

// The configuration endpoint reaches any node; each node's AWS name, its
// own pod.
func TestCorefileCacheClusterEndpoints(t *testing.T) {
	t.Parallel()
	f := &config.File{ElastiCache: []config.ElastiCache{testCacheCluster()}}
	got := strings.Join(rewriteBlock(DefaultInstance(), dataEndpoints(f)), "\n")
	for _, want := range []string{
		`name regex ^clustercfg\.sessions\.abc123\.use1\.cache\.amazonaws\.com\.$ elasticache-sessions.kind-aws.svc.cluster.local.`,
		`name regex ^sessions-0001-001\.sessions\.abc123\.use1\.cache\.amazonaws\.com\.$ ` +
			`elasticache-sessions-0.elasticache-sessions-nodes.kind-aws.svc.cluster.local.`,
		`name regex ^sessions-0003-002\.sessions\.abc123\.use1\.cache\.amazonaws\.com\.$ ` +
			`elasticache-sessions-5.elasticache-sessions-nodes.kind-aws.svc.cluster.local.`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("block lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "-ro.") {
		t.Errorf("a cluster has no reader endpoint:\n%s", got)
	}
}
