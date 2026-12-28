// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

// DefaultCachePort is ElastiCache's default port for Valkey and Redis OSS.
const DefaultCachePort = 6379

// ElastiCache is one Valkey or Redis OSS replication group, with cluster
// mode disabled (a primary and replicas, primaryEndpoint) or enabled (shards,
// configurationEndpoint; elasticachecluster.go), reached by its real
// endpoint names. The fields are
// CreateReplicationGroup's, and Terraform's aws_elasticache_replication_group
// arguments in camelCase (docs/reference/elasticache.md maps each one), and so are the rules
// Validate enforces:
// https://docs.aws.amazon.com/AmazonElastiCache/latest/APIReference/API_CreateReplicationGroup.html
//
// IAM authentication is not here yet (#26): it belongs on an ElastiCache user
// with authenticationMode iam, as on aws_elasticache_user, not on the group.
type ElastiCache struct {
	Parameters               map[string]string `json:"parameters,omitempty"`
	ReplicationGroup         string            `json:"replicationGroupId,omitempty"`
	ConfigurationEndpoint    string            `json:"configurationEndpoint,omitempty"`
	ClusterMode              string            `json:"clusterMode,omitempty"`
	PrimaryEndpoint          string            `json:"primaryEndpoint"`
	ReaderEndpoint           string            `json:"readerEndpoint,omitempty"`
	Engine                   string            `json:"engine"`
	EngineVersion            string            `json:"engineVersion"`
	AuthToken                string            `json:"authToken,omitempty"`
	NumCacheClusters         int               `json:"numCacheClusters,omitempty"`
	NumNodeGroups            int               `json:"numNodeGroups,omitempty"`
	ReplicasPerNodeGroup     int               `json:"replicasPerNodeGroup,omitempty"`
	Port                     int32             `json:"port,omitempty"`
	TransitEncryptionEnabled bool              `json:"transitEncryptionEnabled,omitempty"`
	// IAMUsers are the users with IAM authentication in the group's user group
	// (elasticacheiam.go), beside the default user on the authToken.
	IAMUsers     []CacheUser `json:"iamUsers,omitempty"`
	authTokenSet bool
}

// cacheImage is the stand-in's image for an ElastiCache engine version.
type cacheImage struct {
	image string
	// tls is whether the image can serve TLS: Redis OSS built TLS in from
	// 6.0, where ElastiCache offers it from 4.0.10 with its own TLS layer.
	tls bool
}

// cacheVersions are the engine versions ElastiCache offers for new
// replication groups, each with the official image that stands in for it,
// pinned. Redis OSS 2.x and 3.x are past end of life, and 5.0.6 replaces
// 5.0.0 to 5.0.5:
// https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/supported-engine-versions.html
var cacheVersions = map[string]map[string]cacheImage{
	"valkey": {
		"7.2": {"valkey/valkey:7.2.17", true},
		"8.0": {"valkey/valkey:8.0.14", true},
		"8.1": {"valkey/valkey:8.1.13", true},
		// ElastiCache 8.2 is Valkey 8.1 with valkey-search, which the
		// stand-in does not carry (there is no Valkey 8.2).
		"8.2": {"valkey/valkey:8.1.13", true},
		"9.0": {"valkey/valkey:9.0.9", true},
		"9.1": {"valkey/valkey:9.1.5", true},
		"9.2": {"valkey/valkey:9.2.2", true},
	},
	engineRedis: {
		"4.0.10": {"redis:4.0.14", false},
		"5.0.6":  {"redis:5.0.14", false},
		"6.0":    {"redis:6.0.20", true},
		"6.2":    {"redis:6.2.24", true},
		// 6.x is AWS's "latest 6" (Terraform's engine_version allows it),
		// which is 6.2.
		"6.x": {"redis:6.2.24", true},
		"7.0": {"redis:7.0.15", true},
		// ElastiCache 7.1 is its own release on Redis OSS 7.0, with
		// performance work and no new commands.
		"7.1": {"redis:7.0.15", true},
	},
}

