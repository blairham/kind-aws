// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

func TestAPIDefaults(t *testing.T) {
	f := &File{Name: "dev", API: &API{}}
	f.defaultsWith(noEnv)
	if f.API.Port != DefaultAPIPort || f.API.AccountID != DefaultAccountID || f.AccountID() != DefaultAccountID {
		t.Errorf("got %+v", f.API)
	}
	if err := f.Validate(); err != nil {
		t.Error(err)
	}
	if (&File{}).AccountID() != DefaultAccountID {
		t.Error("a file without api: is in the default account")
	}
}

func TestAPIValidation(t *testing.T) {
	for _, tc := range []struct {
		s3   *S3
		want string
		api  API
	}{
		{nil, "api.port: 70000 is not a port", API{Port: 70000, AccountID: DefaultAccountID}},
		{&S3{Port: 8333}, "is s3.port too", API{Port: 8333, AccountID: DefaultAccountID}},
		{nil, "must be 12 digits", API{Port: 4566, AccountID: "1234"}},
	} {
		f := &File{Name: "dev", API: &tc.api, S3: tc.s3}
		err := f.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: got %v, want %q", tc.api, err, tc.want)
		}
	}
}

func TestPartition(t *testing.T) {
	for region, want := range map[string]string{
		"us-east-1": "aws", "cn-north-1": "aws-cn", "us-gov-west-1": "aws-us-gov", "eu-west-2": "aws",
	} {
		if got := Partition(region); got != want {
			t.Errorf("%s: got %s, want %s", region, got, want)
		}
	}
}
