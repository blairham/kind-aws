// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzLoad feeds kind-aws.yml shapes to Load: it may refuse them, never panic.
func FuzzLoad(f *testing.F) {
	f.Add("name: x\n")
	f.Add("name: forever\nnodeGroups:\n  - name: gpu\n    gpus: 1\n    taints: [{key: k, effect: NoSchedule}]\n")
	f.Add(
		"name: x\nrds:\n  - endpoint: a.b\n    version: \"8.4\"\n    masterUsername: admin\n    parameters: {a: \"1\"}\n",
	)
	f.Add(
		"name: x\ns3: {buckets: [b]}\npodIdentity:\n  - {namespace: n, serviceAccount: s, roleArn: r, s3: {read: [b]}}\n",
	)
	f.Fuzz(func(t *testing.T, doc string) {
		p := filepath.Join(t.TempDir(), DefaultFile)
		if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := Load(p)
		if err == nil && f.Name == "" {
			t.Fatalf("Load accepted a file with no name: %q", doc)
		}
	})
}
