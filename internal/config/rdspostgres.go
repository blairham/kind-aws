// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// RDS engines.
const (
	EngineMySQL    = "mysql"
	EnginePostgres = "postgres"
)

// DefaultPostgresPort is RDS for PostgreSQL's default port.
const DefaultPostgresPort = 5432

// ForceSSLParameter is RDS's rds.force_ssl: on, a client without TLS is
// refused. RDS turns it on by default from PostgreSQL 15.
const ForceSSLParameter = "rds.force_ssl"

// postgresVersions are the RDS for PostgreSQL major versions RDS offers in
// standard support, each with the official image that stands in for it,
// pinned. 13 is past its end of life upstream and only in RDS's paid
// Extended Support:
// https://docs.aws.amazon.com/AmazonRDS/latest/PostgreSQLReleaseNotes/postgresql-release-calendar.html
var postgresVersions = map[string]string{
	"14": "postgres:14.25",
	"15": "postgres:15.20",
	"16": "postgres:16.16",
	"17": "postgres:17.12",
	"18": "postgres:18.7",
}

// postgresVersionPattern is an engine_version as RDS takes it for Postgres:
// a major ("16"), or a major and minor ("16.4").
var postgresVersionPattern = regexp.MustCompile(`^(\d+)(\.\d+)?$`)

// Major is a Postgres instance's major version, or "" for another engine or
// a version that is not one.
func (r RDS) Major() string {
	m := postgresVersionPattern.FindStringSubmatch(r.Version)
	if r.Engine != EnginePostgres || m == nil {
		return ""
	}
	return m[1]
}

// MajorAtLeast reports whether a Postgres instance's major is n or later.
func (r RDS) MajorAtLeast(n int) bool {
	m, err := strconv.Atoi(r.Major())
	return err == nil && m >= n
}

// Image is the image the instance runs: for Postgres the one pinned for its
// major, whatever minor it names; for MySQL the official image of its version.
func (r RDS) Image() string {
	if r.Engine == EnginePostgres {
		return postgresVersions[r.Major()]
	}
	return "mysql:" + r.Version
}

// ForceSSL is rds.force_ssl for a Postgres instance: the parameter group's,
// else RDS's default for the major.
func (r RDS) ForceSSL() bool {
	if v, ok := r.Parameters[ForceSSLParameter]; ok {
		return v == "1" || strings.EqualFold(v, "on") || strings.EqualFold(v, "true")
	}
	return r.MajorAtLeast(15)
}

// PostgresParameters are the parameter group's settings Postgres itself takes,
// sorted by name: rds.* are RDS's own, applied by the stand-in around it.
func (r RDS) PostgresParameters() []string {
	keys := slices.Sorted(maps.Keys(r.Parameters))
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if !strings.HasPrefix(k, "rds.") {
			out = append(out, k)
		}
	}
	return out
}

// DefaultPort is the engine's default port.
func (r RDS) DefaultPort() int32 {
	if r.Engine == EnginePostgres {
		return DefaultPostgresPort
	}
	return DefaultMySQLPort
}

func (r RDS) validateEngine() []error {
	switch r.Engine {
	case EngineMySQL:
		return nil
	case EnginePostgres:
	default:
		return []error{fmt.Errorf("rds %s: engine %q is not supported (mysql or postgres)", r.Endpoint, r.Engine)}
	}
	var errs []error
	if r.Version != "" && r.Image() == "" {
		errs = append(errs, fmt.Errorf("rds %s: RDS does not offer postgres %q here (it offers %s)",
			r.Endpoint, r.Version, strings.Join(slices.Sorted(maps.Keys(postgresVersions)), ", ")))
	}
	if v, ok := r.Parameters[ForceSSLParameter]; ok && v != "0" && v != "1" {
		errs = append(errs, fmt.Errorf("rds %s: %s is 0 or 1, not %q", r.Endpoint, ForceSSLParameter, v))
	}
	for k := range r.Parameters {
		// Each becomes -c k=v.
		if strings.ContainsAny(k, "= \t\n") {
			errs = append(errs, fmt.Errorf("rds %s: parameter %q is not a parameter name", r.Endpoint, k))
		}
	}
	return errs
}
