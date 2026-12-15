// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func load(t *testing.T, yml string) (*File, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), DefaultFile)
	if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

const ecrAccount = "123456789012.dkr.ecr.us-east-1.amazonaws.com"

func TestECRDefaultsAndHosts(t *testing.T) {
	f, err := load(t, "name: t\necr:\n  registries: ["+ecrAccount+"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if f.ECR.Port != DefaultECRPort || f.ECR.Storage != "50Gi" {
		t.Errorf("defaults: port %d storage %q", f.ECR.Port, f.ECR.Storage)
	}
	want := []string{ecrAccount, "127.0.0.1:5001", "localhost:5001"}
	if got := f.MirroredHosts(); !slices.Equal(got, want) {
		t.Errorf("MirroredHosts() = %q, want %q", got, want)
	}
}

func TestECRRegistryHostOnAnyAddress(t *testing.T) {
	f, err := load(t, "name: t\nloadBalancer: {address: 0.0.0.0}\necr:\n  registries: ["+ecrAccount+"]\n  port: 5555\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.RegistryHost(); got != "127.0.0.1:5555" {
		t.Errorf("RegistryHost() = %q, want 127.0.0.1:5555", got)
	}
}

func TestECRValidation(t *testing.T) {
	for yml, want := range map[string]string{
		"ecr: {}":                      "registries is required",
		"ecr: {registries: [ghcr.io]}": `"ghcr.io" is not an ECR registry host`,
		"ecr: {registries: [12.dkr.ecr.x.amazonaws.com]}":           "is not an ECR registry host",
		"ecr: {registries: [" + ecrAccount + "/app]}":               "is not an ECR registry host",
		"s3: {port: 5001}\necr: {registries: [" + ecrAccount + "]}": "also the S3 stand-in's",
		"ecr: {registries: [" + ecrAccount + "], port: 70000}":      "out of range",
	} {
		_, err := load(t, "name: t\n"+yml+"\n")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want one containing %q", yml, err, want)
		}
	}
	for _, ok := range []string{
		"123456789012.dkr.ecr.eu-west-2.amazonaws.com",
		"123456789012.dkr.ecr-fips.us-gov-west-1.amazonaws.com",
		"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn",
	} {
		if _, err := load(t, "name: t\necr: {registries: ["+ok+"]}\n"); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}
