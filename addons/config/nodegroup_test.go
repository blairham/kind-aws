// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

// A node group's instanceType and zones are checked as AWS would: an EC2
// instance type, and zones of the file's region, each once.
func TestNodeGroupInstanceTypeAndZones(t *testing.T) {
	for _, c := range []struct {
		name, group, want string
	}{
		{"valid", `{name: g, instanceType: m7gd.2xlarge, zones: [eu-west-1a, eu-west-1c]}`, ""},
		{"no type", `{name: g, instanceType: large}`, "is not an EC2 instance type"},
		{"other region", `{name: g, zones: [us-east-1a]}`, `zone "us-east-1a" is not an Availability Zone of eu-west-1`},
		{"zone id", `{name: g, zones: [euw1-az1]}`, "is not an Availability Zone"},
		{"twice", `{name: g, zones: [eu-west-1a, eu-west-1a]}`, "zone eu-west-1a appears twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := load(t, "name: t\nregion: eu-west-1\nnodeGroups:\n  - "+c.group+"\n")
			switch {
			case c.want == "" && err != nil:
				t.Fatal(err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("error %v, want %q", err, c.want)
			}
		})
	}
}

// The defaults are computed, never written into the file: a saved config
// stays as written, so an existing cluster's installed config does not look
// changed to a newer kind-aws.
func TestNodeGroupDefaultsStayOutOfTheFile(t *testing.T) {
	f, err := load(t, "name: t\nnodeGroups:\n  - {name: g}\n")
	if err != nil {
		t.Fatal(err)
	}
	g := f.NodeGroups[0]
	if g.InstanceType != "" || g.Zones != nil {
		t.Errorf("defaults written into the file: %+v", g)
	}
	if g.Type() != DefaultInstanceType {
		t.Errorf("Type() = %s", g.Type())
	}
	if z := f.GroupZones(g); len(z) != 3 || z[0] != "us-east-1a" || z[2] != "us-east-1c" {
		t.Errorf("GroupZones = %v", z)
	}
}
