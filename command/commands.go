// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package command is the kind-aws command line, laid out as Nomad's is: one
// type per command, each embedding Meta, gathered by Commands into a
// hashicorp/cli factory.
package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/cli"

	"github.com/blairham/kind-aws/internal/lifecycle"
)

// Version is stamped via -ldflags at build time.
var Version = "dev"

// Name is the command's name.
const Name = "kind-aws"

// aliasName is the pre-rename spelling, installed as a symlink beside Name.
const aliasName = "kind-eks"

// appNameFor is the name to print for a process started as argv0: whichever
// of the two names we ship under was typed, so someone who ran kind-eks is
// never told to run kind-aws, a command they may not know they have. Anything
// else (go run's temp binary, a test binary, a user's own symlink) is Name.
func appNameFor(argv0 string) string {
	base := strings.TrimSuffix(filepath.Base(argv0), ".exe")
	if base == Name || base == aliasName {
		return base
	}
	return Name
}

// invocation matches Name written as a command in help text: at the start
// of a line or after a space, quote or parenthesis, and followed by a space
// ("Usage: kind-aws create", "$(kind-aws kubeconfig)"). Image references
// and file names (kind-aws:dev, kind-aws.yml) do not match.
var invocation = regexp.MustCompile("(?m)(^|[\\s'\"(`])" + regexp.QuoteMeta(Name) + " ")

// renameHelp rewrites the command invocations in help text, written with
// Name, to app.
func renameHelp(s, app string) string {
	if app == Name {
		return s
	}
	return invocation.ReplaceAllString(s, "${1}"+app+" ")
}

// aliased is a command whose help names app instead of Name.
type aliased struct {
	cli.Command
	app string
}

// Help implements cli.Command.
func (a aliased) Help() string { return renameHelp(a.Command.Help(), a.app) }

// Command names.
const (
	cmdCreate       = "create"
	cmdInstall      = "install"
	cmdDelete       = "delete"
	cmdLoad         = "load"
	cmdPush         = "push"
	cmdStatus       = "status"
	cmdTrust        = "trust"
	cmdKubeconfig   = "kubeconfig"
	cmdS3Sync       = "s3 sync"
	cmdS3Env        = "s3 env"
	cmdServices     = "services"
	cmdSvcInstall   = "services install"
	cmdSvcUninstall = "services uninstall"
	cmdSvcStatus    = "services status"
	cmdPodIdentity  = "pod-identity"
	cmdPICreate     = "pod-identity create"
	cmdPIDelete     = "pod-identity delete"
	cmdPIList       = "pod-identity list"
	cmdVersion      = "version"
	cmdWebhook      = "webhook"
	cmdAgent        = "agent"
	cmdLBController = lifecycle.LBControllerCommand
	cmdProxy        = "proxy"
	cmdALB          = "alb"
	cmdCABundle     = "ca-bundle"
)

