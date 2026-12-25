// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

func TestALB(t *testing.T) {
	f, err := load(t, "name: c\nloadBalancer:\n  alb:\n    ports: {\"80\": 8088}\n")
	if err != nil {
		t.Fatal(err)
	}
	if f.LoadBalancer.ALB == nil || f.HostPorts()[80] != 8088 {
		t.Fatalf("alb %+v, host ports %v", f.LoadBalancer.ALB, f.HostPorts())
	}
	if f, err = load(t, "name: c\n"); err != nil || f.LoadBalancer.ALB != nil || len(f.HostPorts()) != 0 {
		t.Fatalf("without alb: %+v, %v", f.LoadBalancer.ALB, err)
	}
	for _, bad := range []string{`{"http": 80}`, `{"80": 0}`, `{"0": 80}`, `{"80": 70000}`} {
		_, err := load(t, "name: c\nloadBalancer:\n  alb:\n    ports: "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "loadBalancer.alb.ports") {
			t.Errorf("ports %s: err = %v", bad, err)
		}
	}
}
