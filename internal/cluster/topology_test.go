// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"

	"github.com/kindstack-io/kind-aws/addons/config"
)

// Every node carries EKS's placement and size labels: a group's nodes go
// round its zones in turn (the region's a, b and c by default), with its
// instance type (t3.medium by default); the control plane, where workloads
// run without node groups, is in the first zone; the file's labels win.
func TestNodesCarryZoneAndInstanceTypeLabels(t *testing.T) {
	f := &config.File{Name: "t", Region: "eu-west-1", NodeGroups: []config.NodeGroup{
		{Name: "default", Count: 4},
		{Name: "big", Count: 2, InstanceType: "m5.2xlarge", Zones: []string{"eu-west-1c", "eu-west-1a"}},
		{Name: "pinned", Count: 1, Labels: map[string]string{corev1.LabelTopologyZone: "eu-west-1b"}},
	}}
	cfg, err := KindConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	type want struct{ group, zone, typ string }
	wants := []want{
		{"", "eu-west-1a", "t3.medium"},
		{"default", "eu-west-1a", "t3.medium"},
		{"default", "eu-west-1b", "t3.medium"},
		{"default", "eu-west-1c", "t3.medium"},
		{"default", "eu-west-1a", "t3.medium"},
		{"big", "eu-west-1c", "m5.2xlarge"},
		{"big", "eu-west-1a", "m5.2xlarge"},
		{"pinned", "eu-west-1b", "t3.medium"},
	}
	if len(cfg.Nodes) != len(wants) {
		t.Fatalf("%d nodes, want %d", len(cfg.Nodes), len(wants))
	}
	for i, w := range wants {
		n := cfg.Nodes[i]
		if (w.group == "") != (n.Role == v1alpha4.ControlPlaneRole) {
			t.Errorf("node %d: role %s", i, n.Role)
		}
		l := n.Labels
		if l[NodeGroupLabel] != w.group || l[corev1.LabelTopologyZone] != w.zone ||
			l[corev1.LabelInstanceTypeStable] != w.typ || l[corev1.LabelTopologyRegion] != "eu-west-1" {
			t.Errorf("node %d labels %v, want group %q, zone %s, type %s in eu-west-1", i, l, w.group, w.zone, w.typ)
		}
	}
}
