// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"regexp"
	"strings"
)

// MSKServerless is an MSK Serverless cluster: aws_msk_serverless_cluster's
// arguments in camelCase, and the bootstrap name AWS assigned (as a
// provisioned cluster's broker names are given, never derived).
//
// It stands in as a provisioned cluster of three brokers (AsMSK), IAM only on
// 9098 behind localiam: three because Serverless fixes topics' replication
// factor at 3, and a client that asks for it must get it. The bootstrap name
// reaches any of them; each advertises a broker name of its own under the
// bootstrap's domain, b-<n>.<id>.c<N>.kafka-serverless.<region>.amazonaws.com.
type MSKServerless struct {
	ClusterName          string                            `json:"clusterName"`
	Bootstrap            string                            `json:"bootstrap"`
	VPCConfigs           []MSKVPCConfig                    `json:"vpcConfigs"`
	ClientAuthentication MSKServerlessClientAuthentication `json:"clientAuthentication"`
}

// MSKServerlessClientAuthentication is client_authentication: Serverless
// offers IAM only, and requires it.
type MSKServerlessClientAuthentication struct {
	Sasl struct {
		IAM struct {
			Enabled bool `json:"enabled"`
		} `json:"iam"`
	} `json:"sasl"`
}

// MSKVPCConfig is vpc_config.
type MSKVPCConfig struct {
	SubnetIDs        []string `json:"subnetIds"`
	SecurityGroupIDs []string `json:"securityGroupIds,omitempty"`
}

// serverlessBootstrap is the shape of a Serverless bootstrap name.
var serverlessBootstrap = regexp.MustCompile(
	`^boot-([a-z0-9]+)\.c[0-9]+\.kafka-serverless\.[a-z]{2}(-[a-z]+)+-[0-9]+\.amazonaws\.com$`,
)

// mskServerlessKafka is the Kafka a Serverless stand-in runs: Serverless
// names no version, and 3.9 still speaks to every client 4.x dropped.
const mskServerlessKafka = "3.9.x"

// mskServerlessBrokers is how many brokers a Serverless stand-in runs.
const mskServerlessBrokers = 3

// AsMSK is the provisioned cluster the Serverless cluster stands in as.
func (s MSKServerless) AsMSK(region string) MSK {
	_, domain, _ := strings.Cut(strings.ToLower(s.Bootstrap), "-")
	brokers := make([]string, mskServerlessBrokers)
	for i := range brokers {
		brokers[i] = fmt.Sprintf("b-%d.%s", i+1, domain)
	}
	m := MSK{
		ClusterName:          s.ClusterName,
		KafkaVersion:         mskServerlessKafka,
		Brokers:              brokers,
		ClientAuthentication: &MSKClientAuthentication{Sasl: &MSKSasl{IAM: true}},
		serverlessBootstrap:  strings.ToLower(s.Bootstrap),
	}
	m.defaults(noEnv) // a Serverless cluster has no SCRAM secrets to expand
	m.region = region
	return m
}

// ServerlessBootstrap is a Serverless cluster's bootstrap name, or "" for a
// provisioned cluster.
func (m MSK) ServerlessBootstrap() string { return m.serverlessBootstrap }

// AllMSK are the provisioned clusters and the Serverless ones as the
// provisioned clusters they stand in as: everything that runs, routes or
// grants an MSK cluster reads this, not MSK.
func (f *File) AllMSK() []MSK {
	out := make([]MSK, 0, len(f.MSK)+len(f.MSKServerless))
	out = append(out, f.MSK...)
	for _, s := range f.MSKServerless {
		out = append(out, s.AsMSK(f.Region))
	}
	return out
}

// validateMSKServerless reports every problem in the mskServerless: section,
// and a cluster name or object name a provisioned cluster has too.
func (f *File) validateMSKServerless() []error {
	var errs []error
	names, objs := map[string]bool{}, map[string]bool{}
	for _, m := range f.MSK {
		names[m.ClusterName], objs[m.Name()] = true, true
	}
	boots := map[string]bool{}
	for _, s := range f.MSKServerless {
		bad := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("mskServerless %s: "+format, append([]any{s.ClusterName}, a...)...))
		}
		if n := len(s.ClusterName); n < 1 || n > 64 {
			bad("clusterName must be 1 to 64 characters")
		}
		m := s.AsMSK(f.Region)
		switch {
		case names[s.ClusterName]:
			bad("clusterName is another MSK cluster's too")
		case objs[m.Name()]:
			bad("clusterName maps to %s, as another cluster's does", m.Name())
		}
		names[s.ClusterName], objs[m.Name()] = true, true
		b := strings.ToLower(s.Bootstrap)
		switch {
		case !serverlessBootstrap.MatchString(b):
			bad("bootstrap %q is not an MSK Serverless bootstrap name "+
				"(boot-<id>.c<n>.kafka-serverless.<region>.amazonaws.com)", s.Bootstrap)
		case !strings.Contains(b, ".kafka-serverless."+f.Region+"."):
			bad("bootstrap %s is not in the file's region, %s", s.Bootstrap, f.Region)
		case boots[b]:
			bad("bootstrap %s is another cluster's too", s.Bootstrap)
		}
		boots[b] = true
		if !s.ClientAuthentication.Sasl.IAM.Enabled {
			bad("clientAuthentication.sasl.iam.enabled must be true: MSK Serverless takes IAM clients only")
		}
		if len(s.VPCConfigs) == 0 {
			bad("vpcConfigs: MSK Serverless needs at least one VPC configuration")
		}
		for i, v := range s.VPCConfigs {
			if len(v.SubnetIDs) < 2 {
				bad("vpcConfigs[%d]: MSK Serverless needs subnets in at least two Availability Zones", i)
			}
		}
	}
	return errs
}
