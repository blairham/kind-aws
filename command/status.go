// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/internal/lb"
	"github.com/kindstack-io/kind-aws/internal/output"
)

// portsWait is how long a port may take to reach this machine: a VM's port
// forwarder notices a new container a few seconds after it starts.
const portsWait = 15 * time.Second

// StatusCommand checks the published ports from this machine.
type StatusCommand struct {
	Meta
	opts StatusOptions
}

// StatusOptions are status's options.
type StatusOptions struct {
	JSON bool `long:"json"`
}

// Name is the command's name.
func (c *StatusCommand) Name() string { return cmdStatus }

// Synopsis implements cli.Command.
func (c *StatusCommand) Synopsis() string {
	return "Check that each published port reaches the cluster from this machine"
}

// Help implements cli.Command.
func (c *StatusCommand) Help() string {
	return helpText(`
Usage: kind-aws status [options]

  Connect to every port the cluster's LoadBalancer Services publish, from
  this machine, and check that this cluster's proxy is what answers. When
  docker runs in a VM (Colima, Docker Desktop, ...) a port another process
  already holds looks published to docker, while connections to it reach
  that process: such a port is listed with the processes listening on it.

  A port lost that way stays lost after the other process exits: free it,
  then restart the Service's proxy container (each problem names it).

  Exits 5 when a port does not reach the cluster. create and install make
  the same check and warn; run this after adding Services of your own.

Options:
` + jsonUsage + `

{{general}}
`)
}

// Run implements cli.Command.
func (c *StatusCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, &c.opts, args); !ok {
		return ExitUsage
	}
	c.json = c.opts.JSON
	f, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	if rerr := c.requireCluster(cl); rerr != nil {
		return c.result(rerr)
	}
	c.keepContext(ctx(), cl)
	cfg, err := kube.Config(cl.Kubeconfig())
	if err != nil {
		return c.result(err)
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return c.result(err)
	}
	ports, err := checkPorts(ctx(), f, kc)
	if err != nil {
		return c.result(err)
	}
	report := statusReport(f.ClusterName(), ports)
	if c.opts.JSON {
		c.printJSON(report)
		if !report.Ready {
			return ExitUnhealthy
		}
		return ExitOK
	}
	bad := 0
	for _, p := range ports {
		state := "ok"
		if p.problem != "" {
			state = p.problem
			bad++
		}
		c.UI.Output(fmt.Sprintf("%-21s  %-30s  %s", p.addr, p.service, state))
	}
	if bad > 0 {
		c.UI.Output("\n" + portsFix)
		return c.result(unhealthyError(fmt.Errorf("%d of %d published ports do not reach the cluster", bad, len(ports))))
	}
	return ExitOK
}

// portsFix is what to do about a port that does not reach the cluster. A VM's
// forwarder that lost a port does not take it back when it is freed; the
// proxy has to publish it again.
const portsFix = "Free each port (stop what listens on it), then restart its proxy: docker restart <proxy>.\n" +
	"Or publish the Service on another port."

// portState is a published port as seen from this machine; problem is empty
// when the cluster's proxy answers it.
type portState struct {
	addr, service, proxy, problem string
}

// warnPorts reports the ports that do not reach the cluster. They do not
// fail an install: everything else works, and the fix is on this machine.
func warnPorts(ctx context.Context, w io.Writer, f *config.File, kc *kube.Client) error {
	ports, err := checkPorts(ctx, f, kc)
	if err != nil {
		return err
	}
	bad := false
	for _, p := range ports {
		if p.problem != "" {
			output.Progress(w, "  WARNING: %s (%s) does not reach the cluster: %s", p.addr, p.service, p.problem)
			bad = true
		}
	}
	if bad {
		output.Progress(w, "  %s", strings.ReplaceAll(portsFix, "\n", "\n  "))
	}
	return nil
}

func checkPorts(ctx context.Context, f *config.File, kc *kube.Client) ([]portState, error) {
	ctl := &lb.Controller{CS: kc.CS, Classes: f.Classes(), Default: f.LoadBalancer.Default}
	ports, err := ctl.Ports(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]portState, len(ports))
	var wg sync.WaitGroup
	for i, p := range ports {
		port := strconv.Itoa(int(p.Port))
		out[i] = portState{
			addr: net.JoinHostPort(f.HostAddress(), port), service: p.Service,
			proxy: lb.ProxyName(f.ClusterName(), p.Service),
		}
		wg.Go(func() {
			want := lb.ProxyID(f.ClusterName(), p.Service)
			out[i].problem = portProblem(ctx, out[i].addr, want, portsWait)
			if out[i].problem != "" {
				out[i].problem += " (proxy " + out[i].proxy + ")"
				if who := listeners(ctx, port); who != "" {
					out[i].problem += "; listening on it: " + who
				}
			}
		})
	}
	wg.Wait()
	return out, nil
}

// portProblem probes addr until the proxy want answers, or wait is over, and
// then says what is wrong.
func portProblem(ctx context.Context, addr, want string, wait time.Duration) string {
	deadline := time.Now().Add(wait)
	for {
		id, err := lb.Probe(ctx, addr)
		if err == nil && id == want {
			return ""
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			switch {
			case err == nil:
				return "kind-aws's proxy for " + id + " answers"
			case errors.Is(err, lb.ErrNotProxy):
				return err.Error()
			case errors.Is(err, syscall.ECONNREFUSED):
				return "nothing answers"
			}
			return err.Error()
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// listeners names the processes listening on a TCP port of this machine, as
// far as lsof is installed and may see them.
func listeners(ctx context.Context, port string) string {
	// lsof exits 1 when it finds nothing, and also when it finds only part.
	out, err := exec.CommandContext(ctx, "lsof", "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-Fpc").Output()
	if err != nil && len(out) == 0 {
		return ""
	}
	return parseListeners(string(out))
}

// parseListeners reads lsof -Fpc: a p<pid> line, then its c<command> line.
func parseListeners(out string) string {
	var who []string
	pid := ""
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "p"); ok {
			pid = v
		} else if v, ok := strings.CutPrefix(line, "c"); ok {
			who = append(who, fmt.Sprintf("%s (pid %s)", v, pid))
		}
	}
	slices.Sort(who)
	return strings.Join(slices.Compact(who), ", ")
}
