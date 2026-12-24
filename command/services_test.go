// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// The services commands never fall back to the current context: one must be
// named, even when the kubeconfig has a current one.
func TestServicesRequireAContext(t *testing.T) {
	dir := t.TempDir()
	kc := filepath.Join(dir, "kc")
	if err := os.WriteFile(kc, []byte(`apiVersion: v1
kind: Config
current-context: here
contexts: [{name: here, context: {cluster: here}}]
clusters: [{name: here, cluster: {server: "https://127.0.0.1:1"}}]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kc)
	file := filepath.Join(dir, "kind-aws.yml")
	if err := os.WriteFile(file, []byte(`rds:
  - {endpoint: a.b.us-east-1.rds.amazonaws.com, version: "8.4", masterUsername: u, masterPassword: p}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"services", "install", "-namespace", "team-a", "-f", file},
		{"services", "uninstall", "-namespace", "team-a"},
		{"services", "status", "-n", "team-a"},
	} {
		var out, errOut bytes.Buffer
		code := RunCustom(args, nil, &out, &errOut)
		if code != ExitUsage || !strings.Contains(errOut.String(), "-context is required") {
			t.Errorf("%v: code %d, %s", args, code, errOut.String())
		}
	}
	var errOut bytes.Buffer
	RunCustom([]string{"services", "install", "-context", "here", "-f", file}, nil, &bytes.Buffer{}, &errOut)
	if !strings.Contains(errOut.String(), "-namespace is required") {
		t.Errorf("without a namespace: %s", errOut.String())
	}
}

// Install's options reach the instance.
func TestServicesInstallOptions(t *testing.T) {
	c := &ServicesInstallCommand{}
	if _, ok := c.Parse(cmdSvcInstall, false, &c.opts, []string{
		"-context=x", "-n", "team-a", "-image-registry=mirror/hub", "-storage-class", "gp3",
		"-node-selector=pool=data", "-toleration=pool=data:NoSchedule",
	}); !ok {
		t.Fatal("options refused")
	}
	in, err := c.opts.instance()
	if err != nil {
		t.Fatal(err)
	}
	if in.Namespace != "team-a" || in.ImageRegistry != "mirror/hub" || in.StorageClass != "gp3" ||
		in.NodeSelector["pool"] != "data" || len(in.Tolerations) != 1 ||
		in.Tolerations[0].Effect != corev1.TaintEffectNoSchedule {
		t.Errorf("instance %+v", in)
	}
}

// s3 sync and s3 env reach a services instance only when it is named in
// full, and never with a kind-aws.yml as well.
func TestS3InstanceOptions(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "none"))
	for _, c := range []struct {
		want string
		args []string
	}{
		{"-context is required", []string{"s3", "env", "-namespace", "team-a"}},
		{"-namespace is required", []string{"s3", "env", "-context", "x"}},
		{"not both", []string{"s3", "env", "-c", "kind-aws.yml", "-context", "x", "-n", "team-a"}},
		{"-context is required", []string{"s3", "sync", "-n", "team-a", ".", "s3://b/p"}},
		{"-local-port is for a services instance", []string{"s3", "env", "-local-port", "9000"}},
	} {
		var errOut bytes.Buffer
		if code := RunCustom(
			c.args,
			nil,
			&bytes.Buffer{},
			&errOut,
		); code != ExitUsage ||
			!strings.Contains(errOut.String(), c.want) {
			t.Errorf("%v: code %d, %s", c.args, code, errOut.String())
		}
	}
}