// Image is the stand-in's image; it assumes Validate passed.
func (e ElastiCache) Image() string { return cacheVersions[e.Engine][e.EngineVersion].image }

// Server is the server binary in Image.
func (e ElastiCache) Server() string { return e.Engine + "-server" }

// CLI is the command-line client in Image.
func (e ElastiCache) CLI() string { return e.Engine + "-cli" }

// ReplicationGroupID is the replication group's identifier: the endpoint's
// first label, or its second after master. or clustercfg. AWS builds the
// endpoint from it, so replicationGroupId, when given, must agree.
func (e ElastiCache) ReplicationGroupID() string {
	labels := strings.Split(e.Endpoint(), ".")
	if len(labels) > 1 && (labels[0] == "master" || labels[0] == clusterConfigLabel) {
		return labels[1]
	}
	return labels[0]
}

// Endpoint is the name clients are given: the configuration endpoint with
// cluster mode enabled, else the primary endpoint.
func (e ElastiCache) Endpoint() string {
	if e.ClusterModeEnabled() {
		return e.ConfigurationEndpoint
	}
	return e.PrimaryEndpoint
}

// ServiceName is the in-cluster Service the primary endpoint resolves to.
func (e ElastiCache) ServiceName() string { return "elasticache-" + e.ReplicationGroupID() }

// ReaderServiceName is the in-cluster Service the reader endpoint resolves to.
func (e ElastiCache) ReaderServiceName() string { return e.ServiceName() + "-ro" }

// Replicas is the number of read replicas.
func (e ElastiCache) Replicas() int { return e.NumCacheClusters - 1 }

func (e *ElastiCache) defaults(getenv func(string) string) {
	if e.Port == 0 {
		e.Port = DefaultCachePort
	}
	if e.ClusterModeEnabled() {
		if e.NumNodeGroups == 0 {
			e.NumNodeGroups = 1
		}
	} else if e.NumCacheClusters == 0 {
		e.NumCacheClusters = 1
	}
	e.authTokenSet = e.AuthToken != ""
	e.AuthToken = os.Expand(e.AuthToken, getenv)
}

var (
	// replicationGroupID is ReplicationGroupId's constraint: 1 to 40
	// letters, digits or hyphens, starting with a letter, with no trailing
	// or doubled hyphen (stored lowercase, so written lowercase here).
	replicationGroupID = regexp.MustCompile(`^[a-z]([a-z0-9]|-[a-z0-9]){0,39}$`)
	hostName           = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)+[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// authToken is AuthToken's constraint: 16 to 128 printable ASCII
	// characters, whose only non-alphanumerics are ! & # $ ^ < > -.
	authToken      = regexp.MustCompile(`^[A-Za-z0-9!&#$^<>-]{16,128}$`)
	cacheParameter = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// validateElastiCache reports every problem in the elasticache: section.
func (f *File) validateElastiCache() []error {
	var errs []error
	ids := map[string]bool{}
	for _, e := range f.ElastiCache {
		errs = append(errs, e.validate()...)
		if id := e.ReplicationGroupID(); ids[id] {
			errs = append(errs, fmt.Errorf("elasticache %s: replication group %q appears twice", e.Endpoint(), id))
		} else {
			ids[id] = true
		}
	}
	return errs
}

func (e ElastiCache) validate() []error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("elasticache %s: "+format, append([]any{e.Endpoint()}, a...)...))
	}
	if e.ClusterModeEnabled() {
		e.validateClusterMode(bad)
	} else {
		e.validateNames(bad)
		e.validateClusterModeDisabled(bad)
		if e.NumCacheClusters < 1 || e.NumCacheClusters > 6 {
			bad("numCacheClusters %d must be 1 to 6 (a primary and up to 5 replicas)", e.NumCacheClusters)
		}
	}
	e.validateEngine(bad)
	e.validateIAMUsers(bad)
	if e.Port < 1 || e.Port > 65535 {
		bad("port %d is out of range", e.Port)
	}
	if e.authTokenSet && !e.TransitEncryptionEnabled {
		bad("authToken can be specified only with transitEncryptionEnabled, as in AWS")
	}
	if e.AuthToken != "" && !authToken.MatchString(e.AuthToken) {
		bad("authToken must be 16 to 128 printable ASCII characters, and its only non-alphanumerics ! & # $ ^ < > -")
	}
	for k, v := range e.Parameters {
		if !cacheParameter.MatchString(k) || strings.ContainsAny(v, "\r\n") {
			bad("parameter %q: names are lowercase words joined by hyphens, values one line", k)
		}
		if k == "cluster-enabled" {
			// In AWS the parameter group's family picks it (.cluster.on).
			bad("parameter cluster-enabled follows clusterMode")
		}
	}
	return errs
}

