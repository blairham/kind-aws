// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// The brokers authorize with ACLs, and log in to each other, and localiam to
// them, as super users over SASL/PLAIN.
func TestMSKAuthorizer(t *testing.T) {
	t.Parallel()
	p := props(mskProperties(DefaultInstance(), testMSK(), true))
	jaas := `username="kind-aws-broker" password="@BROKER_PASSWORD@" user_kind-aws-broker="@BROKER_PASSWORD@";`
	if p["authorizer.class.name"] != mskAuthorizer ||
		p["super.users"] != "User:kind-aws-broker;User:kind-aws-iam" ||
		p["allow.everyone.if.no.acl.found"] != "true" ||
		!strings.Contains(p["listener.security.protocol.map"], "INTERNAL:SASL_PLAINTEXT,CONTROLLER:SASL_PLAINTEXT") ||
		p["sasl.mechanism.inter.broker.protocol"] != "PLAIN" || p["sasl.mechanism.controller.protocol"] != "PLAIN" ||
		p["listener.name.internal.sasl.enabled.mechanisms"] != "PLAIN" ||
		p["listener.name.controller.sasl.enabled.mechanisms"] != "PLAIN" ||
		!strings.HasSuffix(p["listener.name.internal.plain.sasl.jaas.config"], jaas) ||
		!strings.HasSuffix(p["listener.name.controller.plain.sasl.jaas.config"], jaas) {
		t.Errorf("properties: %v", p)
	}
	if _, ok := p["listener.name.client_iam.plain.sasl.jaas.config"]; ok {
		t.Error("a cluster without IAM has an IAM user")
	}
	_, m := mskIAMTestFile()
	p = props(mskProperties(DefaultInstance(), m, true))
	if !strings.HasSuffix(p["listener.name.client_iam.plain.sasl.jaas.config"], `user_kind-aws-iam="@IAM_PASSWORD@";`) ||
		p["listener.name.client_iam.sasl.enabled.mechanisms"] != "PLAIN" {
		t.Errorf("IAM listener: %v", p)
	}
	c := mskProxyContainer(DefaultInstance(), m)
	if !slices.Contains(c.Args, "-kafka-backend-user=kind-aws-iam") || len(c.Env) != 1 ||
		c.Env[0].Name != "LOCALIAM_KAFKA_BACKEND_PASSWORD" || c.Env[0].ValueFrom.SecretKeyRef.Key != mskIAMPWKey ||
		c.Env[0].ValueFrom.SecretKeyRef.Name != m.Name() {
		t.Errorf("proxy: %v %v", c.Args, c.Env)
	}
}

// The passwords live in the cluster's Secret, beside the SCRAM users, which
// the entrypoint reads; it fills them in and writes the admin config.
func TestMSKPasswordsAreTheEntrypoints(t *testing.T) {
	t.Parallel()
	s := mskSecret(DefaultInstance(), testMSK(), map[string]string{mskBrokerPWKey: "b", mskIAMPWKey: "i"})
	if s.StringData[mskBrokerPWKey] != "b" || s.StringData[mskIAMPWKey] != "i" {
		t.Errorf("secret %v", s.StringData)
	}
	for _, want := range []string{
		`-e "s/@BROKER_PASSWORD@/$broker_pw/g" -e "s/@IAM_PASSWORD@/$iam_pw/g"`,
		`--command-config "$MSK_ADMIN_CONFIG"`,
		`username="kind-aws-broker" password="$broker_pw";`,
	} {
		if !strings.Contains(mskStart, want) {
			t.Errorf("start.sh lacks %s", want)
		}
	}
	for _, o := range mskObjects(DefaultInstance(), testMSK(), "1") {
		if sts, ok := o.(*appsv1.StatefulSet); ok && mskNeedsRestart(sts) {
			t.Error("a new StatefulSet would restart itself")
		}
	}
}

// A cluster from before the internal logins restarts all at once.
func TestMSKRestartsAnOlderCluster(t *testing.T) {
	t.Parallel()
	old := &appsv1.StatefulSet{}
	old.Spec.Template.Spec.Containers = []corev1.Container{{Env: []corev1.EnvVar{{Name: "MSK_VOTERS", Value: "2"}}}}
	if !mskNeedsRestart(old) || mskNeedsRestart(nil) {
		t.Error("restart")
	}
}
