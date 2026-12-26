// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"strconv"
	"strings"

	"github.com/blairham/cluster-providers/addon"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/stack"
)

// OutputPrefix starts every output's name.
const OutputPrefix = "KIND_AWS_"

var _ addon.Outputter = (*services)(nil)

// Outputs implements addon.Outputter: the stand-ins' AWS names, for a
// workload's configuration (KIND_AWS_RDS_<id>_ENDPOINT and the like), and
// the services they stand in for, each RDS instance with its master
// password as a reference to the Secret Install makes. They are what
// kind-aws's target provider for kind-compose offered, unchanged.
func (a *services) Outputs(context.Context) (*addon.Outputs, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	return &addon.Outputs{
		Prefix:   OutputPrefix,
		Values:   values(a.opts.File, a.opts.Namespace),
		Services: provided(a.opts.File, a.opts.Namespace),
	}, nil
}

func values(f *config.File, ns string) map[string]string {
	out := map[string]string{}
	set := func(v string, name ...string) {
		out[OutputPrefix+envName(strings.Join(name, "_"))] = v
	}
	for _, d := range f.RDS {
		set(d.Endpoint, "RDS", d.Identifier(), "ENDPOINT")
		set(strconv.Itoa(int(d.Port)), "RDS", d.Identifier(), "PORT")
	}
	for _, e := range f.ElastiCache {
		if e.ClusterModeEnabled() {
			set(e.ConfigurationEndpoint, "ELASTICACHE", e.ReplicationGroupID(), "CONFIGURATION_ENDPOINT")
			continue
		}
		set(e.PrimaryEndpoint, "ELASTICACHE", e.ReplicationGroupID(), "PRIMARY_ENDPOINT")
		if e.ReaderEndpoint != "" {
			set(e.ReaderEndpoint, "ELASTICACHE", e.ReplicationGroupID(), "READER_ENDPOINT")
		}
	}
	for _, m := range f.AllMSK() {
		set(m.Bootstrap(), "MSK", m.ClusterName, "BOOTSTRAP")
	}
	if f.S3 != nil {
		for _, b := range f.S3.Buckets {
			set(b, "S3", b, "NAME")
		}
		set(stack.InstanceS3Endpoint(f, ns), "S3", "ENDPOINT")
	}
	return out
}

func envName(s string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(s))
}

// provided are the services named <kind>/<name>: each MSK cluster
// (Serverless ones too, with their bootstrap name) as kafka, and each RDS
// instance as its engine, postgres or mysql.
func provided(f *config.File, ns string) map[string]addon.Service {
	out := map[string]addon.Service{}
	for _, m := range f.AllMSK() {
		out["msk/"+m.ClusterName] = addon.Service{
			Capabilities: map[string]addon.Capability{"kafka": {Outputs: []string{"bootstrap"}}},
			Outputs:      map[string]string{"bootstrap": m.Bootstrap()},
		}
	}
	for _, d := range f.RDS {
		engine := d.Engine
		if engine == "" {
			engine = config.EngineMySQL
		}
		outputs := map[string]string{"host": d.Endpoint, "port": strconv.Itoa(int(d.Port)), "user": d.MasterUsername}
		if d.DBName != "" {
			outputs["database"] = d.DBName
		}
		cred := stack.RDSCredentials(d)
		out["rds/"+d.Identifier()] = addon.Service{
			Capabilities: map[string]addon.Capability{engine: {
				Outputs: []string{"host", "port", "user"}, Secrets: []string{"password"},
			}},
			Outputs: outputs,
			Secrets: map[string]addon.SecretRef{"password": {Namespace: ns, Name: cred.Name, Keys: cred.Keys}},
		}
	}
	return out
}