// Commands returns every command by name.
func Commands(meta Meta) map[string]cli.CommandFactory {
	m := func() Meta { return meta }
	return map[string]cli.CommandFactory{
		cmdCreate:     func() (cli.Command, error) { return &CreateCommand{Meta: m()}, nil },
		cmdInstall:    func() (cli.Command, error) { return &InstallCommand{Meta: m()}, nil },
		cmdDelete:     func() (cli.Command, error) { return &DeleteCommand{Meta: m()}, nil },
		cmdLoad:       func() (cli.Command, error) { return &LoadCommand{Meta: m()}, nil },
		cmdPush:       func() (cli.Command, error) { return &PushCommand{Meta: m()}, nil },
		cmdStatus:     func() (cli.Command, error) { return &StatusCommand{Meta: m()}, nil },
		cmdTrust:      func() (cli.Command, error) { return &TrustCommand{Meta: m()}, nil },
		cmdKubeconfig: func() (cli.Command, error) { return &KubeconfigCommand{Meta: m()}, nil },
		"s3":          func() (cli.Command, error) { return &S3Command{Meta: m()}, nil },
		cmdS3Sync:     func() (cli.Command, error) { return &S3SyncCommand{Meta: m()}, nil },
		cmdS3Env:      func() (cli.Command, error) { return &S3EnvCommand{Meta: m()}, nil },
		cmdVersion:    func() (cli.Command, error) { return &VersionCommand{Meta: m()}, nil },

		cmdServices:     func() (cli.Command, error) { return &ServicesCommand{Meta: m()}, nil },
		cmdSvcInstall:   func() (cli.Command, error) { return &ServicesInstallCommand{Meta: m()}, nil },
		cmdSvcUninstall: func() (cli.Command, error) { return &ServicesUninstallCommand{Meta: m()}, nil },
		cmdSvcStatus:    func() (cli.Command, error) { return &ServicesStatusCommand{Meta: m()}, nil },

		cmdPodIdentity: func() (cli.Command, error) { return &PodIdentityCommand{Meta: m()}, nil },
		cmdPICreate:    func() (cli.Command, error) { return &PodIdentityCreateCommand{Meta: m()}, nil },
		cmdPIDelete:    func() (cli.Command, error) { return &PodIdentityDeleteCommand{Meta: m()}, nil },
		cmdPIList:      func() (cli.Command, error) { return &PodIdentityListCommand{Meta: m()}, nil },

		cmdWebhook:      func() (cli.Command, error) { return &WebhookCommand{Meta: m()}, nil },
		cmdAgent:        func() (cli.Command, error) { return &AgentCommand{Meta: m()}, nil },
		cmdLBController: func() (cli.Command, error) { return &LBControllerCommand{Meta: m()}, nil },
		cmdProxy:        func() (cli.Command, error) { return &ProxyCommand{Meta: m()}, nil },
		cmdALB:          func() (cli.Command, error) { return &ALBCommand{Meta: m()}, nil },
		cmdCABundle:     func() (cli.Command, error) { return &CABundleCommand{Meta: m()}, nil },
	}
}

// hiddenCommands are kind-aws's own in-cluster and beside-cluster
// processes, run from its image, never by people.
var hiddenCommands = []string{cmdWebhook, cmdAgent, cmdLBController, cmdProxy, cmdALB, cmdCABundle}

func hidden(name string) bool { return slices.Contains(hiddenCommands, name) }

// commonCommands lead the top-level help.
var commonCommands = []string{cmdCreate, cmdInstall, cmdDelete, cmdPush, cmdLoad}

// Run runs the command line with the process's streams, named for argv[0].
func Run(args []string) int {
	return RunAs(appNameFor(os.Args[0]), args, os.Stdin, os.Stdout, os.Stderr)
}

// RunCustom runs the command line with the given streams. Tests use it.
func RunCustom(args []string, in io.Reader, out, errOut io.Writer) int {
	return RunAs(Name, args, in, out, errOut)
}

// movedNotice is the line every command people run prints to stderr first:
// kind-aws has moved to localcloud-aws, and this is its last release. It goes
// to stderr only, so stdout, exit codes and -json output stay as they were.
// The hidden commands, the image's own processes, do not print it.
const movedNotice = "kind-aws has moved to localcloud-io/localcloud-aws; " +
	"see https://github.com/blairham/kind-aws#readme to migrate"

// RunAs runs the command line with the given streams, its help and messages
// naming app.
func RunAs(app string, args []string, in io.Reader, out, errOut io.Writer) int {
	meta := Meta{UI: &cli.BasicUi{Reader: in, Writer: out, ErrorWriter: errOut}, Out: out, Err: errOut, app: app}
	commands := Commands(meta)
	if app != Name {
		for n, f := range commands {
			commands[n] = func() (cli.Command, error) {
				c, err := f()
				if err != nil {
					return nil, err
				}
				return aliased{Command: c, app: app}, nil
			}
		}
	}
	helped := false
	for n, f := range commands {
		commands[n] = func() (cli.Command, error) {
			c, err := f()
			if err != nil {
				return nil, err
			}
			return helpAsUsage{Command: c, helped: &helped}, nil
		}
	}
	args = hoistGlobals(args, commands)
	if len(args) == 0 || !hidden(args[0]) {
		_, _ = fmt.Fprintln(errOut, movedNotice) //nolint:errcheck // a notice; the command still runs
	}
	c := &cli.CLI{
		Name:           app,
		Version:        Version,
		Args:           args,
		Commands:       commands,
		HelpFunc:       helpFunc(app),
		HiddenCommands: hiddenCommands,
		HelpWriter:     out,
		ErrorWriter:    errOut,
	}
	code, err := c.Run()
	if err != nil {
		meta.UI.Error("Error executing CLI: " + err.Error())
		return ExitError
	}
	return cliCode(code, helped)
}

