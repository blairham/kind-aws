// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"strings"
	"testing"
)

const ecr = "123456789012.dkr.ecr.us-east-1.amazonaws.com"

func TestTarget(t *testing.T) {
	regs := []string{ecr}
	for in, want := range map[string]string{
		ecr + "/app:v1":          "127.0.0.1:5001/app:v1",
		ecr + "/team/app:v1":     "127.0.0.1:5001/team/app:v1",
		ecr + "/app":             "127.0.0.1:5001/app:latest",
		"127.0.0.1:5001/app:dev": "127.0.0.1:5001/app:dev",
	} {
		got, err := Target(in, regs, "127.0.0.1:5001")
		if err != nil {
			t.Errorf("Target(%s): %v", in, err)
			continue
		}
		if got.String() != want {
			t.Errorf("Target(%s) = %s, want %s", in, got, want)
		}
		if got.Scheme() != "http" {
			t.Errorf("Target(%s) scheme %s, want http", in, got.Scheme())
		}
	}
	for in, want := range map[string]string{
		"app:v1": "not one of the ecr: registries",
		"999999999999.dkr.ecr.us-east-1.amazonaws.com/app:v1": "not one of the ecr: registries",
		ecr + "/app@sha256:" + strings.Repeat("a", 64):        "push a tag, not a digest",
	} {
		if _, err := Target(in, regs, "127.0.0.1:5001"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Target(%s) error %v, want one containing %q", in, err, want)
		}
	}
}
