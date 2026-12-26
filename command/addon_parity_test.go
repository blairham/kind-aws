// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"maps"
	"slices"
	"testing"

	"github.com/blairham/cluster-providers/addon"

	"github.com/blairham/kind-aws/addons"
	"github.com/blairham/kind-aws/addons/config"
)

// The services add-on offers exactly what the target provider offers
// kind-compose, for the same file and namespace: kind-compose moves from
// one to the other, and a project's ${KIND_AWS_...} and fragments must
// not notice.
func TestServicesAddonOutputsMatchTheTargetProvider(t *testing.T) {
	const ns = "shop"
	f := &config.File{
		Region: "us-east-1",
		RDS: []config.RDS{
			{
				Endpoint: "orders-db.abc123.us-east-1.rds.amazonaws.com", Port: 5432, Engine: config.EnginePostgres,
				MasterUsername: "app", MasterPassword: "hunter2", DBName: "orders",
			},
			{Endpoint: "legacy.abc123.us-east-1.rds.amazonaws.com", Port: 3306, MasterUsername: "root"},
		},
		ElastiCache: []config.ElastiCache{
			{
				PrimaryEndpoint: "master.sessions.abc123.use1.cache.amazonaws.com",
				ReaderEndpoint:  "replica.sessions.abc123.use1.cache.amazonaws.com",
			},
			{
				ConfigurationEndpoint: "clustercfg.carts.abc123.use1.cache.amazonaws.com",
				ClusterMode:           config.ClusterModeEnabled,
			},
		},
		MSK: []config.MSK{{
			ClusterName: "events",
			Brokers:     []string{"b-1.events.x.kafka.us-east-1.amazonaws.com", "b-2.events.x.kafka.us-east-1.amazonaws.com"},
		}},
		MSKServerless: []config.MSKServerless{{
			ClusterName: "stream",
			Bootstrap:   "boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com",
			VPCConfigs:  []config.MSKVPCConfig{{SubnetIDs: []string{"a", "b"}}},
		}},
		S3: &config.S3{Buckets: []string{"my.bucket"}},
	}
	ad, ok := addons.Services(addons.ServicesOptions{File: f, Namespace: ns}).(addon.Outputter)
	if !ok {
		t.Fatal("the services add-on is no addon.Outputter")
	}
	got, err := ad.Outputs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Prefix != outputPrefix {
		t.Errorf("prefix = %q, want %q", got.Prefix, outputPrefix)
	}
	if want := outputs(f, ns); !maps.Equal(got.Values, want) {
		t.Errorf("values = %v\nwant     %v", got.Values, want)
	}
	want := provided(f, ns)
	if len(got.Services) != len(want) || len(want) != 4 {
		t.Fatalf("services = %v\nwant       %v", got.Services, want)
	}
	for name, w := range want {
		g, ok := got.Services[name]
		if !ok || !maps.Equal(g.Outputs, w.GetOutputs()) || len(g.Capabilities) != len(w.GetCapabilities()) {
			t.Errorf("%s = %+v\nwant %v", name, g, w)
			continue
		}
		for cname, wc := range w.GetCapabilities() {
			gc := g.Capabilities[cname]
			if !slices.Equal(gc.Outputs, wc.GetOutputs()) || !slices.Equal(gc.Secrets, wc.GetSecrets()) {
				t.Errorf("%s capability %s = %+v, want %v", name, cname, gc, wc)
			}
		}
		if len(g.Secrets) != len(w.GetSecrets()) {
			t.Errorf("%s secrets = %v, want %v", name, g.Secrets, w.GetSecrets())
		}
		for sname, ws := range w.GetSecrets() {
			gs := g.Secrets[sname]
			if gs.Namespace != ws.GetNamespace() || gs.Name != ws.GetName() || !slices.Equal(gs.Keys, ws.GetKeys()) {
				t.Errorf("%s secret %s = %+v, want %v", name, sname, gs, ws)
			}
		}
	}
}
