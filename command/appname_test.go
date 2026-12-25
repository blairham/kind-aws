// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppNameFollowsArgv0(t *testing.T) {
	for _, tc := range []struct {
		argv0, want string
	}{
		{"kind-aws", "kind-aws"},
		{"/opt/homebrew/bin/kind-aws", "kind-aws"},
		{"kind-eks", "kind-eks"},
		{filepath.Join("/", "usr", "local", "bin", "kind-eks"), "kind-eks"},
		{"kind-aws.exe", "kind-aws"},
		{"kind-eks.exe", "kind-eks"},
		// Not a name we ship under: fall back, never echo.
		{"", "kind-aws"},
		{"/tmp/go-build123/b001/exe/main", "kind-aws"},
		{"command.test", "kind-aws"},
		{"/usr/local/bin/kind", "kind-aws"},
	} {
		if got := appNameFor(tc.argv0); got != tc.want {
			t.Errorf("appNameFor(%q) = %q, want %q", tc.argv0, got, tc.want)
		}
	}
}

// TestHelpNamesTheAlias runs the CLI as kind-eks: the top-level help, a
// command's help and a usage error all name kind-eks, while image and file
// names written with kind-aws stay as they are.
func TestHelpNamesTheAlias(t *testing.T) {
	run := func(args ...string) string {
		var out, errOut bytes.Buffer
		RunAs(aliasName, args, strings.NewReader(""), &out, &errOut)
		return out.String() + errOut.String()
	}
	top := run("-help")
	if !strings.Contains(top, "Usage: kind-eks [-version]") || strings.Contains(top, "Usage: kind-aws") {
		t.Errorf("top-level help does not name kind-eks:\n%s", top)
	}
	create := run("create", "-help")
	for _, want := range []string{"Usage: kind-eks create", "ghcr.io/kindstack-io/kind-aws:<version>", "kind-aws:dev"} {
		if !strings.Contains(create, want) {
			t.Errorf("create -help: missing %q:\n%s", want, create)
		}
	}
	kubeconfig := run("kubeconfig", "-help")
	if !strings.Contains(kubeconfig, "$(kind-eks kubeconfig)") {
		t.Errorf("kubeconfig -help: the example does not name kind-eks:\n%s", kubeconfig)
	}
	bad := run("create", "-no-such-flag")
	if !strings.Contains(bad, "Run 'kind-eks create -help'") {
		t.Errorf("a usage error does not name kind-eks:\n%s", bad)
	}
	if v := run("version"); !strings.HasPrefix(v, "kind-eks ") {
		t.Errorf("version = %q, want it to name kind-eks", v)
	}
}

// TestHelpUnderTheNewName is the control: run as kind-aws, nothing is renamed.
func TestHelpUnderTheNewName(t *testing.T) {
	var out, errOut bytes.Buffer
	RunAs(Name, []string{"create", "-help"}, strings.NewReader(""), &out, &errOut)
	if s := out.String() + errOut.String(); !strings.Contains(s, "Usage: kind-aws create") ||
		strings.Contains(s, "kind-eks") {
		t.Errorf("create -help as kind-aws:\n%s", s)
	}
}
