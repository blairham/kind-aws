// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/cli"

	"github.com/blairham/kind-aws/internal/addons"
)

// The exit codes are part of the CLI's interface: a script that reads one
// must never see its meaning change. A renumbered code fails here.
func TestExitCodesAreStable(t *testing.T) {
	for name, c := range map[string]struct{ got, want int }{
		"ok":        {ExitOK, 0},
		"error":     {ExitError, 1},
		"usage":     {ExitUsage, 2},
		"config":    {ExitConfig, 3},
		"not found": {ExitNotFound, 4},
		"unhealthy": {ExitUnhealthy, 5},
	} {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", name, c.got, c.want)
		}
	}
}

// isolate keeps a command line away from the user's own files.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("KUBECONFIG", filepath.Join(dir, "kubeconfig"))
	return dir
}

// Each kind of failure exits with its own code, before anything is done.
func TestExitCodes(t *testing.T) {
	dir := isolate(t)
	missing := filepath.Join(dir, "missing.yml")
	for _, c := range []struct {
		name string
		args []string
		want int
	}{
		{"unknown command", []string{"no-such-command"}, ExitUsage},
		{"parent without a subcommand", []string{"services"}, ExitUsage},
		{"unknown option", []string{"status", "-no-such-option"}, ExitUsage},
		{"missing argument", []string{"load", "-c", missing}, ExitUsage},
		{"options that do not go together", []string{"services", "status", "-n", "team-a"}, ExitUsage},
		{"no kind-aws.yml", []string{"status", "-c", missing}, ExitConfig},
		{"no kind-aws.yml, json", []string{"status", "-json", "-c", missing}, ExitConfig},
		{"help", []string{"status", "-help"}, ExitOK},
		{"version", []string{"version"}, ExitOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := RunCustom(c.args, nil, &out, &errOut); code != c.want {
				t.Errorf("%v: code %d, want %d\nstdout: %s\nstderr: %s", c.args, code, c.want, out.String(), errOut.String())
			}
		})
	}
}

// With -json a failure is also printed on stdout, as JSON with its kind and
// exit code, and the human message still goes to stderr.
func TestJSONFailureIsJSON(t *testing.T) {
	dir := isolate(t)
	var out, errOut bytes.Buffer
	code := RunCustom([]string{"status", "-json", "-c", filepath.Join(dir, "missing.yml")}, nil, &out, &errOut)
	var got errorJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
	}
	if got.Error.Kind != kindConfig || got.Error.ExitCode != code || code != ExitConfig || got.Error.Message == "" {
		t.Errorf("code %d, error %+v", code, got.Error)
	}
	if !strings.Contains(errOut.String(), "Error:") {
		t.Errorf("stderr has no message: %q", errOut.String())
	}
}

func TestVersionJSON(t *testing.T) {
	var out bytes.Buffer
	if code := RunCustom([]string{"version", "-json"}, nil, &out, &bytes.Buffer{}); code != ExitOK {
		t.Fatalf("code %d", code)
	}
	var got versionJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Name != Name || got.Version != Version {
		t.Errorf("version -json = %s (%v)", out.String(), err)
	}
}

type knownCluster struct{ exists bool }

func (f knownCluster) Exists() (bool, error) { return f.exists, nil }
func (knownCluster) Name() string            { return "dev" }

// A command on a cluster that does not exist exits ExitNotFound, naming it.
func TestAMissingClusterIsNotFound(t *testing.T) {
	ui := cli.NewMockUi()
	m := &Meta{UI: ui}
	if code := m.result(m.requireCluster(knownCluster{exists: false})); code != ExitNotFound {
		t.Errorf("code %d, want %d", code, ExitNotFound)
	}
	if !strings.Contains(ui.ErrorWriter.String(), "kind cluster dev does not exist") {
		t.Errorf("stderr: %q", ui.ErrorWriter.String())
	}
	if err := m.requireCluster(knownCluster{exists: true}); err != nil {
		t.Errorf("an existing cluster: %v", err)
	}
}

// A wrapped error keeps its code.
func TestAWrappedErrorKeepsItsCode(t *testing.T) {
	err := errors.Join(errors.New("context"), configError(errors.New("bad")))
	if code, kind := exitCodeOf(err); code != ExitConfig || kind != kindConfig {
		t.Errorf("code %d kind %q", code, kind)
	}
	if code, _ := exitCodeOf(errors.New("plain")); code != ExitError {
		t.Errorf("a plain error: code %d", code)
	}
}

// status -json says, per port, whether it reaches the cluster, and the
// whole report is not ready when one does not.
func TestStatusReport(t *testing.T) {
	r := statusReport("dev", []portState{
		{addr: "127.0.0.1:80", service: "web/front", proxy: "p1"},
		{addr: "127.0.0.1:5432", service: "db/pg", proxy: "p2", problem: "nothing answers"},
	})
	if r.Ready || len(r.Ports) != 2 || !r.Ports[0].OK || r.Ports[1].OK || r.Ports[1].Problem != "nothing answers" {
		t.Errorf("report %+v", r)
	}
	b, err := json.Marshal(statusReport("dev", nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"cluster":"dev","ports":[],"ready":true}` {
		t.Errorf("no ports: %s", b)
	}
}

// services status -json is not ready when a stand-in is not, or when a name
// the instance installed is missing from CoreDNS.
func TestServicesReport(t *testing.T) {
	ok := &addons.Status{
		Section: []string{"db.example.com"}, Recorded: []string{"db.example.com"},
		Workloads:  []addons.Workload{{Kind: "StatefulSet", Name: "db", Component: "rds", Ready: 1, Want: 1}},
		S3Endpoint: "http://s3.team-a.svc:8333", S3Buckets: []string{"b"},
	}
	r := servicesReport("ctx", "team-a", ok)
	if !r.Ready || r.S3 == nil || r.S3.Endpoint != ok.S3Endpoint || len(r.StandIns) != 1 || !r.StandIns[0].Ready {
		t.Errorf("ready instance: %+v", r)
	}
	notReady := *ok
	notReady.Workloads = []addons.Workload{{Kind: "StatefulSet", Name: "db", Component: "rds", Ready: 0, Want: 1}}
	if servicesReport("ctx", "team-a", &notReady).Ready {
		t.Error("a stand-in that is not ready: ready")
	}
	missing := *ok
	missing.Section = nil
	if r := servicesReport("ctx", "team-a", &missing); r.Ready || len(r.Missing) != 1 {
		t.Errorf("a missing rewrite: %+v", r)
	}
}
