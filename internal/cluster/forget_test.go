// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// After a delete, kind-aws's own kubeconfig for the cluster and its directory
// go; a kubeconfig the user named stays, and so does anything else in the
// directory (#129).
func TestForgetKubeconfig(t *testing.T) {
	write := func(t *testing.T, p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("apiVersion: v1\nkind: Config\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(p string) bool { _, err := os.Stat(p); return errors.Is(err, fs.ErrNotExist) }

	t.Run("its own", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		p := DefaultKubeconfig("shop")
		write(t, p)
		if err := forgetKubeconfig(p, "shop"); err != nil {
			t.Fatal(err)
		}
		if !gone(p) || !gone(filepath.Dir(p)) {
			t.Errorf("%s or its directory is still there", p)
		}
	})
	t.Run("already gone", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		if err := forgetKubeconfig(DefaultKubeconfig("shop"), "shop"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("something else beside it", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		p := DefaultKubeconfig("shop")
		write(t, p)
		other := filepath.Join(filepath.Dir(p), "notes")
		write(t, other)
		if err := forgetKubeconfig(p, "shop"); err != nil {
			t.Fatal(err)
		}
		if !gone(p) || gone(other) {
			t.Errorf("want %s removed and %s kept", p, other)
		}
	})
	t.Run("the user's", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		p := filepath.Join(t.TempDir(), "my-kubeconfig")
		write(t, p)
		if err := forgetKubeconfig(p, "shop"); err != nil {
			t.Fatal(err)
		}
		if gone(p) {
			t.Errorf("removed the user's %s", p)
		}
	})
}
