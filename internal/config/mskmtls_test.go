// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"strings"
	"testing"
)

const (
	pcaA = "arn:aws:acm-pca:us-east-1:111122223333:certificate-authority/11111111-2222-3333-4444-555555555555"
	pcaB = "arn:aws:acm-pca:us-east-1:111122223333:certificate-authority/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

func mtls(arns ...string) string {
	return "    clientAuthentication: {tls: {certificateAuthorityArns: [" + strings.Join(arns, ", ") + "]}}\n"
}

// Mutual TLS opens 9094, which is then the bootstrap string's port, and each
// private CA is one stand-in CA, however many clusters name it.
func TestMSKMutualTLS(t *testing.T) {
	t.Parallel()
	f, err := load(t, mskFile(mskTwo+mtls(pcaA, pcaB))+
		"  - clusterName: other\n    kafkaVersion: \"3.9.x\"\n"+
		"    brokers: [b-1.other.abc123.c2.kafka.us-east-1.amazonaws.com, b-2.other.abc123.c2.kafka.us-east-1.amazonaws.com]\n"+
		mtls(pcaA))
	if err != nil {
		t.Fatal(err)
	}
	m := f.MSK[0]
	if !m.MutualTLS() || !m.TLSListener() || !m.UsesTLS() || m.PlaintextListener() || m.Unauthenticated() {
		t.Errorf("listeners: mtls %v 9094 %v", m.MutualTLS(), m.TLSListener())
	}
	if b := m.Bootstrap(); !strings.Contains(b, ":9094") {
		t.Errorf("bootstrap %q", b)
	}
	if got := f.PrivateCAs(); !slices.Equal(got, []string{pcaA, pcaB}) {
		t.Errorf("PrivateCAs() = %v", got)
	}
	if n := PrivateCAName(pcaB); n != "acm-pca-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Errorf("PrivateCAName = %q", n)
	}
	if f.MSK[1].MutualTLS() != true || (MSK{}).MutualTLS() || len((MSK{}).ClientCAs()) != 0 {
		t.Error("MutualTLS follows clientAuthentication.tls")
	}
}

func TestMSKMutualTLSIsChecked(t *testing.T) {
	t.Parallel()
	tlsPlain := "    encryptionInfo: {encryptionInTransit: {clientBroker: TLS_PLAINTEXT}}\n"
	plain := "    encryptionInfo: {encryptionInTransit: {clientBroker: PLAINTEXT}}\n"
	for fields, want := range map[string]string{
		mskTwo + mtls():           "needs certificateAuthorityArns",
		mskTwo + mtls(pcaA, pcaA): "appears twice",
		mskTwo + mtls("arn:aws:acm:us-east-1:111122223333:certificate/1"): "not an AWS Private CA ARN",
		mskTwo + mtls(strings.ToUpper(pcaA)):                              "not an AWS Private CA ARN",
		mskTwo + plain + mtls(pcaA):                                       "clientAuthentication.tls needs clientBroker TLS or TLS_PLAINTEXT",
		mskTwo + tlsPlain + mtls(pcaA):                                    "TLS_PLAINTEXT needs unauthenticated too",
	} {
		_, err := load(t, mskFile(fields))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", fields, err, want)
		}
	}
	good := mskTwo + tlsPlain + "    clientAuthentication: {unauthenticated: true, tls: {certificateAuthorityArns: [" +
		pcaA + "]}}\n"
	if _, err := load(t, mskFile(good)); err != nil {
		t.Errorf("TLS_PLAINTEXT with unauthenticated and mutual TLS: %v", err)
	}
}
