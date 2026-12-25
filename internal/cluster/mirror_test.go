// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/kindstack-io/kind-aws/addons/config"
)

// The hosts.toml names the stand-in as the server and lists no hosts: a
// [host] entry would make the stand-in a mirror in front of the real
// registry, and pulls it misses would fall through to AWS.
func TestHostsTOMLReplacesTheRegistry(t *testing.T) {
	s := HostsTOML("123456789012.dkr.ecr.us-east-1.amazonaws.com", "http://10.96.0.20:5001")
	if !strings.HasPrefix(s, mirrorMarker) {
		t.Errorf("first line does not carry %q:\n%s", mirrorMarker, s)
	}
	var v map[string]any
	if _, err := toml.Decode(s, &v); err != nil {
		t.Fatalf("not TOML: %v\n%s", err, s)
	}
	if v["server"] != "http://10.96.0.20:5001" {
		t.Errorf("server = %v", v["server"])
	}
	if _, ok := v["host"]; ok {
		t.Errorf("has [host] entries, so misses would fall through:\n%s", s)
	}
}

func TestKindConfigReadsCertsDir(t *testing.T) {
	cfg, err := KindConfig(&config.File{Name: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ContainerdConfigPatches) != 1 || !configPath.MatchString(cfg.ContainerdConfigPatches[0]) {
		t.Errorf("containerd patches %q do not set config_path to %s", cfg.ContainerdConfigPatches, certsDir)
	}
}
