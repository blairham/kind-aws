// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"regexp"
	"slices"
	"strings"
)

// privateCAARN is an AWS Private CA's ARN, as client_authentication.tls
// names it.
var privateCAARN = regexp.MustCompile(
	`^arn:(aws|aws-cn|aws-us-gov):acm-pca:[a-z0-9-]+:[0-9]{12}:certificate-authority/([0-9a-f]+(-[0-9a-f]+)*)$`,
)

// MutualTLS reports whether clients authenticate on 9094 with certificates
// from the cluster's private CAs.
func (m MSK) MutualTLS() bool {
	a := m.ClientAuthentication
	return a != nil && a.TLS != nil
}

// ClientCAs are the private CAs whose certificates the cluster accepts, by
// their ARNs.
func (m MSK) ClientCAs() []string {
	if !m.MutualTLS() {
		return nil
	}
	return m.ClientAuthentication.TLS.CertificateAuthorityArns
}

// PrivateCAName is the stand-in's name for the private CA arn: its issuer's,
// and its Secret's. It assumes the ARN is valid.
func PrivateCAName(arn string) string {
	return "acm-pca-" + privateCAARN.FindStringSubmatch(arn)[2]
}

// PrivateCAs are every private CA the MSK clusters name, once each, in order.
func (f *File) PrivateCAs() []string {
	var out []string
	for _, m := range f.MSK {
		for _, arn := range m.ClientCAs() {
			if !slices.Contains(out, arn) {
				out = append(out, arn)
			}
		}
	}
	return out
}

// validateMutualTLS checks client_authentication.tls: at least one private
// CA, by ARN, and TLS between clients and brokers, as in AWS.
func (m MSK) validateMutualTLS(bad func(string, ...any)) {
	arns := m.ClientAuthentication.TLS.CertificateAuthorityArns
	if len(arns) == 0 {
		bad("clientAuthentication.tls needs certificateAuthorityArns")
	}
	for _, arn := range arns {
		if !privateCAARN.MatchString(arn) {
			bad("certificateAuthorityArns: %q is not an AWS Private CA ARN "+
				"(arn:aws:acm-pca:<region>:<account>:certificate-authority/<id>)", arn)
		} else if strings.Count(strings.Join(arns, " "), arn) > 1 {
			bad("certificateAuthorityArns: %q appears twice", arn)
		}
	}
	switch cb := m.ClientBroker(); {
	case cb == ClientBrokerPlaintext:
		bad("clientAuthentication.tls needs clientBroker TLS or TLS_PLAINTEXT, as in AWS")
	case cb == ClientBrokerTLSPlaintext && !m.ClientAuthentication.Unauthenticated:
		bad("clientAuthentication.tls with clientBroker TLS_PLAINTEXT needs unauthenticated too, as in AWS")
	}
}
