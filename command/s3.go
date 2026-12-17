// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hashicorp/cli"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/internal/addons"
	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/podidentity"
	"github.com/blairham/kind-aws/internal/s3sync"
)

// S3Command is the parent of the s3 commands.
type S3Command struct{ Meta }

// Synopsis implements cli.Command.
func (c *S3Command) Synopsis() string { return "Work with the S3 stand-in (sync, env)" }

// Help implements cli.Command.
func (c *S3Command) Help() string {
	return `Usage: kind-aws s3 <subcommand> [options] [args]

  The S3 stand-in, reached on this machine through the load balancer
  controller, with its admin keys.`
}

// Run implements cli.Command.
func (c *S3Command) Run([]string) int { return cli.RunResultHelp }

// adminKeys reads the S3 stand-in's admin keys from the cluster.
func (m *Meta) adminKeys(ctx context.Context) (*config.File, *podidentity.Config, error) {
	f, cl, err := m.load()
	if err != nil {
		return nil, nil, err
	}
	m.keepContext(ctx, cl)
	if f.S3 == nil {
		return nil, nil, errors.New("kind-aws.yml has no s3: section")
	}
	cfg, err := kube.Config(cl.Kubeconfig())
	if err != nil {
		return nil, nil, err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	s, err := kc.CS.CoreV1().Secrets(addons.Namespace).Get(ctx, addons.PodIdentitySecret, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("reading the S3 keys (has kind-aws install run?): %w", err)
	}
	var pc podidentity.Config
	if err := json.Unmarshal(s.Data["config.json"], &pc); err != nil || pc.Admin == nil {
		return nil, nil, errors.New("the pod-identity Secret has no S3 admin keys")
	}
	return f, &pc, nil
}

// S3SyncOptions are s3 sync's own options.
type S3SyncOptions struct {
	Workers int `long:"workers" default:"16"`
}

// S3SyncCommand uploads a directory into a bucket.
type S3SyncCommand struct {
	Meta
	opts S3SyncOptions
}

// Name is the command's name.
func (c *S3SyncCommand) Name() string { return cmdS3Sync }

// Synopsis implements cli.Command.
func (c *S3SyncCommand) Synopsis() string {
	return "Upload a local directory into an S3 stand-in bucket"
}

// Help implements cli.Command.
func (c *S3SyncCommand) Help() string {
	return helpText(`
Usage: kind-aws s3 sync [options] <dir> s3://<bucket>/<prefix>

  Upload every file under dir to the bucket in the S3 stand-in (never to
  AWS), skipping files already there at the same size. Use it to seed a
  bucket with a copy of real data, downloaded first:

    aws s3 sync s3://<real-bucket>/data/ ./data/
    kind-aws s3 sync ./data s3://<bucket>/data

{{general}}

Options:

  -workers=<n>
    Uploads at once. Default 16.
`)
}

// Run implements cli.Command.
func (c *S3SyncCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), true, &c.opts, args)
	if !ok {
		return 1
	}
	if len(rest) != 2 {
		return c.usage(c.Name(), "want a directory and an s3://bucket/prefix URL")
	}
	bucket, prefix, err := s3sync.ParseURL(rest[1])
	if err != nil {
		return c.usage(c.Name(), err.Error())
	}
	f, pc, err := c.adminKeys(ctx())
	if err != nil {
		return c.result(err)
	}
	s3c := s3sync.New(addons.HostS3Endpoint(f), f.Region, pc.Admin.AccessKeyID, pc.Admin.SecretAccessKey)
	up, skip, err := s3sync.SyncDir(ctx(), c.Out, s3c, rest[0], bucket, prefix, c.opts.Workers)
	c.UI.Output(fmt.Sprintf("%d uploaded, %d already there", up, skip))
	return c.result(err)
}

// S3EnvCommand prints environment variables for the S3 stand-in.
type S3EnvCommand struct{ Meta }

// Name is the command's name.
func (c *S3EnvCommand) Name() string { return cmdS3Env }

// Synopsis implements cli.Command.
func (c *S3EnvCommand) Synopsis() string {
	return "Print variables that point AWS tools at the S3 stand-in"
}

// Help implements cli.Command.
func (c *S3EnvCommand) Help() string {
	return helpText(`
Usage: kind-aws s3 env [options]

  Print export lines for the S3 stand-in's endpoint and admin keys, for the
  AWS CLI and SDKs on this machine:

    eval "$(kind-aws s3 env)"
    aws s3 ls

  They replace your AWS credentials in that shell, so open a new one (or
  unset them) before talking to AWS again.

{{general}}
`)
}

// Run implements cli.Command.
func (c *S3EnvCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, nil, args); !ok {
		return 1
	}
	f, pc, err := c.adminKeys(ctx())
	if err != nil {
		return c.result(err)
	}
	c.UI.Output(
		fmt.Sprintf(
			"export AWS_ENDPOINT_URL_S3=%s\nexport AWS_ACCESS_KEY_ID=%s\nexport AWS_SECRET_ACCESS_KEY=%s\nexport AWS_REGION=%s\nunset AWS_SESSION_TOKEN AWS_PROFILE",
			addons.HostS3Endpoint(f),
			pc.Admin.AccessKeyID,
			pc.Admin.SecretAccessKey,
			f.Region,
		),
	)
	return 0
}
