// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"slices"
	"testing"

	"github.com/hashicorp/cli"
)

func TestHoistGlobals(t *testing.T) {
	cmds := Commands(Meta{UI: cli.NewMockUi()})
	cases := []struct {
		in, want []string
	}{
		{
			[]string{"-c", "k.yml", "-kubeconfig", "kc", "load", "img"},
			[]string{"load", "-c", "k.yml", "-kubeconfig", "kc", "img"},
		},
		{[]string{"-c=k.yml", "s3", "sync", "d", "s3://b/p"}, []string{"s3", "sync", "-c=k.yml", "d", "s3://b/p"}},
		{[]string{"load", "-c", "k.yml", "img"}, []string{"load", "-c", "k.yml", "img"}},
		{[]string{"-version"}, []string{"-version"}},
		{
			[]string{"-no-merge-context", "-c", "k.yml", "status"},
			[]string{"status", "-no-merge-context", "-c", "k.yml"},
		},
	}
	for _, c := range cases {
		if got := hoistGlobals(c.in, cmds); !slices.Equal(got, c.want) {
			t.Errorf("hoistGlobals(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Every visible command has a synopsis and a help text.
func TestEveryCommandHasHelp(t *testing.T) {
	for name, f := range Commands(Meta{UI: cli.NewMockUi()}) {
		c, err := f()
		if err != nil {
			t.Fatal(err)
		}
		if c.Synopsis() == "" || c.Help() == "" {
			t.Errorf("%s: missing synopsis or help", name)
		}
	}
}

func TestDefaultImage(t *testing.T) {
	for v, want := range map[string]string{
		"0.1.0":         "ghcr.io/kindstack-io/kind-aws:0.1.0",
		"v1.2.3":        "ghcr.io/kindstack-io/kind-aws:1.2.3",
		"dev":           DevImage,
		"":              DevImage,
		"2c7f8f1":       DevImage,
		"2c7f8f1-dirty": DevImage,
		"0.1.1-next":    DevImage,
		"0.2.0-rc.1":    DevImage,
	} {
		if got := DefaultImage(v); got != want {
			t.Errorf("DefaultImage(%q) = %q, want %q", v, got, want)
		}
	}
}
