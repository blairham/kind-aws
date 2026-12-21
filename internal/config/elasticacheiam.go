// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// CacheUser is an ElastiCache user with IAM authentication in a replication
// group's user group. IAM requires its user id and user name to be the same,
// so one name serves for both, and it is what a client's AUTH names.
type CacheUser struct {
	UserID string `json:"userId"`
	// AccessString is the user's ElastiCache access string: which commands
	// and keys it may use. Empty is AWS's usual "on ~* +@all".
	AccessString string `json:"accessString,omitempty"`
}

// DefaultAccessString is a cache user's access string when none is given.
const DefaultAccessString = "on ~* +@all"

// Access is the user's access string.
func (u CacheUser) Access() string {
	if u.AccessString == "" {
		return DefaultAccessString
	}
	return u.AccessString
}

// ElastiCacheAccess is what a role may do in the ElastiCache stand-in:
// elasticache:Connect on the resources IAM names, written as an IAM policy
// writes them,
//
//	arn:aws:elasticache:<region>:<account>:replicationgroup:<replication-group-id>
//	arn:aws:elasticache:<region>:<account>:user:<user-id>
//
// IAM grants a connection only when both the replication group and the user
// are among them, so a grant lists both.
type ElastiCacheAccess struct {
	Connect []string `json:"connect"`
}

// cacheARN is an elasticache:Connect resource.
type cacheARN struct {
	Region, Account, Kind, ID string
}

const (
	cacheKindGroup = "replicationgroup"
	cacheKindUser  = "user"
)

var (
	cacheARNPattern = regexp.MustCompile(
		`^arn:(aws|aws-cn|aws-us-gov):elasticache:([a-z0-9-]+|\*):([0-9]{12}|\*):(replicationgroup|user):(.+)$`,
	)
	// cacheUserID is UserId's constraint: a letter, then letters, digits
	// or hyphens, with no trailing or doubled hyphen.
	cacheUserID = regexp.MustCompile(`^[a-zA-Z]([a-zA-Z0-9]|-[a-zA-Z0-9]){0,39}$`)
)

func parseCacheARN(s string) (cacheARN, error) {
	m := cacheARNPattern.FindStringSubmatch(s)
	if m == nil {
		return cacheARN{}, fmt.Errorf("%q is not an elasticache:Connect resource "+
			"(arn:aws:elasticache:<region>:<account>:replicationgroup:<id> or ...:user:<user-id>)", s)
	}
	a := cacheARN{Region: m[2], Account: m[3], Kind: m[4], ID: m[5]}
	// As for rds-db:connect: localiam matches a user exactly or entirely, so
	// a partial wildcard is refused rather than granted wider or narrower.
	if a.ID != "*" && strings.ContainsAny(a.ID, "*?") {
		return cacheARN{}, fmt.Errorf("%q: a wildcard must be the whole id", s)
	}
	return a, nil
}

func (a cacheARN) inRegion(region string) bool { return a.Region == "*" || a.Region == region }

// IAMCacheGroups are the replication groups with IAM users.
func (f *File) IAMCacheGroups() []ElastiCache {
	var out []ElastiCache
	for _, e := range f.ElastiCache {
		if len(e.IAMUsers) > 0 {
			out = append(out, e)
		}
	}
	return out
}

// ElastiCacheConnectUsers are the users association a may connect to group
// e as, sorted: user ids, or just * for any. None means none, and so does a
// grant that names users but not the group, or the group but no user.
func (f *File) ElastiCacheConnectUsers(a Association, e ElastiCache) []string {
	if a.ElastiCache == nil || len(e.IAMUsers) == 0 {
		return nil
	}
	group := false
	var users []string
	for _, s := range a.ElastiCache.Connect {
		arn, err := parseCacheARN(s)
		if err != nil || !arn.inRegion(f.Region) {
			continue
		}
		switch arn.Kind {
		case cacheKindGroup:
			group = group || arn.ID == "*" || arn.ID == e.ReplicationGroupID()
		case cacheKindUser:
			users = append(users, arn.ID)
		}
	}
	if !group || len(users) == 0 {
		return nil
	}
	if slices.Contains(users, "*") {
		return []string{"*"}
	}
	slices.Sort(users)
	return slices.Compact(users)
}

