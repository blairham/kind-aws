// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"testing"

	"github.com/kindstack-io/kind-aws/addons/config"
)

func TestKindConfigMountsOnlyWhatItIsGiven(t *testing.T) {
	f := &config.File{Name: "t", NodeGroups: []config.NodeGroup{{Name: "g", Count: 2}}}
	cfg, err := KindConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range cfg.Nodes {
		if len(n.ExtraMounts) != 0 {
			t.Fatalf("a cluster the CLI makes mounts %v, want nothing", n.ExtraMounts)
		}
	}
	f.HostMounts = []string{"/Users/someone"}
	if cfg, err = KindConfig(f); err != nil {
		t.Fatal(err)
	}
	for _, n := range cfg.Nodes {
		if len(n.ExtraMounts) != 1 || n.ExtraMounts[0].HostPath != "/Users/someone" ||
			n.ExtraMounts[0].ContainerPath != "/Users/someone" {
			t.Errorf("%s node mounts %v, want the home directory at the same path", n.Role, n.ExtraMounts)
		}
	}
}
