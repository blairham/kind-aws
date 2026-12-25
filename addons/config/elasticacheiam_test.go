// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"strings"
	"testing"
)

const (
	cacheGroupARN = "arn:aws:elasticache:us-east-1:111122223333:replicationgroup:my-redis"
	cacheUserARN  = "arn:aws:elasticache:us-east-1:111122223333:user:"
	// cacheTokenLine is a sample authToken, not a credential.
	cacheTokenLine = "    authToken: tok-1234567890abcdef\n" // gitleaks:allow
)

// cacheIAMFile is a group with IAM users app-user and batch, and an
// association granting connect on the given resources.
func cacheIAMFile(group string, connect ...string) string {
	b := "name: t\nelastiCache:\n  - primaryEndpoint: master.my-redis.abc123.use1.cache.amazonaws.com\n" +
		"    engine: " + group + "\n    transitEncryptionEnabled: true\n" + cacheTokenLine +
		"    iamUsers:\n      - userId: app-user\n      - userId: batch\n        accessString: \"on ~batch:* +@read\"\n" +
		"podIdentity:\n  - namespace: app\n    serviceAccount: api\n    roleArn: arn:aws:iam::111122223333:role/api\n"
	if len(connect) > 0 {
		b += "    elastiCache:\n      connect:\n"
		for _, c := range connect {
			b += "        - " + c + "\n"
		}
	}
	return b
}

// A grant needs the replication group and a user, as IAM's
// elasticache:Connect does; * in either is any.
func TestElastiCacheConnectUsers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		connect []string
		want    []string
	}{
		{"group and user", []string{cacheGroupARN, cacheUserARN + "app-user"}, []string{"app-user"}},
		{
			"group and two users",
			[]string{cacheGroupARN, cacheUserARN + "batch", cacheUserARN + "app-user"},
			[]string{"app-user", "batch"},
		},
		{"any user", []string{cacheGroupARN, cacheUserARN + "*"}, []string{"*"}},
		{
			"any group",
			[]string{strings.Replace(cacheGroupARN, "my-redis", "*", 1), cacheUserARN + "batch"},
			[]string{"batch"},
		},
		{"user without the group", []string{cacheUserARN + "app-user"}, nil},
		{"group without a user", []string{cacheGroupARN}, nil},
		{"another region", []string{
			strings.Replace(cacheGroupARN, "us-east-1", "eu-west-1", 1),
			strings.Replace(cacheUserARN, "us-east-1", "eu-west-1", 1) + "app-user",
		}, nil},
	} {
		f, err := load(t, "region: us-east-1\n"+cacheIAMFile("valkey\n    engineVersion: \"8.0\"", tc.connect...))
		if err != nil {
			// Each is valid: a grant that names nothing here grants nothing.
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := f.ElastiCacheConnectUsers(f.PodIdentity[0], f.ElastiCache[0])
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestElastiCacheIAMUsersAreChecked(t *testing.T) {
	t.Parallel()
	valkey := "valkey\n    engineVersion: \"8.0\""
	for _, tc := range []struct {
		name, yml, want string
	}{
		{"redis 6.2", cacheIAMFile("redis\n    engineVersion: \"6.2\""), "redis 7.0 or later"},
		{
			"no transit encryption", strings.Replace(cacheIAMFile(valkey),
				"    transitEncryptionEnabled: true\n"+cacheTokenLine, "", 1),
			"needs transitEncryptionEnabled",
		},
		{
			"no authToken", strings.Replace(cacheIAMFile(valkey), cacheTokenLine, "", 1),
			"needs an authToken",
		},
		{
			"the default user", strings.Replace(cacheIAMFile(valkey), "userId: batch", "userId: default", 1),
			"default user cannot use IAM",
		},
		{
			"a user twice", strings.Replace(cacheIAMFile(valkey), "userId: batch", "userId: app-user", 1),
			"appears twice",
		},
		{
			"a password in the access string", strings.Replace(cacheIAMFile(valkey), "+@read", "+@read >secret", 1),
			"sets a password",
		},
		{"nopass", strings.Replace(cacheIAMFile(valkey), "+@read", "nopass", 1), "sets a password"},
		{
			"a user no group has", cacheIAMFile(valkey, cacheGroupARN, cacheUserARN+"nobody"),
			"no elastiCache replication group with iamUsers has user nobody",
		},
		{"a partial wildcard", cacheIAMFile(valkey, cacheGroupARN, cacheUserARN+"app-*"), "whole id"},
		{
			"not an elasticache ARN", cacheIAMFile(valkey, "arn:aws:rds:us-east-1:111122223333:db:x"),
			"not an elasticache:Connect",
		},
	} {
		_, err := load(t, tc.yml)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if _, err := load(t, cacheIAMFile(valkey, cacheGroupARN, cacheUserARN+"app-user")); err != nil {
		t.Errorf("a valid file (the control): %v", err)
	}
}

// A grant with no group with IAM users is refused, as an rds: grant with no
// IAM instance is.
func TestAnElastiCacheGrantNeedsIAMUsers(t *testing.T) {
	t.Parallel()
	yml := strings.Replace(
		cacheIAMFile("valkey\n    engineVersion: \"8.0\"", cacheGroupARN, cacheUserARN+"app-user"),
		"    iamUsers:\n      - userId: app-user\n      - userId: batch\n        accessString: \"on ~batch:* +@read\"\n",
		"", 1,
	)
	if _, err := load(
		t,
		yml,
	); err == nil ||
		!strings.Contains(err.Error(), "no elastiCache replication group has iamUsers") {
		t.Errorf("got %v", err)
	}
}