// validateIAMUsers checks a replication group's IAM users: ElastiCache
// offers IAM authentication with transit encryption on Valkey 7.2 and later
// and Redis OSS 7.0 and later. The stand-in's group also has the default
// user, on the authToken, so that a login that is not an IAM user's is
// refused unless it knows that.
func (e ElastiCache) validateIAMUsers(bad func(string, ...any)) {
	if len(e.IAMUsers) == 0 {
		return
	}
	if !e.TransitEncryptionEnabled {
		bad("iamUsers needs transitEncryptionEnabled, as in AWS")
	}
	if e.Engine == "redis" {
		if major, _, _ := strings.Cut(e.EngineVersion, "."); atoi(major) < 7 {
			bad("iamUsers needs redis 7.0 or later (or valkey), as in AWS")
		}
	}
	if !e.authTokenSet {
		bad("iamUsers needs an authToken, the password of the user group's default user")
	}
	seen := map[string]bool{}
	for _, u := range e.IAMUsers {
		switch {
		case !cacheUserID.MatchString(u.UserID):
			bad("iamUsers: userId %q must be 1 to 40 letters, digits or hyphens, starting with a letter", u.UserID)
		case strings.EqualFold(u.UserID, "default"):
			bad("iamUsers: the default user cannot use IAM, as in AWS")
		case seen[u.UserID]:
			bad("iamUsers: userId %q appears twice", u.UserID)
		}
		seen[u.UserID] = true
		if err := checkAccessString(u.Access()); err != nil {
			bad("iamUsers: %s: %v", u.UserID, err)
		}
	}
}

// checkAccessString refuses what ElastiCache's access strings do not allow,
// a password above all: an IAM user's password is the proxy's alone.
func checkAccessString(s string) error {
	if strings.ContainsAny(s, "\r\n") {
		return fmt.Errorf("the access string must be one line")
	}
	for _, rule := range strings.Fields(s) {
		switch {
		case strings.HasPrefix(rule, ">"), strings.HasPrefix(rule, "<"),
			strings.HasPrefix(rule, "#"), strings.HasPrefix(rule, "!"),
			rule == "nopass", rule == "resetpass", rule == "reset":
			return fmt.Errorf("access string rule %q sets a password, which an IAM user does not have", rule)
		}
	}
	return nil
}

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

// validateElastiCacheAccess checks the associations' elastiCache: grants
// against the replication groups they name.
func (f *File) validateElastiCacheAccess() []error {
	var errs []error
	iam := f.IAMCacheGroups()
	for _, a := range f.PodIdentity {
		if a.ElastiCache == nil {
			continue
		}
		if len(iam) == 0 {
			errs = append(errs, fmt.Errorf("podIdentity %s: grants elasticache:Connect but no elastiCache "+
				"replication group has iamUsers", a.Key()))
			continue
		}
		for _, s := range a.ElastiCache.Connect {
			arn, err := parseCacheARN(s)
			if err != nil {
				errs = append(errs, fmt.Errorf("podIdentity %s: %w", a.Key(), err))
				continue
			}
			if err := checkCacheResource(iam, arn); err != nil {
				errs = append(errs, fmt.Errorf("podIdentity %s: %q: %w", a.Key(), s, err))
			}
		}
	}
	return errs
}

// checkCacheResource refuses a replication group or user no IAM-enabled
// group has.
func checkCacheResource(iam []ElastiCache, arn cacheARN) error {
	if arn.ID == "*" {
		return nil
	}
	for _, e := range iam {
		if arn.Kind == cacheKindGroup && e.ReplicationGroupID() == arn.ID {
			return nil
		}
		if arn.Kind == cacheKindUser && slices.ContainsFunc(e.IAMUsers, func(u CacheUser) bool {
			return u.UserID == arn.ID
		}) {
			return nil
		}
	}
	return fmt.Errorf("no elastiCache replication group with iamUsers has %s %s", arn.Kind, arn.ID)
}