// cliCode maps the codes hashicorp/cli makes up itself to kind-aws's: an
// unknown command (127), and a command that asked for its help to be shown
// because it was run without a subcommand (1), are usage errors.
func cliCode(code int, helped bool) int {
	switch {
	case code == cliUnknownCommand:
		return ExitUsage
	case helped:
		return ExitUsage
	}
	return code
}

// cliUnknownCommand is what hashicorp/cli returns for a command it does not
// know.
const cliUnknownCommand = 127

// helpAsUsage records that a command returned cli.RunResultHelp (a parent
// command run without a subcommand), which the library turns into code 1.
type helpAsUsage struct {
	cli.Command
	helped *bool
}

// Run implements cli.Command.
func (h helpAsUsage) Run(args []string) int {
	code := h.Command.Run(args)
	if code == cli.RunResultHelp {
		*h.helped = true
	}
	return code
}

// boolGlobals are the general options that take no value.
var boolGlobals = map[string]bool{"no-merge-context": true}

// hoistGlobals moves the general options written before the command
// (kind-aws -c local/kind-aws.yml load ...), as scripts and Makefiles put
// them, to after the command's full name, where its parser reads them.
func hoistGlobals(args []string, commands map[string]cli.CommandFactory) []string {
	var globals []string
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") && args[i] != "--" {
		a := args[i]
		switch strings.TrimLeft(a, "-") {
		case "help", "h", "version", "v":
			return args
		}
		globals = append(globals, a)
		i++
		if !strings.Contains(a, "=") && !boolGlobals[strings.TrimLeft(a, "-")] && i < len(args) {
			globals = append(globals, args[i])
			i++
		}
	}
	if len(globals) == 0 || i >= len(args) {
		return args
	}
	// the longest command name the following words spell ("s3 sync")
	name := []string{args[i]}
	j := i + 1
	for j < len(args) {
		if _, ok := commands[strings.Join(append(name, args[j]), " ")]; !ok {
			break
		}
		name = append(name, args[j])
		j++
	}
	out := append(append(append([]string{}, name...), globals...), args[j:]...)
	return out
}

// helpFunc is the top-level help, naming app.
func helpFunc(app string) cli.HelpFunc {
	return func(commands map[string]cli.CommandFactory) string { return renameHelp(topHelp(commands), app) }
}

func topHelp(commands map[string]cli.CommandFactory) string {
	var b strings.Builder
	b.WriteString("Usage: kind-aws [-version] [-help] <command> [args]\n\n")
	b.WriteString("kind-aws: a kind cluster shaped like EKS, with stand-ins for the AWS services\n")
	b.WriteString("an EKS workload depends on (RDS, ElastiCache, MSK, S3, ECR, Pod Identity, load balancers, GPUs).\n")
	var other []string
	for n := range commands {
		if !slices.Contains(commonCommands, n) && !hidden(n) && !strings.Contains(n, " ") {
			other = append(other, n)
		}
	}
	sort.Strings(other)
	helpList(&b, commands, "Common commands", commonCommands)
	helpList(&b, commands, "Other commands", other)
	return b.String()
}

func helpList(b *strings.Builder, commands map[string]cli.CommandFactory, title string, names []string) {
	b.WriteString("\n" + title + ":\n")
	width := 0
	for _, n := range names {
		width = max(width, len(n))
	}
	for _, n := range names {
		c, err := commands[n]()
		if err != nil {
			continue
		}
		fmt.Fprintf(b, "    %-*s    %s\n", width, n, c.Synopsis())
	}
}

// ctx is the context commands run under.
func ctx() context.Context { return context.Background() }
