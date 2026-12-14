// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3sync

import "testing"

func TestParseURL(t *testing.T) {
	for in, want := range map[string][2]string{
		"s3://b":         {"b", ""},
		"s3://b/":        {"b", ""},
		"s3://b/data":    {"b", "data"},
		"s3://b/data/x/": {"b", "data/x"},
	} {
		b, p, err := ParseURL(in)
		if err != nil || b != want[0] || p != want[1] {
			t.Errorf("ParseURL(%q) = %q, %q, %v; want %q, %q", in, b, p, err, want[0], want[1])
		}
	}
	for _, bad := range []string{"", "s3://", "b/data", "https://b/data"} {
		if _, _, err := ParseURL(bad); err == nil {
			t.Errorf("ParseURL(%q) accepted it", bad)
		}
	}
}

func FuzzParseURL(f *testing.F) {
	f.Add("s3://bucket/prefix")
	f.Fuzz(func(t *testing.T, s string) {
		b, _, err := ParseURL(s)
		if err == nil && b == "" && s != "s3:///" && len(s) > 5 && s[5] != '/' {
			t.Fatalf("ParseURL(%q) gave an empty bucket without an error", s)
		}
	})
}
