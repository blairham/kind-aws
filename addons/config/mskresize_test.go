// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestAZIDPrefix(t *testing.T) {
	t.Parallel()
	for region, want := range map[string]string{
		"us-east-1": "use1", "eu-west-2": "euw2", "ap-southeast-1": "apse1", "ap-northeast-3": "apne3",
		"ca-central-1": "cac1", "us-gov-west-1": "usgw1", "local": "local",
	} {
		if got := azIDPrefix(region); got != want {
			t.Errorf("%s: %q, want %q", region, got, want)
		}
	}
}

// The brokers' racks are the file region's zone IDs, one per zone.
func TestMSKRacks(t *testing.T) {
	t.Parallel()
	f, err := load(t, "region: eu-west-1\n"+mskFile(mskTwo))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.MSK[0].Racks(); !slices.Equal(got, []string{"euw1-az1", "euw1-az2"}) {
		t.Errorf("racks %v", got)
	}
}

func brokers(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("b-%d.orders.abc123.c2.kafka.us-east-1.amazonaws.com", i+1)
	}
	return out
}

// An installed cluster grows by whole zones and keeps its quorum and zones;
// it never shrinks.
func TestMSKGrow(t *testing.T) {
	t.Parallel()
	m := MSK{ClusterName: "orders", Brokers: brokers(6)}
	if err := m.Grow(2, 2, 2); err != nil {
		t.Fatal(err)
	}
	// Six brokers alone would be three zones and three voters.
	if m.Voters() != 2 || m.Zones() != 2 || len(m.Racks()) != 2 {
		t.Errorf("voters %d, zones %d, racks %v", m.Voters(), m.Zones(), m.Racks())
	}
	subnets := &MSKBrokerNodeGroupInfo{ClientSubnets: []string{"a", "b", "c"}}
	for _, tc := range []struct {
		want    string
		m       MSK
		brokers int
		voters  int
		zones   int
	}{
		{m: MSK{ClusterName: "orders", Brokers: brokers(4)}, brokers: 6, voters: 3, zones: 2, want: "cannot remove brokers"},
		{m: MSK{ClusterName: "orders", Brokers: brokers(9)}, brokers: 6, voters: 3, zones: 2, want: "multiples of 2"},
		{
			m:       MSK{ClusterName: "orders", Brokers: brokers(12), BrokerNodeGroupInfo: subnets},
			brokers: 6, voters: 3, zones: 2, want: "cannot change a cluster's zones",
		},
	} {
		if err := tc.m.Grow(tc.brokers, tc.voters, tc.zones); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d brokers from %d: %v, want %q", len(tc.m.Brokers), tc.brokers, err, tc.want)
		}
	}
	m = MSK{ClusterName: "orders", Brokers: brokers(6), BrokerNodeGroupInfo: subnets}
	if err := m.Grow(3, 3, 3); err != nil || m.Voters() != 3 {
		t.Errorf("3 to 6 over 3 zones: %v, voters %d", err, m.Voters())
	}
}
