// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// mountHome: is read from the file, and is off when the file says nothing.
func TestMountHomeIsOptIn(t *testing.T) {
	for name, c := range map[string]struct {
		yaml string
		want bool
	}{
		"absent": {yaml: "name: c\n", want: false},
		"asked":  {yaml: "name: c\nmountHome: true\n", want: true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "kind-aws.yml")
			if err := os.WriteFile(path, []byte(c.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if f.MountHome != c.want {
				t.Errorf("MountHome = %v, want %v", f.MountHome, c.want)
			}
		})
	}
}
