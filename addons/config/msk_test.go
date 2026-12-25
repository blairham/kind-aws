// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

const (
	mskB1 = "b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com"
	mskB2 = "b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com"
	mskB3 = "b-3.orders.abc123.c2.kafka.us-east-1.amazonaws.com"
)

func mskFile(fields string) string {
	return "name: t\nmsk:\n  - clusterName: orders\n    kafkaVersion: \"3.9.x\"\n" + fields
}

const mskTwo = "    brokers: [" + mskB1 + ", " + mskB2 + "]\n"

func TestMSKDefaultsAndListeners(t *testing.T) {
	t.Setenv("MSK_APP_PASSWORD", "app-secret")
	f, err := load(t, mskFile(`    brokers:
      - B-1.Orders.abc123.c2.kafka.us-east-1.amazonaws.com
      - b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com
    clientAuthentication:
      sasl: {scram: true}
    scramSecrets:
      - {username: app, password: "${MSK_APP_PASSWORD}"}
`))
	if err != nil {
		t.Fatal(err)
	}
	m := f.MSK[0]
	if m.Brokers[0] != mskB1 {
		t.Errorf("broker names are lowercased: %s", m.Brokers[0])
	}
	if m.ClientBroker() != ClientBrokerTLS || m.NumberOfBrokerNodes != 2 || m.Zones() != 2 {
		t.Errorf("defaults: clientBroker %s brokers %d zones %d", m.ClientBroker(), m.NumberOfBrokerNodes, m.Zones())
	}
	if m.ScramSecrets[0].Password != "app-secret" {
		t.Errorf("password %q was not expanded", m.ScramSecrets[0].Password)
	}
	// SCRAM only: TLS clientBroker opens 9096 and nothing else, as MSK does.
	if m.PlaintextListener() || m.TLSListener() || !m.ScramListener() {
		t.Errorf("listeners: 9092 %v 9094 %v 9096 %v", m.PlaintextListener(), m.TLSListener(), m.ScramListener())
	}
	if m.Image() != "apache/kafka:3.9.2" || m.Name() != "msk-orders" || m.BrokerServiceName(1) != "msk-orders-b-2" {
		t.Errorf("image %s name %s %s", m.Image(), m.Name(), m.BrokerServiceName(1))
	}
	if id := m.KafkaClusterID(); len(id) != 22 || id != m.KafkaClusterID() {
		t.Errorf("cluster id %q", id)
	}
	if !f.NeedsCA() {
		t.Error("a TLS listener needs the kind-aws CA")
	}
	if err := f.ValidateSecrets(); err != nil {
		t.Error(err)
	}
}

// Which listeners open follows clientBroker and clientAuthentication.
func TestMSKListeners(t *testing.T) {
	for fields, want := range map[string][3]bool{
		"": {false, true, false},
		"    encryptionInfo: {encryptionInTransit: {clientBroker: PLAINTEXT}}\n": {true, false, false},
		"    encryptionInfo: {encryptionInTransit: {clientBroker: TLS_PLAINTEXT}}\n" +
			"    clientAuthentication: {unauthenticated: true, sasl: {scram: true}}\n": {true, true, true},
	} {
		f, err := load(t, mskFile(mskTwo+fields))
		if err != nil {
			t.Fatalf("%s: %v", fields, err)
		}
		m := f.MSK[0]
		if got := [3]bool{m.PlaintextListener(), m.TLSListener(), m.ScramListener()}; got != want {
			t.Errorf("%q: 9092/9094/9096 = %v, want %v", fields, got, want)
		}
	}
	f, err := load(t, mskFile(mskTwo+"    encryptionInfo: {encryptionInTransit: {clientBroker: PLAINTEXT}}\n"))
	if err != nil || f.NeedsCA() {
		t.Errorf("plaintext only needs no CA: %v", err)
	}
}

