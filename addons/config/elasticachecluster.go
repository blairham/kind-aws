// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"strings"
)

// ClusterModeEnabled and ClusterModeDisabled are CreateReplicationGroup's
// ClusterMode values the stand-in takes. Compatible (a migration state on the
// way to enabled) is refused.
const (
	ClusterModeEnabled  = "enabled"
	ClusterModeDisabled = "disabled"
	clusterConfigLabel  = "clustercfg"
	engineRedis         = "redis"
	// CacheSlots are the hash slots a cluster spreads over its shards.
	CacheSlots = 16384
)

// ClusterModeEnabled reports whether the group is sharded.
func (e ElastiCache) ClusterModeEnabled() bool { return e.ClusterMode == ClusterModeEnabled }

// Nodes is the number of nodes of a group with cluster mode enabled: each
// shard's primary and replicas.
func (e ElastiCache) Nodes() int { return e.NumNodeGroups * (e.ReplicasPerNodeGroup + 1) }

// NodeDomain is the domain of a cluster's node endpoints: the configuration
// endpoint without clustercfg.
func (e ElastiCache) NodeDomain() string {
	return strings.TrimPrefix(e.ConfigurationEndpoint, clusterConfigLabel+".")
}

// NodeEndpoint is AWS's name for node (1-based) of shard (1-based):
// <group>-0001-001.<group>.<hash>.<region>.cache.amazonaws.com.
func (e ElastiCache) NodeEndpoint(shard, node int) string {
	return fmt.Sprintf("%s-%04d-%03d.%s", e.ReplicationGroupID(), shard, node, e.NodeDomain())
}

// NodeEndpoints are every node's endpoint, in the order of the stand-in's
// pods: each shard's nodes in turn.
func (e ElastiCache) NodeEndpoints() []string {
	out := make([]string, 0, e.Nodes())
	for s := 1; s <= e.NumNodeGroups; s++ {
		for n := 1; n <= e.ReplicasPerNodeGroup+1; n++ {
			out = append(out, e.NodeEndpoint(s, n))
		}
	}
	return out
}

// validateClusterModeDisabled refuses cluster mode's arguments, and a mode
// the stand-in does not run.
func (e ElastiCache) validateClusterModeDisabled(bad func(string, ...any)) {
	switch e.ClusterMode {
	case "", ClusterModeDisabled:
	case "compatible":
		bad("clusterMode compatible (the step before enabling it) is not stood in for: use enabled or disabled")
	default:
		bad("clusterMode %q must be enabled or disabled", e.ClusterMode)
	}
	if e.ConfigurationEndpoint != "" || e.NumNodeGroups != 0 || e.ReplicasPerNodeGroup != 0 {
		bad("configurationEndpoint, numNodeGroups and replicasPerNodeGroup need clusterMode: enabled")
	}
}

// validateClusterMode checks a group with cluster mode enabled, by
// CreateReplicationGroup's rules: 1 to 500 shards of a primary and 0 to 5
// replicas each.
func (e ElastiCache) validateClusterMode(bad func(string, ...any)) {
	labels := strings.Split(e.ConfigurationEndpoint, ".")
	switch {
	case !hostName.MatchString(e.ConfigurationEndpoint) || len(labels) < 3 || labels[0] != clusterConfigLabel:
		bad("configurationEndpoint must be a lowercase host name starting clustercfg.<replication group>.")
	case !replicationGroupID.MatchString(e.ReplicationGroupID()):
		bad("replication group %q (the configuration endpoint's second label) must be 1 to 40 letters, digits or "+
			"hyphens, start with a letter, and have no trailing or doubled hyphen", e.ReplicationGroupID())
	case e.ReplicationGroup != "" && e.ReplicationGroup != e.ReplicationGroupID():
		bad("replicationGroupId %q is not the replication group the endpoint names (%q)",
			e.ReplicationGroup, e.ReplicationGroupID())
	}
	if e.PrimaryEndpoint != "" || e.ReaderEndpoint != "" || e.NumCacheClusters != 0 {
		bad("primaryEndpoint, readerEndpoint and numCacheClusters are for cluster mode disabled; " +
			"a cluster is reached by its configurationEndpoint")
	}
	if e.NumNodeGroups < 1 || e.NumNodeGroups > 500 {
		bad("numNodeGroups %d must be 1 to 500", e.NumNodeGroups)
	}
	if e.ReplicasPerNodeGroup < 0 || e.ReplicasPerNodeGroup > 5 {
		bad("replicasPerNodeGroup %d must be 0 to 5", e.ReplicasPerNodeGroup)
	}
	e.validateClusterEngine(bad)
}

// validateClusterEngine refuses what the stand-in cannot run as a cluster.
func (e ElastiCache) validateClusterEngine(bad func(string, ...any)) {
	// Cluster replies name nodes by hostname only from Redis OSS 7.0.
	if e.redisBefore7() {
		bad("clusterMode enabled needs redis 7.0 or later (or valkey) here: the stand-in names its nodes by "+
			"their AWS endpoints, which %s %s cannot announce", e.Engine, e.EngineVersion)
	}
	if len(e.IAMUsers) > 0 {
		bad("iamUsers with clusterMode enabled is not stood in for yet")
	}
}

// redisBefore7 reports whether the engine is Redis OSS before 7.0.
func (e ElastiCache) redisBefore7() bool {
	major, _, _ := strings.Cut(e.EngineVersion, ".")
	return e.Engine == engineRedis && atoi(major) < 7
}
