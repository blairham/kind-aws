// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"reflect"
	"strings"
	"testing"
)

const kafkaARN = "arn:aws:kafka:us-east-1:111122223333:"

// mskIAMFile is cluster orders with IAM access control, and an association
// with the given msk: statements (YAML, indented under statements:).
func mskIAMFile(statements string) string {
	b := "name: t\nregion: us-east-1\nmsk:\n  - clusterName: orders\n    kafkaVersion: \"3.9.x\"\n" +
		"    brokers: [b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com, " +
		"b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com]\n" +
		"    clientAuthentication: {sasl: {iam: true}}\n" +
		"podIdentity:\n  - namespace: app\n    serviceAccount: api\n    roleArn: arn:aws:iam::111122223333:role/api\n"
	if statements != "" {
		b += "    msk:\n      statements:\n" + statements
	}
	return b
}

func stmt(actions, resources string) string {
	return "        - actions: [" + actions + "]\n          resources: [" + resources + "]\n"
}

// Each kafka-cluster action becomes the localiam grant it falls under, on
// the resources of its kind in this cluster only.
func TestMSKPermissions(t *testing.T) {
	t.Parallel()
	type permCase struct {
		want       map[string]any
		name       string
		statements string
	}
	for _, tc := range []permCase{
		{
			name: "connect, read and write",
			statements: stmt("kafka-cluster:Connect", kafkaARN+"cluster/orders/*") +
				stmt("kafka-cluster:DescribeTopic, kafka-cluster:ReadData", kafkaARN+"topic/orders/*/requests") +
				stmt("kafka-cluster:WriteData", kafkaARN+"topic/orders/*/events-*") +
				stmt("kafka-cluster:AlterGroup, kafka-cluster:DescribeGroup", kafkaARN+"group/orders/*/api-*"),
			want: map[string]any{
				"cluster": true, "readTopics": []string{"requests"}, "writeTopics": []string{"events-*"},
				"groups": []string{"api-*"},
			},
		},
		{
			name: "read only",
			statements: stmt("kafka-cluster:Connect", kafkaARN+"cluster/orders/abc-1") +
				stmt("kafka-cluster:ReadData", kafkaARN+"topic/orders/*/*"),
			want: map[string]any{"cluster": true, "readTopics": []string{"*"}},
		},
		{
			name:       "kafka-cluster:* on the cluster's topics only",
			statements: stmt("kafka-cluster:*", kafkaARN+"topic/orders/*/t"),
			want: map[string]any{
				"cluster": false, "readTopics": []string{"t"}, "writeTopics": []string{"t"}, "adminTopics": []string{"t"},
			},
		},
		{
			name: "admin and transactions",
			statements: stmt("kafka-cluster:Connect, kafka-cluster:CreateTopic",
				kafkaARN+"cluster/orders/*, "+kafkaARN+"topic/orders/*/scratch-*") +
				stmt("kafka-cluster:*TransactionalId", kafkaARN+"transactional-id/orders/*/api-txn"),
			want: map[string]any{"cluster": true, "adminTopics": []string{"scratch-*"}, "transactionalIds": []string{"api-txn"}},
		},
		{name: "another cluster", statements: stmt("kafka-cluster:Connect", kafkaARN+"cluster/billing/*")},
		{
			name:       "another region",
			statements: stmt("kafka-cluster:Connect", "arn:aws:kafka:eu-west-1:111122223333:cluster/orders/*"),
		},
		{
			name:       "a write on the cluster ARN grants no topic",
			statements: stmt("kafka-cluster:WriteData", kafkaARN+"cluster/orders/*"),
		},
	} {
		f, err := load(t, mskIAMFile(tc.statements))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := f.MSKPermissions(f.PodIdentity[0], f.MSK[0]); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %v\nwant %v", tc.name, got, tc.want)
		}
	}
}

func TestMSKGrantsAreChecked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, yml, want string }{
		{"not a kafka-cluster action", mskIAMFile(stmt("s3:GetObject", kafkaARN+"cluster/orders/*")), "not a kafka-cluster action"},
		{"not a kafka resource", mskIAMFile(stmt("kafka-cluster:Connect", "arn:aws:s3:::b")), "not a kafka-cluster resource"},
		{
			"a topic ARN without a topic", mskIAMFile(stmt("kafka-cluster:ReadData", kafkaARN+"topic/orders/*")),
			"not a kafka-cluster resource",
		},
		{
			"a wildcard inside a name", mskIAMFile(stmt("kafka-cluster:ReadData", kafkaARN+"topic/orders/*/a*b")),
			"wildcard must end",
		},
		{"no resources", mskIAMFile("        - actions: [kafka-cluster:Connect]\n"), "needs actions and resources"},
		{"no cluster with IAM", strings.Replace(mskIAMFile(stmt("kafka-cluster:Connect", kafkaARN+"cluster/orders/*")),
			"{sasl: {iam: true}}", "{unauthenticated: true}", 1), "no msk cluster has clientAuthentication.sasl.iam"},
	} {
		if _, err := load(t, tc.yml); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

// IAM alone opens 9098, which is then the bootstrap string's port.
func TestAnIAMOnlyClusterBootstrapsOnTheIAMPort(t *testing.T) {
	t.Parallel()
	f, err := load(t, mskIAMFile(""))
	if err != nil {
		t.Fatal(err)
	}
	m := f.MSK[0]
	if !m.IAMListener() || !m.UsesTLS() || m.ScramListener() || m.TLSListener() {
		t.Errorf(
			"listeners: iam %v tls %v scram %v 9094 %v",
			m.IAMListener(),
			m.UsesTLS(),
			m.ScramListener(),
			m.TLSListener(),
		)
	}
	if b := m.Bootstrap(); !strings.Contains(b, ":9098") || strings.Contains(b, ":9096") {
		t.Errorf("bootstrap %q", b)
	}
}
