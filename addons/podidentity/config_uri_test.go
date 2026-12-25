// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"net"
	"net/url"
	"strconv"
	"testing"
)

// The URI pods are given names the agent's address and the port it answers
// them on, never port 80 (see AgentPort).
func TestCredentialsURIIsTheAgents(t *testing.T) {
	u, err := url.Parse(CredentialsURI)
	if err != nil {
		t.Fatal(err)
	}
	if want := net.JoinHostPort(AgentAddress, strconv.Itoa(AgentPort)); u.Host != want || u.Path != "/v1/credentials" {
		t.Errorf("CredentialsURI = %s, want http://%s/v1/credentials", CredentialsURI, want)
	}
	if AgentPort == LegacyAgentPort {
		t.Error("the agent answers pods on port 80, which a host port on the node takes")
	}
}
