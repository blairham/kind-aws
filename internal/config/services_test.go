// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A services install takes the rds, elasticache and msk sections from a
// file and ignores the cluster's: no name, a bad node group or ALB port do
// not matter, a bad services section does, and so does having none.
func TestLoadServicesUsesOnlyTheServicesSections(t *testing.T) {
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "kind-aws.yml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const rds = `
rds:
  - endpoint: app-db.abc123.us-east-1.rds.amazonaws.com
    version: "8.4"
    masterUsername: admin
    masterPassword: x
`
	f, err := LoadServices(write(`
nodeGroups:
  - name: "Not A Label"
loadBalancer:
  alb:
    ports: {"http": 1}` + rds))
	if err != nil {
		t.Fatalf("the cluster's sections were checked: %v", err)
	}
	if len(f.RDS) != 1 || f.RDS[0].Port != DefaultMySQLPort {
		t.Errorf("rds %+v", f.RDS)
	}
	bad := strings.Replace(rds, "    version: \"8.4\"\n", "", 1)
	if _, err := LoadServices(write(bad)); err == nil || !strings.Contains(err.Error(), "version") {
		t.Errorf("a bad rds section: %v", err)
	}
	if _, err := LoadServices(write("name: local\n")); err == nil {
		t.Error("a file with no services sections was accepted")
	}
	if _, err := Load(write("nodeGroups: [{name: g}]" + rds)); err == nil {
		t.Error("Load accepted a file with no name")
	}
}