func (e ElastiCache) validateNames(bad func(string, ...any)) {
	if !hostName.MatchString(e.PrimaryEndpoint) {
		bad("primaryEndpoint must be a lowercase host name")
	} else if id := e.ReplicationGroupID(); len(id) > 40 || !replicationGroupID.MatchString(id) {
		bad("replication group %q (the endpoint's first label, or its second after master.) must be 1 to 40 "+
			"letters, digits or hyphens, start with a letter, and have no trailing or doubled hyphen", id)
	} else if e.ReplicationGroup != "" && e.ReplicationGroup != id {
		bad("replicationGroupId %q is not the replication group the endpoint names (%q)", e.ReplicationGroup, id)
	}
	if e.ReaderEndpoint != "" && (!hostName.MatchString(e.ReaderEndpoint) || e.ReaderEndpoint == e.PrimaryEndpoint) {
		bad("readerEndpoint %q must be a lowercase host name other than the primary endpoint", e.ReaderEndpoint)
	}
}

func (e ElastiCache) validateEngine(bad func(string, ...any)) {
	versions, ok := cacheVersions[e.Engine]
	img, offered := versions[e.EngineVersion]
	switch {
	case !ok:
		bad("engine %q must be valkey or redis", e.Engine)
	case !offered:
		bad("ElastiCache does not offer %s %q (it offers %s)", e.Engine, e.EngineVersion, offeredVersions(e.Engine))
	case e.TransitEncryptionEnabled && !img.tls:
		bad("transitEncryptionEnabled needs redis 6.0 or later here: the stand-in for %s %s cannot serve TLS",
			e.Engine, e.EngineVersion)
	}
}

func offeredVersions(engine string) string {
	vs := make([]string, 0, len(cacheVersions[engine]))
	for v := range cacheVersions[engine] {
		vs = append(vs, v)
	}
	sort.Strings(vs)
	return strings.Join(vs, ", ")
}

// validateElastiCacheSecrets reports a token that came out empty.
func (f *File) validateElastiCacheSecrets() error {
	var errs []error
	for _, e := range f.ElastiCache {
		if e.authTokenSet && e.AuthToken == "" {
			errs = append(errs, fmt.Errorf("elasticache %s: authToken is empty (is its environment variable set?)",
				e.Endpoint()))
		}
	}
	return errors.Join(errs...)
}

// NeedsCA reports whether anything in f serves the kind-aws CA's
// certificates: the ALB stand-in's HTTPS listeners, or a data service that
// serves TLS (ServicesNeedCA).
func (f *File) NeedsCA() bool {
	return f.LoadBalancer.ALB != nil || f.ServicesNeedCA()
}

// ServicesNeedCA reports whether a data service serves TLS: an ElastiCache
// replication group with transit encryption, an MSK cluster with a TLS
// listener, an RDS instance with IAM database authentication, whose proxy
// takes tokens only over TLS, or any RDS for PostgreSQL, which serves TLS
// itself without one.
func (f *File) ServicesNeedCA() bool {
	if len(f.IAMInstances()) > 0 {
		return true
	}
	for _, r := range f.RDS {
		if r.Engine == EnginePostgres {
			return true
		}
	}
	for _, e := range f.ElastiCache {
		if e.TransitEncryptionEnabled {
			return true
		}
	}
	for _, m := range f.AllMSK() {
		if m.UsesTLS() {
			return true
		}
	}
	return false
}
