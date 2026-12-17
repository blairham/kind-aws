// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

const cachePrimary = "master.my-redis.abc123.use1.cache.amazonaws.com"

func cacheFile(fields string) string {
	return "name: t\nelasticache:\n  - primaryEndpoint: " + cachePrimary + "\n" + fields
}

func TestElastiCacheDefaultsAndNames(t *testing.T) {
	t.Setenv("CACHE_TOKEN", "This-is-a-sample-token")
	f, err := load(t, cacheFile(`    readerEndpoint: replica.my-redis.abc123.use1.cache.amazonaws.com
    engine: valkey
    engineVersion: "8.0"
    transitEncryptionEnabled: true
    authToken: ${CACHE_TOKEN}
`))
	if err != nil {
		t.Fatal(err)
	}
	e := f.ElastiCache[0]
	if e.Port != 6379 || e.NumCacheClusters != 1 || e.Replicas() != 0 {
		t.Errorf("defaults: port %d numCacheClusters %d", e.Port, e.NumCacheClusters)
	}
	if e.AuthToken != "This-is-a-sample-token" {
		t.Errorf("authToken %q was not expanded", e.AuthToken)
	}
	if e.ReplicationGroupID() != "my-redis" || e.ServiceName() != "elasticache-my-redis" ||
		e.ReaderServiceName() != "elasticache-my-redis-ro" {
		t.Errorf("names: %s %s %s", e.ReplicationGroupID(), e.ServiceName(), e.ReaderServiceName())
	}
	if e.Image() != "valkey/valkey:8.0.14" || e.Server() != "valkey-server" || e.CLI() != "valkey-cli" {
		t.Errorf("image %s server %s cli %s", e.Image(), e.Server(), e.CLI())
	}
	if !f.NeedsCA() {
		t.Error("transit encryption needs the kind-aws CA")
	}
	if err := f.ValidateSecrets(); err != nil {
		t.Error(err)
	}
	// Without transit encryption the endpoint has no master. label.
	g := ElastiCache{PrimaryEndpoint: "my-redis.abc123.ng.0001.use1.cache.amazonaws.com"}
	if g.ReplicationGroupID() != "my-redis" {
		t.Errorf("ReplicationGroupID() = %q", g.ReplicationGroupID())
	}
}

// AWS's CreateReplicationGroup rules are kind-aws's.
func TestElastiCacheValidation(t *testing.T) {
	const ok = "    engine: redis\n    engineVersion: \"7.1\"\n"
	const tls = ok + "    transitEncryptionEnabled: true\n"
	for fields, want := range map[string]string{
		"    engine: memcached\n    engineVersion: \"1.6.22\"\n":                                `engine "memcached" must be valkey or redis`,
		"    engine: redis\n    engineVersion: \"7.2\"\n":                                       `does not offer redis "7.2"`,
		"    engine: valkey\n    engineVersion: \"7.1\"\n":                                      `does not offer valkey "7.1"`,
		"    engine: redis\n    engineVersion: \"5.0.5\"\n":                                     `does not offer redis "5.0.5"`,
		"    engine: redis\n    engineVersion: \"3.2.10\"\n":                                    `does not offer redis "3.2.10"`,
		ok + "    authToken: This-is-a-sample-token\n":                                          "only with transitEncryptionEnabled",
		tls + "    authToken: too-short\n":                                                      "16 to 128 printable",
		tls + "    authToken: This-is-a-sample-token@\n":                                        "16 to 128 printable",
		tls + "    authToken: \"This-is-a-sample/token\"\n":                                     "16 to 128 printable",
		tls + "    authToken: '\"This-is-a-sample-token'\n":                                     "16 to 128 printable",
		tls + "    authToken: \"" + strings.Repeat("a", 129) + "\"\n":                           "16 to 128 printable",
		"    engine: redis\n    engineVersion: \"5.0.6\"\n    transitEncryptionEnabled: true\n": "cannot serve TLS",
		ok + "    numCacheClusters: 7\n":                                                        "numCacheClusters 7 must be 1 to 6",
		ok + "    port: 70000\n":                                                                "port 70000 is out of range",
		ok + "    readerEndpoint: " + cachePrimary + "\n":                                       "other than the primary endpoint",
		ok + "    parameters: {MaxMemory: 1}\n":                                                 `parameter "MaxMemory"`,
		ok + "    replicationGroupId: other-redis\n":                                            `replicationGroupId "other-redis" is not`,
	} {
		_, err := load(t, cacheFile(fields))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", fields, err, want)
		}
	}
	for endpoint, want := range map[string]string{
		"master.1redis.abc.use1.cache.amazonaws.com":                          `replication group "1redis"`,
		"master.my--redis.abc.use1.cache.amazonaws.com":                       `replication group "my--redis"`,
		"master." + strings.Repeat("a", 41) + ".abc.use1.cache.amazonaws.com": "1 to 40",
		"Master.My-Redis.abc.use1.cache.amazonaws.com":                        "lowercase host name",
	} {
		_, err := load(t, "name: t\nelasticache:\n  - primaryEndpoint: "+endpoint+"\n"+ok)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", endpoint, err, want)
		}
	}
	twice := "name: t\nelasticache:\n  - {primaryEndpoint: " + cachePrimary + ", engine: redis, engineVersion: \"7.1\"}\n" +
		"  - {primaryEndpoint: my-redis.abc123.ng.0001.use1.cache.amazonaws.com, engine: redis, engineVersion: \"7.1\"}\n"
	if _, err := load(t, twice); err == nil || !strings.Contains(err.Error(), "appears twice") {
		t.Errorf("a replication group twice: %v", err)
	}
	for _, good := range []string{
		tls + "    authToken: \"!&#^<>-aZ09aZ09aZ09\"\n",
		tls + "    authToken: \"" + strings.Repeat("a", 128) + "\"\n",
		"    engine: valkey\n    engineVersion: \"9.2\"\n    numCacheClusters: 6\n",
		"    engine: redis\n    engineVersion: \"4.0.10\"\n",
		"    engine: redis\n    engineVersion: \"6.x\"\n    transitEncryptionEnabled: true\n",
		ok + "    replicationGroupId: my-redis\n",
	} {
		if _, err := load(t, cacheFile(good)); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
}

// A token named through an unset environment variable still needs
// transit encryption, and install refuses it empty.
func TestElastiCacheUnsetToken(t *testing.T) {
	t.Setenv("UNSET_CACHE_TOKEN", "")
	if _, err := load(
		t,
		cacheFile("    engine: redis\n    engineVersion: \"7.1\"\n    authToken: ${UNSET_CACHE_TOKEN}\n"),
	); err == nil ||
		!strings.Contains(err.Error(), "only with transitEncryptionEnabled") {
		t.Errorf("unset token without TLS: %v", err)
	}
	f, err := load(t, cacheFile("    engine: redis\n    engineVersion: \"7.1\"\n    transitEncryptionEnabled: true\n"+
		"    authToken: ${UNSET_CACHE_TOKEN}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ValidateSecrets(); err == nil || !strings.Contains(err.Error(), "authToken is empty") {
		t.Errorf("ValidateSecrets() = %v", err)
	}
}
