// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lb

import (
	"strings"
	"testing"
)

func TestParseMapping(t *testing.T) {
	m, err := ParseMapping("8085=forever-control-plane:31234")
	if err != nil || m.Port != "8085" || m.Target != "forever-control-plane:31234" {
		t.Fatalf("ParseMapping = %+v, %v", m, err)
	}
	for _, bad := range []string{"", "8085", "=h:1", "8085=", "8085=host"} {
		if _, err := ParseMapping(bad); err == nil {
			t.Errorf("ParseMapping(%q) accepted it", bad)
		}
	}
}

func FuzzParseMapping(f *testing.F) {
	f.Add("8085=node:31234")
	f.Add("1=[::1]:2")
	f.Fuzz(func(t *testing.T, s string) {
		m, err := ParseMapping(s)
		if err == nil && (m.Port == "" || !strings.Contains(m.Target, ":")) {
			t.Fatalf("ParseMapping(%q) = %+v without an error", s, m)
		}
	})
}