// MSK's CreateCluster rules are kind-aws's.
func TestMSKValidation(t *testing.T) {
	tlsPlain := "    encryptionInfo: {encryptionInTransit: {clientBroker: TLS_PLAINTEXT}}\n"
	plain := "    encryptionInfo: {encryptionInTransit: {clientBroker: PLAINTEXT}}\n"
	scram := "    clientAuthentication: {sasl: {scram: true}}\n"
	for fields, want := range map[string]string{
		"    brokers: [" + mskB1 + "]\n": "1 brokers: MSK needs",
		"    brokers: [" + mskB1 + ", " + mskB2 + ", " + mskB3 + ", b-4.orders.abc123.c2.kafka.us-east-1.amazonaws.com, " +
			"b-5.orders.abc123.c2.kafka.us-east-1.amazonaws.com]\n": "5 brokers",
		mskTwo + "    brokerNodeGroupInfo: {clientSubnets: [a, b, c]}\n":                    "2 brokers cannot be spread evenly over 3",
		mskTwo + "    brokerNodeGroupInfo: {clientSubnets: [a, b, c, d]}\n":                 "two or three subnets",
		mskTwo + "    numberOfBrokerNodes: 3\n":                                             "numberOfBrokerNodes is 3 but 2",
		"    brokers: [" + mskB2 + ", " + mskB1 + "]\n":                                     "list the brokers in order",
		"    brokers: [" + mskB1 + ", b-2.other.abc123.c2.kafka.us-east-1.amazonaws.com]\n": "share one domain",
		"    brokers: [kafka-1.example.com, kafka-2.example.com]\n":                         "is not an MSK broker name",
		mskTwo + plain + scram:    "SASL needs clientBroker TLS or TLS_PLAINTEXT",
		mskTwo + tlsPlain + scram: "TLS_PLAINTEXT needs unauthenticated",
		mskTwo + "    encryptionInfo: {encryptionInTransit: {inCluster: false}}\n" + scram:                                               "inCluster",
		mskTwo + "    encryptionInfo: {encryptionInTransit: {clientBroker: SSL}}\n":                                                      "must be TLS, TLS_PLAINTEXT or PLAINTEXT",
		mskTwo + "    clientAuthentication: {unauthenticated: false}\n":                                                                  "enables no method",
		mskTwo + "    encryptionInfo: {encryptionInTransit: {clientBroker: PLAINTEXT}}\n    clientAuthentication: {sasl: {iam: true}}\n": "SCRAM and IAM run over TLS",
		mskTwo + "    clientAuthentication: {tls: {certificateAuthorityArns: [arn]}}\n":                                                  "not an AWS Private CA ARN",
		mskTwo + "    scramSecrets: [{username: app, password: x}]\n":                                                                    "need clientAuthentication.sasl.scram",
		mskTwo + scram + "    scramSecrets: [{username: 'a b', password: x}]\n":                                                          `username "a b"`,
		mskTwo + scram + "    scramSecrets: [{username: app, password: 'a,b'}]\n":                                                        "password must not contain",
		mskTwo + "    configurationInfo: {serverProperties: \"listeners=PLAINTEXT://:1\"}\n":                                             "listeners is set by MSK",
		mskTwo + "    configurationInfo: {serverProperties: \"ssl.client.auth=required\"}\n":                                             "ssl.client.auth is set by MSK",
		mskTwo + "    configurationInfo: {serverProperties: \"not a property\"}\n":                                                       "want key=value",
	} {
		_, err := load(t, mskFile(fields))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", fields, err, want)
		}
	}
	for version, want := range map[string]string{
		"3.7.x.kraft": "end of support on 2026-09-01",
		"3.6.0":       "end of support on 2026-06-01",
		"4.0.x":       `MSK does not offer kafkaVersion "4.0.x"`,
		"3.8.1":       `MSK does not offer kafkaVersion "3.8.1"`,
	} {
		_, err := load(t, "name: t\nmsk:\n  - clusterName: orders\n    kafkaVersion: \""+version+"\"\n"+mskTwo)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", version, err, want)
		}
	}
	twice := "name: t\nmsk:\n  - {clusterName: orders, kafkaVersion: 3.9.x, brokers: [" + mskB1 + ", " + mskB2 + "]}\n" +
		"  - {clusterName: orders, kafkaVersion: 3.9.x, brokers: [" + mskB1 + ", " + mskB2 + "]}\n"
	if _, err := load(t, twice); err == nil || !strings.Contains(err.Error(), "appears twice") ||
		!strings.Contains(err.Error(), "another broker's name") {
		t.Errorf("a cluster twice: %v", err)
	}
	for _, good := range []string{
		"    brokers: [" + mskB1 + ", " + mskB2 + ", " + mskB3 + "]\n",
		mskTwo + "    brokerNodeGroupInfo: {clientSubnets: [a, b]}\n",
		mskTwo + tlsPlain + "    clientAuthentication: {unauthenticated: true, sasl: {scram: true}}\n",
		mskTwo + plain,
		mskTwo + "    configurationInfo:\n      serverProperties: |\n        # comment\n        auto.create.topics.enable=true\n\n",
	} {
		if _, err := load(t, mskFile(good)); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
}

func TestMSKUnsetPassword(t *testing.T) {
	t.Setenv("UNSET_MSK_PASSWORD", "")
	f, err := load(t, mskFile(mskTwo+"    clientAuthentication: {sasl: {scram: true}}\n"+
		"    scramSecrets: [{username: app, password: \"${UNSET_MSK_PASSWORD}\"}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ValidateSecrets(); err == nil || !strings.Contains(err.Error(), "is its environment variable set") {
		t.Errorf("ValidateSecrets() = %v", err)
	}
}

// Object names stay valid Kubernetes names for any MSK cluster name.
func TestMSKName(t *testing.T) {
	for name, want := range map[string]string{
		"Orders":                "msk-orders",
		"my_cluster":            "msk-my-cluster-",
		strings.Repeat("a", 64): "msk-" + strings.Repeat("a", 30) + "-",
		"___":                   "msk-",
	} {
		got := MSK{ClusterName: name}.Name()
		if !strings.HasPrefix(got, want) || len(got) > 45 || !dnsLabel.MatchString(got) {
			t.Errorf("Name(%q) = %q, want a DNS label starting %q", name, got, want)
		}
	}
	if (MSK{ClusterName: "my_cluster"}).Name() == (MSK{ClusterName: "my.cluster"}).Name() {
		t.Error("different cluster names share a name")
	}
}
