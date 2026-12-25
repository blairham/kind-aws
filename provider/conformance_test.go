// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"

	"github.com/kindstack-io/kind-aws/provider"
)

// TestConformance runs cluster-providers' suite against a real kind-aws
// cluster, which it creates, grants a role in and deletes. It needs docker,
// kind-aws's image (make image) and minutes, so it skips unless
// KIND_AWS_E2E=1; CI runs it in e2e.yml. The caller's kubeconfig must come
// out as it went in.
func TestConformance(t *testing.T) {
	if os.Getenv("KIND_AWS_E2E") != "1" {
		t.Skip("set KIND_AWS_E2E=1 to run against a real kind-aws cluster")
	}
	home := t.TempDir()
	userKC := filepath.Join(home, ".kube", "config")
	if err := os.MkdirAll(filepath.Dir(userKC), 0o700); err != nil {
		t.Fatal(err)
	}
	orig := []byte("apiVersion: v1\nkind: Config\ncurrent-context: mine\n")
	if err := os.WriteFile(userKC, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", userKC)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))

	conformance.Provider(t, conformance.Harness{
		Driver:   provider.Driver(),
		Ref:      cluster.Ref{Name: "kacp"},
		Settings: cluster.Settings{Owner: "conformance", StateDir: t.TempDir()},
		Grant: cluster.Grant{
			Namespace:      "default",
			ServiceAccount: "conformance",
			Role:           "arn:aws:iam::000000000000:role/conformance",
		},
		Timeout: 20 * time.Minute,
	})

	if got, err := os.ReadFile(userKC); err != nil || !bytes.Equal(got, orig) {
		t.Errorf("the caller's kubeconfig changed: %q, %v", got, err)
	}
}
