// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/blairham/cluster-providers/addon"

	"github.com/blairham/kind-aws/addons"
	"github.com/blairham/kind-aws/addons/config"
)

// The services add-on's outputs and provided services are what kind-compose
// offers a project as ${KIND_AWS_...} and to its fragments, so they must not
// change by accident. The golden file was written when they were pinned equal
// to the removed target provider plugin's, so projects that moved from the
// plugin keep the same names and values. Set KIND_AWS_UPDATE_GOLDEN=1 to
// rewrite it after a deliberate change.
func TestServicesAddonOutputsAreStable(t *testing.T) {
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
	gotJSON, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	gotJSON = append(gotJSON, '\n')
	const golden = "testdata/services-outputs.golden.json"
	if os.Getenv("KIND_AWS_UPDATE_GOLDEN") == "1" {
		if werr := os.WriteFile(golden, gotJSON, 0o644); werr != nil {
			t.Fatal(werr)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotJSON, want) {
		t.Errorf("the services add-on's outputs changed; got\n%s\nwant (%s)\n%s", gotJSON, golden, want)
	}
}
