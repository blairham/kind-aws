// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awsapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIdentify(t *testing.T) {
	sigv4 := func(service string) string {
		return "AWS4-HMAC-SHA256 Credential=AKID/20261225/eu-west-2/" + service +
			"/aws4_request, SignedHeaders=host;x-amz-date, Signature=abc"
	}
	for _, tc := range []struct {
		name, method, target, auth, body string
		service, region                  string
	}{
		{"header", http.MethodPost, "/", sigv4("rds"), "Action=DescribeDBInstances", "rds", "eu-west-2"},
		{"presigned", http.MethodGet, "/b/k?X-Amz-Credential=AKID%2F20261225%2Fus-west-2%2Fs3%2Faws4_request", "", "", "s3", "us-west-2"},
		{"sigv2", http.MethodGet, "/b/k", "AWS AKID:sig", "", "s3", ""},
		{"anonymous", http.MethodGet, "/b/k", "", "", "s3", ""},
		{"web identity", http.MethodPost, "/", "", "Action=AssumeRoleWithWebIdentity&Version=2011-06-15", "sts", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			if tc.body != "" {
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
			}
			if tc.auth != "" {
				r.Header.Set("Authorization", tc.auth)
			}
			service, region, err := identify(r)
			if err != nil || service != tc.service || region != tc.region {
				t.Errorf("got %s %s %v, want %s %s", service, region, err, tc.service, tc.region)
			}
			// Routing must leave the body for whoever answers.
			if b, _ := io.ReadAll(r.Body); string(b) != tc.body {
				t.Errorf("body after identify: %q", b)
			}
		})
	}
}

func TestGibibytes(t *testing.T) {
	for q, want := range map[string]int{"20Gi": 20, "1Ti": 1024, "100G": 100, "": 0, "512Mi": 0} {
		if got := gibibytes(q); got != want {
			t.Errorf("%s: got %d, want %d", q, got, want)
		}
	}
}
