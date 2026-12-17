// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// RDSAccess is what a role may do in the RDS stand-in: rds-db:connect on
// the resources IAM names, written as an IAM policy writes them,
//
//	arn:aws:rds-db:<region>:<account>:dbuser:<resource-id>/<db-user>
//
// so the ARNs in a role's Terraform policy can be copied in unchanged.
type RDSAccess struct {
	Connect []string `json:"connect"`
}

// dbUserARN is an rds-db:connect resource.
type dbUserARN struct {
	Region, Account, ResourceID, DBUser string
}

// dbUserARNPattern is the resource form IAM documents for rds-db:connect.
var dbUserARNPattern = regexp.MustCompile(
	`^arn:(aws|aws-cn|aws-us-gov):rds-db:([a-z0-9-]+|\*):([0-9]{12}|\*):dbuser:([^/]+)/(.+)$`,
)

// resourceIDPattern is an instance's resource id (DbiResourceId).
var resourceIDPattern = regexp.MustCompile(`^db-[A-Z0-9]+$`)

func parseDBUserARN(s string) (dbUserARN, error) {
	m := dbUserARNPattern.FindStringSubmatch(s)
	if m == nil {
		return dbUserARN{}, fmt.Errorf("%q is not an rds-db:connect resource "+
			"(arn:aws:rds-db:<region>:<account>:dbuser:<resource-id>/<db-user>)", s)
	}
	a := dbUserARN{Region: m[2], Account: m[3], ResourceID: m[4], DBUser: m[5]}
	// IAM allows * anywhere in a resource; localiam's policy matches a user
	// exactly or entirely, so a partial wildcard is refused rather than
	// granted wider or narrower than it reads.
	for _, part := range []string{a.ResourceID, a.DBUser} {
		if part != "*" && strings.ContainsAny(part, "*?") {
			return dbUserARN{}, fmt.Errorf("%q: a wildcard must be the whole resource id or db user", s)
		}
	}
	return a, nil
}

// matches reports whether the resource names instance r in region.
func (a dbUserARN) matches(r RDS, region string) bool {
	return (a.Region == "*" || a.Region == region) &&
		(a.ResourceID == "*" || (r.ResourceID != "" && a.ResourceID == r.ResourceID))
}

// IAMInstances are the RDS instances with IAM database authentication on.
func (f *File) IAMInstances() []RDS {
	var out []RDS
	for _, r := range f.RDS {
		if r.IAMDatabaseAuthenticationEnabled {
			out = append(out, r)
		}
	}
	return out
}

// NeedsIAMKeys reports whether a services instance of f has static keys:
// there are associations to give them to, and a stand-in (RDS with IAM
// database authentication, or S3) that takes them.
func (f *File) NeedsIAMKeys() bool {
	return len(f.PodIdentity) > 0 && (len(f.IAMInstances()) > 0 || f.S3 != nil)
}

// RDSConnectUser is the database user association a may connect to instance
// r as: a name, * for any, or false for none. Validate has refused anything
// it cannot answer with one.
func (f *File) RDSConnectUser(a Association, r RDS) (string, bool) {
	if a.RDS == nil || !r.IAMDatabaseAuthenticationEnabled {
		return "", false
	}
	users := f.connectUsers(a, r)
	switch {
	case len(users) == 0:
		return "", false
	case slices.Contains(users, "*"):
		return "*", true
	default:
		return users[0], true
	}
}

// connectUsers are the distinct db users a's resources grant on r.
func (f *File) connectUsers(a Association, r RDS) []string {
	var users []string
	for _, s := range a.RDS.Connect {
		arn, err := parseDBUserARN(s)
		if err != nil || !arn.matches(r, f.Region) {
			continue
		}
		users = append(users, arn.DBUser)
	}
	slices.Sort(users)
	return slices.Compact(users)
}

// validateRDSIAM checks the instances' IAM settings.
func (f *File) validateRDSIAM() []error {
	var errs []error
	seen := map[string]string{}
	for _, r := range f.RDS {
		if r.ResourceID == "" {
			continue
		}
		if !resourceIDPattern.MatchString(r.ResourceID) {
			errs = append(errs, fmt.Errorf("rds %s: resourceId %q is not a resource id (db-...)", r.Endpoint, r.ResourceID))
		}
		if other, ok := seen[r.ResourceID]; ok {
			errs = append(errs, fmt.Errorf("rds %s: resourceId %s is also %s's", r.Endpoint, r.ResourceID, other))
		}
		seen[r.ResourceID] = r.Endpoint
	}
	return errs
}

// validateRDSAccess checks the associations' rds: grants against the
// instances they name.
func (f *File) validateRDSAccess() []error {
	var errs []error
	iam := f.IAMInstances()
	for _, a := range f.PodIdentity {
		if a.RDS == nil {
			continue
		}
		if len(iam) == 0 {
			errs = append(errs, fmt.Errorf("podIdentity %s: grants rds-db:connect but no rds instance "+
				"has iamDatabaseAuthenticationEnabled", a.Key()))
			continue
		}
		for _, s := range a.RDS.Connect {
			arn, err := parseDBUserARN(s)
			if err != nil {
				errs = append(errs, fmt.Errorf("podIdentity %s: %w", a.Key(), err))
				continue
			}
			if err := f.checkResourceID(arn); err != nil {
				errs = append(errs, fmt.Errorf("podIdentity %s: %q: %w", a.Key(), s, err))
			}
		}
		for _, r := range iam {
			// localiam's policy holds one db user per role and instance (or
			// all of them), so two named users would lose one.
			if users := f.connectUsers(a, r); len(users) > 1 && !slices.Contains(users, "*") {
				errs = append(errs, fmt.Errorf("podIdentity %s: grants %s users %s; the stand-in grants one db user "+
					"per role and instance, or *", a.Key(), r.Endpoint, strings.Join(users, ", ")))
			}
		}
	}
	return errs
}

// checkResourceID refuses a resource id that names no IAM-enabled instance.
func (f *File) checkResourceID(arn dbUserARN) error {
	if arn.ResourceID == "*" {
		return nil
	}
	for _, r := range f.RDS {
		if r.ResourceID != arn.ResourceID {
			continue
		}
		if !r.IAMDatabaseAuthenticationEnabled {
			return fmt.Errorf("rds %s does not have iamDatabaseAuthenticationEnabled", r.Endpoint)
		}
		return nil
	}
	return fmt.Errorf("no rds instance has resourceId %s", arn.ResourceID)
}
