// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// Every command people run says, on stderr only, that kind-aws has moved:
// stdout and the exit code are what they were, so scripts and -json readers
// see no change.
func TestEveryCommandSaysKindAWSHasMoved(t *testing.T) {
	dir := isolate(t)
	missing := filepath.Join(dir, "missing.yml")
	top := helpFunc(Name)(Commands(Meta{})) + "\n"
	for _, c := range []struct {
		stdout func(string) bool
		name   string
		args   []string
		code   int
	}{
		{
			name: "version", args: []string{"version"}, code: ExitOK,
			stdout: func(s string) bool { return s == Name+" "+Version+"\n" },
		},
		{
			name: "version -json", args: []string{"version", "-json"}, code: ExitOK,
			stdout: func(s string) bool {
				var got versionJSON
				return json.Unmarshal([]byte(s), &got) == nil && got == versionJSON{Name: Name, Version: Version}
			},
		},
		{
			name: "-version", args: []string{"-version"}, code: ExitOK,
			stdout: func(s string) bool { return s == Version+"\n" },
		},
		{
			name: "-help", args: []string{"-help"}, code: ExitOK,
			stdout: func(s string) bool { return s == top },
		},
		{
			name: "a command's -help", args: []string{"status", "-help"}, code: ExitOK,
			stdout: func(s string) bool {
				return strings.HasPrefix(s, "Usage: kind-aws status") && !strings.Contains(s, movedNotice)
			},
		},
		{
			name: "a -json failure", args: []string{"status", "-json", "-c", missing}, code: ExitConfig,
			stdout: func(s string) bool {
				var got errorJSON
				return json.Unmarshal([]byte(s), &got) == nil && got.Error.ExitCode == ExitConfig
			},
		},
		{
			name: "an unknown command", args: []string{"no-such-command"}, code: ExitUsage,
			stdout: func(s string) bool { return !strings.Contains(s, movedNotice) },
		},
		{
			name: "a general option first", args: []string{"-c", missing, "status"}, code: ExitConfig,
			stdout: func(s string) bool { return s == "" },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := RunCustom(c.args, nil, &out, &errOut)
			if code != c.code {
				t.Errorf("code %d, want %d", code, c.code)
			}
			if !c.stdout(out.String()) {
				t.Errorf("stdout changed:\n%s", out.String())
			}
			if first, _, _ := strings.Cut(errOut.String(), "\n"); first != movedNotice {
				t.Errorf("stderr does not start with the notice:\n%s", errOut.String())
			}
			if n := strings.Count(errOut.String(), movedNotice); n != 1 {
				t.Errorf("the notice is on stderr %d times, want once", n)
			}
		})
	}
}

// Run as kind-eks, the notice is the same.
func TestTheAliasSaysKindAWSHasMoved(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := RunAs(aliasName, []string{"version"}, nil, &out, &errOut); code != ExitOK ||
		out.String() != aliasName+" "+Version+"\n" || errOut.String() != movedNotice+"\n" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

// The image's own processes (the hidden commands) print no notice: people
// never run them, and their logs are the cluster's.
func TestHiddenCommandsPrintNoNotice(t *testing.T) {
	for _, n := range hiddenCommands {
		var out, errOut bytes.Buffer
		RunCustom([]string{n, "-help"}, nil, &out, &errOut)
		if strings.Contains(out.String()+errOut.String(), movedNotice) {
			t.Errorf("%s printed the notice", n)
		}
	}
}
