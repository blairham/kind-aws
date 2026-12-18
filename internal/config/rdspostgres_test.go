// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"strings"
	"testing"
)

func pgFile(version string, params map[string]string) *File {
	f := &File{RDS: []RDS{{
		Endpoint: "pg.abc.us-east-1.rds.amazonaws.com", Engine: "postgres", Version: version,
		MasterUsername: "postgres", MasterPassword: "x", Parameters: params,
	}}}
	f.defaults()
	return f
}

func TestPostgresVersions(t *testing.T) {
	for version, want := range map[string]string{
		"14": "postgres:14.25", "15": "postgres:15.20", "16": "postgres:16.16", "16.4": "postgres:16.16",
		"17": "postgres:17.12", "18.1": "postgres:18.7",
	} {
		f := pgFile(version, nil)
		if errs := f.validateServices(); len(errs) > 0 {
			t.Errorf("%s: %v", version, errs)
		}
		if got := f.RDS[0].Image(); got != want {
			t.Errorf("%s runs %s, want %s", version, got, want)
		}
	}
	// 13 is RDS's paid Extended Support only, and past its end of life.
	for _, version := range []string{"13", "99", "16.x", "latest"} {
		if errs := pgFile(version, nil).validateServices(); len(errs) == 0 {
			t.Errorf("postgres %q was accepted", version)
		}
	}
	if errs := pgFile("16", map[string]string{"rds.force_ssl": "yes"}).validateServices(); len(errs) == 0 {
		t.Error("rds.force_ssl=yes was accepted")
	}
	if errs := (&File{RDS: []RDS{{Endpoint: "x", Engine: "oracle-ee", Version: "1", MasterUsername: "a"}}}).
		validateServices(); len(errs) == 0 || !strings.Contains(errs[0].Error(), "mysql or postgres") {
		t.Errorf("oracle-ee: %v", errs)
	}
}

func TestPostgresDefaultsAreRDSs(t *testing.T) {
	if p := pgFile("16", nil).RDS[0].Port; p != 5432 {
		t.Errorf("port %d, want 5432", p)
	}
	// rds.force_ssl is on by default from 15.
	for version, want := range map[string]bool{"14": false, "15": true, "18": true} {
		if got := pgFile(version, nil).RDS[0].ForceSSL(); got != want {
			t.Errorf("%s: force_ssl %v, want %v", version, got, want)
		}
	}
	r := pgFile("16", map[string]string{"rds.force_ssl": "0", "work_mem": "8MB"}).RDS[0]
	if r.ForceSSL() {
		t.Error("rds.force_ssl=0 left it on")
	}
	if got := r.PostgresParameters(); !slices.Equal(got, []string{"work_mem"}) {
		t.Errorf("parameters Postgres is given: %v", got)
	}
}
