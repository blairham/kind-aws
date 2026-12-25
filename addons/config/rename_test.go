// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultPathPrefersTheNewName pins the rename's file lookup: kind-aws.yml
// first, kind-eks.yml only when kind-aws.yml is missing, and kind-aws.yml
// named in the error when neither exists.
func TestDefaultPathPrefersTheNewName(t *testing.T) {
	write := func(t *testing.T, dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("name: t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		want  string
		files []string
	}{
		{name: "neither", want: DefaultFile},
		{name: "only the new name", files: []string{DefaultFile}, want: DefaultFile},
		{name: "only the old name", files: []string{LegacyFile}, want: LegacyFile},
		{name: "both", files: []string{DefaultFile, LegacyFile}, want: DefaultFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				write(t, dir, f)
			}
			if got := DefaultPath(dir); got != filepath.Join(dir, tc.want) {
				t.Errorf("DefaultPath = %q, want %q", got, filepath.Join(dir, tc.want))
			}
		})
	}
}

// TestLoadReadsTheLegacyFile is the fallback end to end: Load with no path in
// a directory holding only kind-eks.yml reads it.
func TestLoadReadsTheLegacyFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, LegacyFile), []byte("name: legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	f, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "legacy" || filepath.Base(f.Path) != LegacyFile {
		t.Errorf("Load(\"\") = name %q from %q, want legacy from %s", f.Name, f.Path, LegacyFile)
	}
}
