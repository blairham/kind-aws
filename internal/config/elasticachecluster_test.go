// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"strings"
	"testing"
)

const cacheConfig = "clustercfg.sessions.abc123.use1.cache.amazonaws.com"

func clusterFile(fields string) string {
	return "name: t\nelasticache:\n  - configurationEndpoint: " + cacheConfig + "\n    clusterMode: enabled\n" + fields
}

// A cluster is named as AWS names it: the group from the configuration
// endpoint, each node <group>-<shard>-<node> under the same domain.
func TestElastiCacheClusterNames(t *testing.T) {
	t.Parallel()
	f, err := load(t, clusterFile("    numNodeGroups: 2\n    replicasPerNodeGroup: 1\n"+
		"    engine: valkey\n    engineVersion: \"8.0\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	e := f.ElastiCache[0]
	if e.ReplicationGroupID() != "sessions" || e.Endpoint() != cacheConfig || e.Nodes() != 4 ||
		e.NodeDomain() != "sessions.abc123.use1.cache.amazonaws.com" {
		t.Errorf("names: %s %s %d %s", e.ReplicationGroupID(), e.Endpoint(), e.Nodes(), e.NodeDomain())
	}
	want := []string{
		"sessions-0001-001.sessions.abc123.use1.cache.amazonaws.com",
		"sessions-0001-002.sessions.abc123.use1.cache.amazonaws.com",
		"sessions-0002-001.sessions.abc123.use1.cache.amazonaws.com",
		"sessions-0002-002.sessions.abc123.use1.cache.amazonaws.com",
	}
	if got := e.NodeEndpoints(); !slices.Equal(got, want) {
		t.Errorf("NodeEndpoints() = %v", got)
	}
	if e.NumCacheClusters != 0 {
		t.Errorf("numCacheClusters defaulted to %d in a cluster", e.NumCacheClusters)
	}
	g, err := load(t, clusterFile("    engine: valkey\n    engineVersion: \"8.0\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if g.ElastiCache[0].NumNodeGroups != 1 || g.ElastiCache[0].Nodes() != 1 {
		t.Errorf("default shape: %d shards, %d nodes", g.ElastiCache[0].NumNodeGroups, g.ElastiCache[0].Nodes())
	}
}

func TestElastiCacheClusterValidation(t *testing.T) {
	t.Parallel()
	const ok = "    engine: valkey\n    engineVersion: \"8.0\"\n"
	for fields, want := range map[string]string{
		ok + "    numNodeGroups: 501\n":                                               "numNodeGroups 501 must be 1 to 500",
		ok + "    replicasPerNodeGroup: 6\n":                                          "replicasPerNodeGroup 6 must be 0 to 5",
		ok + "    numCacheClusters: 2\n":                                              "are for cluster mode disabled",
		ok + "    primaryEndpoint: master.sessions.abc123.use1.cache.amazonaws.com\n": "are for cluster mode disabled",
		ok + "    replicationGroupId: other\n":                                        `replicationGroupId "other" is not`,
		"    engine: redis\n    engineVersion: \"6.2\"\n":                             "needs redis 7.0 or later",
		ok + "    parameters: {cluster-enabled: \"no\"}\n":                            "cluster-enabled follows clusterMode",
		ok + "    transitEncryptionEnabled: true\n    authToken: This-is-a-sample-token\n" +
			"    iamUsers: [{userId: app, accessString: \"on ~* +@all\"}]\n": "iamUsers with clusterMode enabled",
	} {
		_, err := load(t, clusterFile(fields))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", fields, err, want)
		}
	}
	for endpoint, want := range map[string]string{
		"master.sessions.abc123.use1.cache.amazonaws.com":      "starting clustercfg.",
		"clustercfg.1sessions.abc123.use1.cache.amazonaws.com": `replication group "1sessions"`,
	} {
		_, err := load(t, "name: t\nelasticache:\n  - configurationEndpoint: "+endpoint+"\n    clusterMode: enabled\n"+ok)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", endpoint, err, want)
		}
	}
	for _, fields := range []string{
		"    clusterMode: compatible\n" + ok,
		"    clusterMode: sharded\n" + ok,
		"    numNodeGroups: 2\n" + ok,
		"    configurationEndpoint: " + cacheConfig + "\n" + ok,
	} {
		_, err := load(t, cacheFile(fields))
		if err == nil || !strings.Contains(err.Error(), "clusterMode") {
			t.Errorf("cluster mode disabled with %s: %v", fields, err)
		}
	}
	for _, good := range []string{
		"    engine: redis\n    engineVersion: \"7.1\"\n    numNodeGroups: 500\n    replicasPerNodeGroup: 5\n",
		ok + "    replicationGroupId: sessions\n    transitEncryptionEnabled: true\n",
	} {
		if _, err := load(t, clusterFile(good)); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	if _, err := load(t, cacheFile("    clusterMode: disabled\n"+ok)); err != nil {
		t.Errorf("clusterMode disabled: %v", err)
	}
}
