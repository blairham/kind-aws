// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"strings"
	"testing"
)

const slBoot = "boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com"

func slFile(fields string) string {
	return "name: t\nmskServerless:\n  - clusterName: events\n" + fields
}

const slGood = "    bootstrap: " + slBoot + "\n    vpcConfigs: [{subnetIds: [a, b]}]\n" +
	"    clientAuthentication: {sasl: {iam: {enabled: true}}}\n"

// A Serverless cluster stands in as three IAM-only brokers under its
// bootstrap's domain, and is every MSK consumer's through AllMSK.
func TestMSKServerless(t *testing.T) {
	t.Parallel()
	f, err := load(t, slFile(slGood))
	if err != nil {
		t.Fatal(err)
	}
	all := f.AllMSK()
	if len(all) != 1 {
		t.Fatalf("AllMSK %d clusters", len(all))
	}
	m := all[0]
	want := []string{
		"b-1.x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com",
		"b-2.x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com",
		"b-3.x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com",
	}
	if !slices.Equal(m.Brokers, want) || !m.IAMListener() || m.ScramListener() || m.TLSListener() ||
		m.PlaintextListener() || m.ServerlessBootstrap() != slBoot || m.Bootstrap() != slBoot+":9098" ||
		len(m.validate()) != 0 || m.Racks()[0] != "use1-az1" || !f.HasServices() || !f.ServicesNeedCA() {
		t.Errorf("as MSK: %+v, bootstrap %s, errors %v", m, m.Bootstrap(), m.validate())
	}
	if len(f.IAMMSKClusters()) != 1 {
		t.Error("the Serverless cluster is not an IAM cluster")
	}
}

func TestMSKServerlessIsChecked(t *testing.T) {
	t.Parallel()
	vpc := "    vpcConfigs: [{subnetIds: [a, b]}]\n"
	iam := "    clientAuthentication: {sasl: {iam: {enabled: true}}}\n"
	for fields, want := range map[string]string{
		"    bootstrap: b-1.x.c2.kafka.us-east-1.amazonaws.com\n" + vpc + iam:                    "not an MSK Serverless bootstrap name",
		"    bootstrap: boot-x7k2m9qa.c2.kafka-serverless.eu-west-1.amazonaws.com\n" + vpc + iam: "not in the file's region",
		"    bootstrap: " + slBoot + "\n" + vpc:                                                  "iam.enabled must be true",
		"    bootstrap: " + slBoot + "\n" + iam:                                                  "needs at least one VPC",
		"    bootstrap: " + slBoot + "\n    vpcConfigs: [{subnetIds: [a]}]\n" + iam:              "at least two Availability Zones",
		slGood + "  - clusterName: events\n" + slGood:                                            "another MSK cluster's too",
		slGood + "  - clusterName: other\n" + slGood:                                             "another cluster's too",
	} {
		_, err := load(t, slFile(fields))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", fields, err, want)
		}
	}
	// A provisioned cluster of the same name.
	_, err := load(t, mskFile(mskTwo)+"mskServerless:\n  - clusterName: orders\n"+slGood)
	if err == nil || !strings.Contains(err.Error(), "another MSK cluster's too") {
		t.Errorf("same name as a provisioned cluster: %v", err)
	}
}
