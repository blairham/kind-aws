// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kindstack-io/kind-aws/addons/config"
)

var testBrokers = []string{
	"b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com",
	"b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com",
	"b-3.orders.abc123.c2.kafka.us-east-1.amazonaws.com",
}

// testMSK is SCRAM only over TLS: MSK opens 9096 and nothing else.
func testMSK() config.MSK {
	return config.MSK{
		ClusterName:  "orders",
		KafkaVersion: "4.1.x.kraft",
		Brokers:      testBrokers,
		EncryptionInfo: config.MSKEncryptionInfo{
			EncryptionInTransit: config.MSKEncryptionInTransit{ClientBroker: config.ClientBrokerTLS},
		},
		ClientAuthentication: &config.MSKClientAuthentication{Sasl: &config.MSKSasl{Scram: true}},
		ScramSecrets:         []config.MSKScramSecret{{Username: "app", Password: "app-secret"}},
		ConfigurationInfo:    &config.MSKConfigurationInfo{ServerProperties: "min.insync.replicas=1\n"},
	}
}

func props(s string) map[string]string {
	out := map[string]string{}
	for l := range strings.SplitSeq(s, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(l, "#") {
			out[k] = v // the last of a repeated key wins, as in Kafka
		}
	}
	return out
}

// Each broker advertises its AWS name on every client listener MSK opens,
// and only those; the first three are the KRaft quorum.
func TestMSKProperties(t *testing.T) {
	m := testMSK()
	v := props(mskProperties(DefaultInstance(), m, true))
	b := props(mskProperties(DefaultInstance(), m, false))
	if v["process.roles"] != "broker,controller" || b["process.roles"] != "broker" {
		t.Errorf("roles: voter %q broker %q", v["process.roles"], b["process.roles"])
	}
	if strings.Contains(b["listeners"], "CONTROLLER") || !strings.Contains(v["listeners"], "CONTROLLER://:19093") {
		t.Errorf("controller listener: voter %q broker %q", v["listeners"], b["listeners"])
	}
	if got := v["advertised.listeners"]; got != "INTERNAL://@POD@.msk-orders.kind-aws.svc.cluster.local:19092,"+
		"CLIENT_SASL_SCRAM://@HOST@:9096" {
		t.Errorf("advertised.listeners = %q", got)
	}
	if got := v["controller.quorum.voters"]; strings.Count(got, "@") != 3 ||
		!strings.HasPrefix(got, "1@msk-orders-0.msk-orders.kind-aws.svc.cluster.local:19093,") {
		t.Errorf("controller.quorum.voters = %q", got)
	}
	if v["sasl.enabled.mechanisms"] != "SCRAM-SHA-512" || v["ssl.keystore.type"] != "PKCS12" {
		t.Errorf("SCRAM over TLS: %q %q", v["sasl.enabled.mechanisms"], v["ssl.keystore.type"])
	}
	// MSK's defaults for three zones, then configurationInfo's, which wins.
	if v["default.replication.factor"] != "3" || v["auto.create.topics.enable"] != "false" ||
		v["min.insync.replicas"] != "1" {
		t.Errorf("defaults: rf %q auto-create %q min.isr %q", v["default.replication.factor"],
			v["auto.create.topics.enable"], v["min.insync.replicas"])
	}
	m.Brokers = testBrokers[:2]
	m.ConfigurationInfo = nil
	if got := props(
		mskProperties(DefaultInstance(), m, true),
	); got["default.replication.factor"] != "2" ||
		got["min.insync.replicas"] != "1" ||
		got["offsets.topic.replication.factor"] != "2" {
		t.Errorf("two zones: %v", got)
	}
}

