// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"io"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// Kafka ACLs (#38). The brokers run Kafka's StandardAuthorizer, as MSK's do,
// with MSK's allow.everyone.if.no.acl.found=true: a resource no ACL names is
// open to every principal, and one an ACL names is open only as the ACLs
// say. The principals are MSK's: User:ANONYMOUS without authentication, the
// SCRAM username, the client certificate's DN.
//
// Two users are super users, so ACLs never hold them up. kind-aws-broker is
// the brokers' own, on the internal and controller listeners: those were
// PLAINTEXT, which makes every connection User:ANONYMOUS, the principal ACLs
// are written for on 9092. kind-aws-iam is the one localiam's proxy logs in
// to the loopback IAM listener as: on MSK, IAM policy authorizes IAM clients
// and ACLs do not apply to them. Both log in over SASL/PLAIN with passwords
// generated into the cluster's Secret, which the entrypoint fills in.
const (
	mskBrokerUser    = "kind-aws-broker"
	mskIAMUser       = "kind-aws-iam"
	mskBrokerPWKey   = "broker"
	mskIAMPWKey      = "iam"
	mskAdminConfig   = "/tmp/admin.properties"
	mskAuthorizer    = "org.apache.kafka.metadata.authorizer.StandardAuthorizer"
	mskPlainLogin    = "org.apache.kafka.common.security.plain.PlainLoginModule required"
	mskEnvAdminCfg   = "MSK_ADMIN_CONFIG"
	mskSASLPlaintext = "SASL_PLAINTEXT"
)

// mskAuthProperties are the authorizer and the internal listeners' logins.
// @BROKER_PASSWORD@ and @IAM_PASSWORD@ are the entrypoint's to fill in.
func mskAuthProperties(m config.MSK) []string {
	jaas := mskPlainLogin + ` username="` + mskBrokerUser + `" password="@BROKER_PASSWORD@" user_` +
		mskBrokerUser + `="@BROKER_PASSWORD@";`
	lines := []string{
		"authorizer.class.name=" + mskAuthorizer,
		"super.users=User:" + mskBrokerUser + ";User:" + mskIAMUser,
		"sasl.mechanism.inter.broker.protocol=PLAIN",
		"sasl.mechanism.controller.protocol=PLAIN",
		"listener.name.internal.sasl.enabled.mechanisms=PLAIN",
		"listener.name.internal.plain.sasl.jaas.config=" + jaas,
		"listener.name.controller.sasl.enabled.mechanisms=PLAIN",
		"listener.name.controller.plain.sasl.jaas.config=" + jaas,
	}
	if m.IAMListener() {
		l := "listener.name." + strings.ToLower(mskIAMListener)
		lines = append(lines,
			l+".sasl.enabled.mechanisms=PLAIN",
			l+".plain.sasl.jaas.config="+mskPlainLogin+` user_`+mskIAMUser+`="@IAM_PASSWORD@";`,
		)
	}
	return lines
}

// mskPasswords are the broker and IAM users' passwords: the Secret's when it
// has them, so a re-install keeps them, else new ones.
func mskPasswords(ctx context.Context, c *kube.Client, in Instance, m config.MSK) (map[string]string, error) {
	out := map[string]string{}
	s, err := c.CS.CoreV1().Secrets(in.Namespace).Get(ctx, m.Name(), metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	for _, k := range []string{mskBrokerPWKey, mskIAMPWKey} {
		if s != nil && len(s.Data[k]) > 0 {
			out[k] = string(s.Data[k])
		} else {
			out[k] = randomHex(24)
		}
	}
	return out, nil
}

// mskNeedsRestart is whether an installed cluster predates the internal
// listeners' logins. Rolling it a broker at a time would leave the KRaft
// quorum split between PLAINTEXT and SASL controllers, which never agree, so
// install restarts all its brokers at once instead.
func mskNeedsRestart(sts *appsv1.StatefulSet) bool {
	if sts == nil {
		return false
	}
	for _, c := range sts.Spec.Template.Spec.Containers {
		for _, e := range c.Env {
			if e.Name == mskEnvAdminCfg {
				return false
			}
		}
	}
	return true
}

// restartMSK deletes every broker pod of a cluster, which its StatefulSet
// recreates together (its pods are managed in parallel).
func restartMSK(ctx context.Context, w io.Writer, c *kube.Client, in Instance, m config.MSK) error {
	if _, err := io.WriteString(w, "restarting the brokers of msk "+m.ClusterName+
		" together (their listeners changed)\n"); err != nil {
		return err
	}
	return c.CS.CoreV1().Pods(in.Namespace).DeleteCollection(ctx, metav1.DeleteOptions{},
		metav1.ListOptions{LabelSelector: mskCluster + "=" + m.Name()})
}
