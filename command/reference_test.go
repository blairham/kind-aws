// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/cli"
)

// optionsOf maps each command to its options struct. Help is hand-written, as
// Nomad's is, so this table is what keeps it honest: TestHelpListsEveryOption
// fails when an option is missing from the help, and
// TestEveryOptionsTypeIsChecked fails when a new options type is missing here.
var optionsOf = map[string]any{
	cmdCreate:       InstallOptions{},
	cmdInstall:      InstallOptions{},
	cmdLoad:         LoadOptions{},
	cmdS3Sync:       S3SyncOptions{},
	cmdS3Env:        S3EnvOptions{},
	cmdWebhook:      WebhookOptions{},
	cmdAgent:        AgentOptions{},
	cmdLBController: LBControllerOptions{},
	cmdProxy:        ProxyOptions{},
	cmdALB:          ALBOptions{},
	cmdAPI:          APIOptions{},
	cmdCABundle:     CABundleOptions{},
	cmdTrust:        TrustOptions{},
	cmdSvcInstall:   ServicesInstallOptions{},
	cmdSvcUninstall: ServicesUninstallOptions{},
	cmdSvcStatus:    ServicesStatusOptions{},
	cmdStatus:       StatusOptions{},
	cmdVersion:      VersionOptions{},
	cmdPICreate:     PodIdentityCreateOptions{},
	cmdPIDelete:     PodIdentityDeleteOptions{},
	cmdPIList:       PodIdentityListOptions{},
}

func command(t *testing.T, name string) cli.Command {
	t.Helper()
	f, ok := Commands(Meta{UI: cli.NewMockUi()})[name]
	if !ok {
		t.Fatalf("no command %q", name)
	}
	c, err := f()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestHelpListsEveryOption(t *testing.T) {
	var check func(name, help string, typ reflect.Type)
	check = func(name, help string, typ reflect.Type) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			if f.Anonymous {
				check(name, help, f.Type) // an embedded options struct's options are the command's too
				continue
			}
			if long := f.Tag.Get("long"); long != "" && !strings.Contains(help, "-"+long) {
				t.Errorf("%s: option -%s is not in its help", name, long)
			}
			if short := f.Tag.Get("short"); short != "" && !strings.Contains(help, "-"+short+",") {
				t.Errorf("%s: short option -%s is not in its help", name, short)
			}
		}
	}
	for name, opts := range optionsOf {
		check(name, command(t, name).Help(), reflect.TypeOf(opts))
	}
	check("general", generalOptionsUsage(), reflect.TypeOf(GeneralOptions{}))
}

func TestEveryOptionsTypeIsChecked(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	// An embedded options struct is checked through the command that embeds it.
	var list func(typ reflect.Type)
	list = func(typ reflect.Type) {
		listed[typ.Name()] = true
		for i := range typ.NumField() {
			if f := typ.Field(i); f.Anonymous && f.Type.Kind() == reflect.Struct {
				list(f.Type)
			}
		}
	}
	for _, o := range optionsOf {
		list(reflect.TypeOf(o))
	}
	found := 0
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok || !strings.HasSuffix(ts.Name.Name, "Options") || ts.Name.Name == "GeneralOptions" {
				return true
			}
			found++
			if !listed[ts.Name.Name] {
				t.Errorf("%s (%s) is not in optionsOf, so nothing checks its help", ts.Name.Name, f)
			}
			return true
		})
	}
	if found == 0 {
		t.Fatal("found no Options types: the scan is broken")
	}
}

func TestEveryCommandDescribesItself(t *testing.T) {
	for name := range Commands(Meta{UI: cli.NewMockUi()}) {
		c := command(t, name)
		if c.Synopsis() == "" {
			t.Errorf("%s has no synopsis", name)
		}
		if !strings.Contains(c.Help(), "Usage: kind-aws "+name) {
			t.Errorf("%s: help has no usage line", name)
		}
		if strings.Contains(c.Help(), "{{general}}") {
			t.Errorf("%s: help went out without helpText", name)
		}
	}
}

func TestCLIReferenceIsCurrent(t *testing.T) {
	path := filepath.Join("..", "docs", "cli.md")
	want := Reference()
	if os.Getenv("UPDATE_CLI_REFERENCE") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run `make docs`)", err)
	}
	if string(got) != want {
		t.Fatal("docs/cli.md is out of date: run `make docs`")
	}
}

func FuzzHoistGlobals(f *testing.F) {
	f.Add("-c\x00k.yml\x00load\x00img")
	f.Add("-c=k.yml\x00s3\x00sync\x00d\x00s3://b/p")
	f.Add("--\x00-x")
	cmds := Commands(Meta{UI: cli.NewMockUi()})
	f.Fuzz(func(t *testing.T, joined string) {
		args := strings.Split(joined, "\x00")
		out := hoistGlobals(args, cmds)
		if len(out) != len(args) {
			t.Fatalf("hoistGlobals(%q) = %q: lost or added arguments", args, out)
		}
	})
}