// One Service per broker, for its AWS name, exposes exactly MSK's open
// ports; a plaintext listener appears only when clientBroker allows it.
func TestMSKObjects(t *testing.T) {
	for _, tc := range []struct {
		edit  func(*config.MSK)
		ports []int32
		cert  bool
	}{
		{func(*config.MSK) {}, []int32{9096}, true},
		{func(m *config.MSK) {
			m.EncryptionInfo.EncryptionInTransit.ClientBroker = config.ClientBrokerTLSPlaintext
			m.ClientAuthentication.Unauthenticated = true
		}, []int32{9092, 9094, 9096}, true},
		{func(m *config.MSK) {
			m.EncryptionInfo.EncryptionInTransit.ClientBroker = config.ClientBrokerPlaintext
			m.ClientAuthentication = nil
			m.ScramSecrets = nil
		}, []int32{9092}, false},
	} {
		m := testMSK()
		tc.edit(&m)
		svcs := map[string]*corev1.Service{}
		var sts *appsv1.StatefulSet
		var cert *unstructured.Unstructured
		for _, obj := range mskObjects(DefaultInstance(), m, "7") {
			switch o := obj.(type) {
			case *corev1.Service:
				svcs[o.Name] = o
			case *appsv1.StatefulSet:
				sts = o
			case *unstructured.Unstructured:
				cert = o
			}
		}
		if len(svcs) != 4 || sts == nil || *sts.Spec.Replicas != 3 || (cert != nil) != tc.cert {
			t.Fatalf("%v: %d services, statefulset %v, certificate %v", tc.ports, len(svcs), sts != nil, cert != nil)
		}
		b2 := svcs["msk-orders-b-2"]
		if b2.Spec.Selector["statefulset.kubernetes.io/pod-name"] != "msk-orders-1" {
			t.Errorf("b-2 selects %v", b2.Spec.Selector)
		}
		ports := make([]int32, 0, len(b2.Spec.Ports))
		for _, p := range b2.Spec.Ports {
			ports = append(ports, p.Port)
		}
		if !slices.Equal(ports, tc.ports) {
			t.Errorf("b-2 ports %v, want %v", ports, tc.ports)
		}
		if a := sts.Spec.Template.Annotations; a["kind-aws/users-version"] != "7" ||
			strings.Contains(a["kind-aws/config-sha256"]+a["kind-aws/users-version"], "app-secret") {
			t.Errorf("a users change must roll the brokers without the passwords in the pod: %v", a)
		}
		if sts.Spec.PodManagementPolicy != appsv1.ParallelPodManagement {
			t.Error("the brokers must start together to elect a controller")
		}
		if sc := sts.Spec.Template.Spec.SecurityContext; sc == nil || sc.FSGroup == nil || *sc.FSGroup != 1000 {
			t.Errorf("the brokers (uid 1000) cannot write a root-owned volume (EBS) without its group: %+v", sc)
		}
	}
}

// The certificate covers the brokers' domain, as AWS's wildcard does, and
// comes as the PKCS#12 keystore Kafka reads.
func TestMSKCertificate(t *testing.T) {
	c := mskCertificate(DefaultInstance(), testMSK())
	names, _, _ := unstructured.NestedStringSlice(c.Object, "spec", "dnsNames")
	if names[0] != "*.orders.abc123.c2.kafka.us-east-1.amazonaws.com" || !slices.Contains(names, testBrokers[2]) {
		t.Errorf("dnsNames %v", names)
	}
	if create, _, _ := unstructured.NestedBool(c.Object, "spec", "keystores", "pkcs12", "create"); !create {
		t.Error("no PKCS#12 keystore")
	}
}

// Every broker's AWS name joins the one CoreDNS block, after RDS's and
// ElastiCache's.
func TestMSKEndpoints(t *testing.T) {
	f := &config.File{MSK: []config.MSK{testMSK()}}
	eps := dataEndpoints(f)
	if len(eps) != 3 || eps[2] != (endpoint{Name: testBrokers[2], Service: "msk-orders-b-3"}) {
		t.Errorf("endpoints %v", eps)
	}
	if got := mskSecret(DefaultInstance(), testMSK(), nil).StringData["users"]; got != "app app-secret\n" {
		t.Errorf("users file %q", got)
	}
}

// Each broker's rack comes from MSK_RACKS, round the zones.
func TestMSKRack(t *testing.T) {
	t.Parallel()
	if p := props(mskProperties(DefaultInstance(), testMSK(), false)); p["broker.rack"] != "@RACK@" {
		t.Errorf("broker.rack %q", p["broker.rack"])
	}
	if !strings.Contains(mskStart, `rack=${racks[$((ord % ${#racks[@]}))]}`) ||
		!strings.Contains(mskStart, `-e "s/@RACK@/$rack/g"`) {
		t.Error("start.sh does not fill in the rack")
	}
}

// An installed cluster's shape comes from its StatefulSet; one installed
// before the zones were recorded counts them from its brokers.
func TestInstalledMSK(t *testing.T) {
	t.Parallel()
	sts := func(n int32, env ...corev1.EnvVar) *appsv1.StatefulSet {
		s := &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: &n}}
		s.Spec.Template.Spec.Containers = []corev1.Container{{Name: "kafka", Env: env}}
		return s
	}
	for _, tc := range []struct {
		sts                    *appsv1.StatefulSet
		brokers, voters, zones int
	}{
		{sts(6, corev1.EnvVar{Name: "MSK_VOTERS", Value: "2"}, corev1.EnvVar{Name: "MSK_RACKS", Value: "a,b"}), 6, 2, 2},
		{sts(6), 6, 3, 3},
		{sts(4, corev1.EnvVar{Name: "MSK_VOTERS", Value: "3"}), 4, 3, 2},
	} {
		if b, v, z := installedMSK(tc.sts); b != tc.brokers || v != tc.voters || z != tc.zones {
			t.Errorf("%v: %d %d %d, want %d %d %d", tc.sts.Spec.Template.Spec.Containers[0].Env, b, v, z,
				tc.brokers, tc.voters, tc.zones)
		}
	}
}
