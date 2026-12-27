// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/blairham/cluster-providers/cluster"

	"github.com/blairham/kind-aws/addons/config"
)

// servicesFile is a kind-aws.yml with a data service and a grant on it.
const servicesFile = `name: ignored
rds:
- endpoint: orders-db.abc123.us-east-1.rds.amazonaws.com
  engine: postgres
  version: "16"
  masterUsername: app
  masterPassword: hunter2
mountHome: true
`

func shapedProvider(t *testing.T, o Options) (*provider, *fakeBackend) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kind-aws.yml")
	if err := os.WriteFile(path, []byte(servicesFile), 0o600); err != nil {
		t.Fatal(err)
	}
	base, err := config.LoadWithEnv(path, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	b := newFakeBackend(t)
	p := testProvider(t, b)
	p.base = base
	p.clusterOnly, p.mounts = o.ClusterOnly, o.Mounts
	p.home = func() (string, error) { return "/home/someone", nil }
	return p, b
}

// ClusterOnly makes the cluster without the file's data services, which a
// caller installs per namespace; without it they are the cluster's own.
func TestClusterOnlyLeavesTheDataServicesOut(t *testing.T) {
	for _, only := range []bool{false, true} {
		p, b := shapedProvider(t, Options{ClusterOnly: only})
		if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
			t.Fatal(err)
		}
		if got := b.created["dev"].HasServices(); got == only {
			t.Errorf("ClusterOnly %v: the cluster was made with data services %v", only, got)
		}
		if !p.base.HasServices() {
			t.Error("ClusterOnly changed the provider's own file")
		}
	}
}

// Mounts are mounted on every node, and the file's mountHome: adds the
// home directory, as kind-compose's provider target mounted it.
func TestMountsAndMountHome(t *testing.T) {
	p, b := shapedProvider(t, Options{Mounts: []string{"/work"}})
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := b.created["dev"].HostMounts, []string{"/work", "/home/someone"}; !slices.Equal(got, want) {
		t.Errorf("mounts %v, want %v", got, want)
	}

	p, _ = shapedProvider(t, Options{})
	p.home = func() (string, error) { return "", errors.New("no home") }
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err == nil {
		t.Error("mountHome without a home directory was accepted")
	}
}

// A relative mount is refused when the provider is made.
func TestMountsMustBeAbsolute(t *testing.T) {
	_, err := New(Options{Mounts: []string{"work"}}, cluster.Settings{Owner: owner, StateDir: t.TempDir()})
	var oe *cluster.OptionsError
	if !errors.As(err, &oe) {
		t.Errorf("got %v, want an *cluster.OptionsError", err)
	}
}
