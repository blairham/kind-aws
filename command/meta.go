// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/hashicorp/cli"
	flags "github.com/jessevdk/go-flags"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/internal/cluster"
)

// Meta is embedded in every command: the UI, the streams, and the general
// options.
type Meta struct {
	UI      cli.Ui
	Out     io.Writer
	Err     io.Writer
	general GeneralOptions
	app     string
	// json is set by a command given -json: a failure is then also printed
	// on stdout, as JSON (errorJSON).
	json bool
}

// appName is the name the user typed (Name or its alias), Name when unset.
func (m *Meta) appName() string {
	if m.app == "" {
		return Name
	}
	return m.app
}

// GeneralOptions are accepted by every command that works on a cluster.
type GeneralOptions struct {
	Config     string `long:"config"           short:"c"`
	Kubeconfig string `long:"kubeconfig"`
	NoMerge    bool   `long:"no-merge-context"`
}

func generalOptionsUsage() string {
	return `
  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).

  -no-merge-context
    Leave your kubeconfig alone this time. By default every command that
    finds the cluster running and reachable (create, install, status,
    load, push, s3, trust, kubeconfig) makes sure your kubeconfig
    (KUBECONFIG's, else ~/.kube/config) has its context, kind-<name>: a
    missing one is added and a stale one (an old API server port) updated,
    saying so on stderr only then. Nothing else in it changes, and never
    your current context. delete always removes the context. kind-aws's
    own kubeconfig (-kubeconfig) is kept current either way.`
}

// Parse reads the general options (when general is set) and the command's
// own into opts (nil when it has none), returning the positional arguments.
func (m *Meta) Parse(name string, general bool, opts any, args []string) ([]string, bool) {
	p := flags.NewNamedParser(m.appName()+" "+name, flags.PassDoubleDash)
	if general {
		if _, err := p.AddGroup("General Options", "", &m.general); err != nil {
			m.UI.Error(err.Error())
			return nil, false
		}
	}
	if opts != nil {
		if _, err := p.AddGroup("Options", "", opts); err != nil {
			m.UI.Error(err.Error())
			return nil, false
		}
	}
	rest, err := p.ParseArgs(normaliseFlags(args))
	if err != nil {
		m.UI.Error(fmt.Sprintf("Error parsing flags: %v", err))
		m.UI.Error(fmt.Sprintf("Run '%s %s -help' for the options.", m.appName(), name))
		return nil, false
	}
	return rest, true
}

// normaliseFlags accepts Nomad's single-dash long options (-config=x) as
// well as --config; a single letter (-c) stays a short option.
func normaliseFlags(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		if len(a) > 2 && a[0] == '-' && a[1] != '-' && a[2] != '=' {
			a = "-" + a
		}
		out = append(out, a)
	}
	return out
}

// load reads kind-aws.yml and resolves the kubeconfig path.
func (m *Meta) load() (*config.File, *cluster.Cluster, error) {
	f, err := config.Load(m.general.Config)
	if err != nil {
		return nil, nil, configError(err)
	}
	kc := m.general.Kubeconfig
	if kc == "" {
		kc = cluster.DefaultKubeconfig(f.Name)
	}
	return f, cluster.New(f, kc), nil
}

// contextEnsurer is what ensureContext needs of a cluster.
type contextEnsurer interface {
	EnsureContext(ctx context.Context, w io.Writer, user bool) error
}

// ensureContext keeps the cluster's context current in kind-aws's own
// kubeconfig and, unless -no-merge-context was given, in the user's
// (cluster.EnsureContext). It runs before a command builds its client, so a
// moved API server port is followed. It reports on stderr, so a command
// whose stdout is captured ($(kind-aws kubeconfig), eval "$(kind-aws s3
// env)") is unaffected.
func (m *Meta) ensureContext(ctx context.Context, cl contextEnsurer) error {
	return cl.EnsureContext(ctx, m.Err, !m.general.NoMerge)
}

// keepContext is ensureContext for a command that does not depend on it:
// a failure is a warning.
func (m *Meta) keepContext(ctx context.Context, cl contextEnsurer) {
	if err := m.ensureContext(ctx, cl); err != nil {
		m.UI.Warn("Warning: " + err.Error())
	}
}

// result turns an error into an exit code.
func (m *Meta) result(err error) int {
	if err == nil {
		return ExitOK
	}
	m.UI.Error("Error: " + err.Error())
	if m.json {
		m.printJSON(newErrorJSON(err))
	}
	code, _ := exitCodeOf(err)
	return code
}

// usage prints a wrong-arguments error with a pointer to the help.
func (m *Meta) usage(name, msg string) int {
	m.UI.Error(msg)
	m.UI.Error(fmt.Sprintf("For additional help try '%s %s -help'", m.appName(), name))
	if m.json {
		m.printJSON(newErrorJSON(usageError(errors.New(msg))))
	}
	return ExitUsage
}

// helpText trims a command's help and adds the general options block where
// the text asks for it.
func helpText(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "{{general}}", "General Options:\n"+generalOptionsUsage()))
}
