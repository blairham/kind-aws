// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package command is the kind-eks command line, laid out as Nomad's is: one
// type per command, each embedding Meta, gathered by Commands into a
// hashicorp/cli factory.
package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/cli"
)

// Version is stamped via -ldflags at build time.
var Version = "dev"

// appName is the command's name.
const appName = "kind-eks"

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
	cmdVersion      = "version"
	cmdWebhook      = "webhook"
	cmdAgent        = "agent"
	cmdLBController = "lb-controller"
	cmdProxy        = "proxy"
	cmdALB          = "alb"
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

		cmdWebhook:      func() (cli.Command, error) { return &WebhookCommand{Meta: m()}, nil },
		cmdAgent:        func() (cli.Command, error) { return &AgentCommand{Meta: m()}, nil },
		cmdLBController: func() (cli.Command, error) { return &LBControllerCommand{Meta: m()}, nil },
		cmdProxy:        func() (cli.Command, error) { return &ProxyCommand{Meta: m()}, nil },
		cmdALB:          func() (cli.Command, error) { return &ALBCommand{Meta: m()}, nil },
	}
}

// hiddenCommands are kind-eks's own in-cluster and beside-cluster
// processes, run from its image, never by people.
var hiddenCommands = []string{cmdWebhook, cmdAgent, cmdLBController, cmdProxy, cmdALB}

func hidden(name string) bool { return slices.Contains(hiddenCommands, name) }

// commonCommands lead the top-level help.
var commonCommands = []string{cmdCreate, cmdInstall, cmdDelete, cmdPush, cmdLoad}

// Run runs the command line with the process's streams.
func Run(args []string) int { return RunCustom(args, os.Stdin, os.Stdout, os.Stderr) }

// RunCustom runs the command line with the given streams. Tests use it.
func RunCustom(args []string, in io.Reader, out, errOut io.Writer) int {
	meta := Meta{UI: &cli.BasicUi{Reader: in, Writer: out, ErrorWriter: errOut}, Out: out, Err: errOut}
	args = hoistGlobals(args, Commands(meta))
	c := &cli.CLI{
		Name:           appName,
		Version:        Version,
		Args:           args,
		Commands:       Commands(meta),
		HelpFunc:       helpFunc,
		HiddenCommands: hiddenCommands,
		HelpWriter:     out,
		ErrorWriter:    errOut,
	}
	code, err := c.Run()
	if err != nil {
		meta.UI.Error("Error executing CLI: " + err.Error())
		return 1
	}
	return code
}

// hoistGlobals moves the general options written before the command
// (kind-eks -c local/kind-eks.yml load ...), as scripts and Makefiles put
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
		if !strings.Contains(a, "=") && i < len(args) {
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

func helpFunc(commands map[string]cli.CommandFactory) string {
	var b strings.Builder
	b.WriteString("Usage: kind-eks [-version] [-help] <command> [args]\n\n")
	b.WriteString("kind-eks: a kind cluster shaped like EKS, with stand-ins for the AWS services\n")
	b.WriteString("an EKS workload depends on (RDS, S3, ECR, Pod Identity, load balancers, GPUs).\n")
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
