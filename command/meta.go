// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"io"
	"strings"

	"github.com/hashicorp/cli"
	flags "github.com/jessevdk/go-flags"

	"github.com/blairham/kind-aws/internal/cluster"
	"github.com/blairham/kind-aws/internal/config"
)

// Meta is embedded in every command: the UI, the streams, and the general
// options.
type Meta struct {
	UI      cli.Ui
	Out     io.Writer
	Err     io.Writer
	general GeneralOptions
	app     string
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
	Config     string `long:"config"     short:"c"`
	Kubeconfig string `long:"kubeconfig"`
}

func generalOptionsUsage() string {
	return `
  -c, -config=<path>
    The kind-aws.yml describing the cluster. Defaults to ./kind-aws.yml.

  -kubeconfig=<path>
    Where the cluster's kubeconfig is written and read. Defaults to
    $XDG_STATE_HOME/kind-aws/<name>/kubeconfig (~/.local/state/...).
    create and install also add the context to your own kubeconfig (see
    -no-merge-context); kind-aws never changes your current context.`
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
		return nil, nil, err
	}
	kc := m.general.Kubeconfig
	if kc == "" {
		kc = cluster.DefaultKubeconfig(f.Name)
	}
	return f, cluster.New(f, kc), nil
}

// result turns an error into an exit code.
func (m *Meta) result(err error) int {
	if err == nil {
		return 0
	}
	m.UI.Error("Error: " + err.Error())
	return 1
}

// usage prints a wrong-arguments error with a pointer to the help.
func (m *Meta) usage(name, msg string) int {
	m.UI.Error(msg)
	m.UI.Error(fmt.Sprintf("For additional help try '%s %s -help'", m.appName(), name))
	return 1
}

// helpText trims a command's help and adds the general options block where
// the text asks for it.
func helpText(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "{{general}}", "General Options:\n"+generalOptionsUsage()))
}
