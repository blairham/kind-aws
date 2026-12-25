// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import "github.com/kindstack-io/kind-aws/addons/config"

// SecretRef names a Secret in an instance's namespace and the keys of it
// that hold a credential: a reference, never the value.
type SecretRef struct {
	Name string
	Keys []string
}

// RDSCredentials is where an RDS stand-in keeps its master password.
func RDSCredentials(r config.RDS) SecretRef {
	key := rootPasswordKey
	if r.Engine == config.EnginePostgres {
		key = pgPasswordKey
	}
	return SecretRef{Name: r.ServiceName(), Keys: []string{key}}
}

// ElastiCacheCredentials is where a replication group keeps its AUTH token,
// when it has one.
func ElastiCacheCredentials(e config.ElastiCache) (SecretRef, bool) {
	return SecretRef{Name: e.ServiceName(), Keys: []string{cacheTokenKey}}, e.AuthToken != ""
}

// MSKCredentials is where an MSK cluster keeps its SASL/SCRAM users, when it
// has SCRAM.
func MSKCredentials(m config.MSK) (SecretRef, bool) {
	return SecretRef{Name: m.Name(), Keys: []string{mskVolUsers}}, m.Scram()
}

// InstanceCA is the CA a services instance's certificates chain to.
func InstanceCA() SecretRef { return SecretRef{Name: CASecret, Keys: []string{"ca.crt"}} }
