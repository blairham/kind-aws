// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/blairham/kind-aws/addons/awsapi"
	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/stack"
)

// APIOptions are the AWS API gateway's options.
type APIOptions struct {
	Listen string `long:"listen" default:":4566"`
	S3     string `long:"s3"`
	STS    string `long:"sts"`
}

// APICommand runs the AWS API gateway (in the cluster).
type APICommand struct {
	opts APIOptions
	Meta
}

// Synopsis implements cli.Command.
func (c *APICommand) Synopsis() string { return "Serve the AWS APIs of the stand-ins" }

// Help implements cli.Command.
func (c *APICommand) Help() string {
	return "Usage: kind-aws api [-listen=:4566] [-s3=<S3 stand-in URL>] [-sts=<STS stand-in URL>]"
}

// Run implements cli.Command.
func (c *APICommand) Run(args []string) int {
	if _, ok := c.Parse(cmdAPI, false, &c.opts, args); !ok {
		return ExitUsage
	}
	relays := map[string]http.Handler{}
	for name, raw := range map[string]string{"s3": c.opts.S3, "sts": c.opts.STS} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return c.usage(cmdAPI, fmt.Sprintf("-%s=%s: want a URL", name, raw))
		}
		relays[name] = awsapi.Relay(u)
	}
	cfg, err := kube.Config("")
	if err != nil {
		return c.result(err)
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return c.result(err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	installed := func(ctx context.Context) (*config.File, error) { return stack.InstalledConfig(ctx, kc) }
	g := &awsapi.Gateway{
		State:   cachedState(2*time.Second, installed),
		Relays:  relays,
		Log:     log.New(c.Err, "api: ", log.LstdFlags),
		Version: Version,
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", c.opts.Listen)
	if err != nil {
		return c.result(err)
	}
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second}
	return c.result(serve(ctx, srv, ln, "", ""))
}

// cachedState reads the installed config at most once per ttl, so a burst
// of requests is one read of the Secret.
func cachedState(
	ttl time.Duration, read func(context.Context) (*config.File, error),
) func(context.Context) (*config.File, error) {
	var (
		mu   sync.Mutex
		f    *config.File
		when time.Time
	)
	return func(ctx context.Context) (*config.File, error) {
		mu.Lock()
		defer mu.Unlock()
		if f != nil && time.Since(when) < ttl {
			return f, nil
		}
		got, err := read(ctx)
		if err != nil {
			return nil, err
		}
		f, when = got, time.Now()
		return f, nil
	}
}
