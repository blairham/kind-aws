// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/hashicorp/cli"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
	"github.com/kindstack-io/kind-aws/addons/stack"
	"github.com/kindstack-io/kind-aws/internal/output"
	"github.com/kindstack-io/kind-aws/internal/s3sync"
)

// S3Command is the parent of the s3 commands.
type S3Command struct{ Meta }

// Synopsis implements cli.Command.
func (c *S3Command) Synopsis() string { return "Work with the S3 stand-in (sync, env)" }

// Help implements cli.Command.
func (c *S3Command) Help() string {
	return `Usage: kind-aws s3 <subcommand> [options] [args]

  The S3 stand-in, with its admin keys: a kind-aws cluster's, reached on
  this machine through the load balancer controller, or with -context and
  -namespace a services instance's, reached through a port forward.`
}

// Run implements cli.Command.
func (c *S3Command) Run([]string) int { return cli.RunResultHelp }

// adminKeys reads the S3 stand-in's admin keys from the cluster.
func (m *Meta) adminKeys(ctx context.Context) (*config.File, *podidentity.Config, error) {
	f, cl, err := m.load()
	if err != nil {
		return nil, nil, err
	}
	if rerr := m.requireCluster(cl); rerr != nil {
		return nil, nil, rerr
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
	s, err := kc.CS.CoreV1().Secrets(stack.Namespace).Get(ctx, stack.PodIdentitySecret, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("reading the S3 keys (has kind-aws install run?): %w", err)
	}
	var pc podidentity.Config
	if err := json.Unmarshal(s.Data["config.json"], &pc); err != nil || pc.Admin == nil {
		return nil, nil, errors.New("the pod-identity Secret has no S3 admin keys")
	}
	return f, &pc, nil
}

// S3Target name a services instance, in place of the kind-aws
// cluster kind-aws.yml names.
type S3Target struct {
	Context   string `long:"context"`
	Namespace string `long:"namespace" short:"n"`
}

const s3InstanceUsage = `
  -context=<name>
    Work on a services instance (kind-aws services install) in the cluster
    of this kube context, in the kubeconfig -kubeconfig names (default:
    KUBECONFIG's files, else ~/.kube/config), which is only read. Needs
    -namespace, and takes no kind-aws.yml.

  -n, -namespace=<name>
    The instance's namespace. Needs -context.`

// s3Instance is the named services instance's S3 stand-in, nil when the
// options name none.
func (m *Meta) s3Instance(ctx context.Context, o S3Target) (*kube.Client, *stack.S3Access, error) {
	if o.Context == "" && o.Namespace == "" {
		return nil, nil, nil
	}
	if m.general.Config != "" {
		return nil, nil, usageError(errors.New("give -c for a kind-aws cluster, or -context and -namespace for a services " +
			"instance, not both"))
	}
	so := ServicesOptions{Kubeconfig: m.general.Kubeconfig, Context: o.Context, Namespace: o.Namespace}
	kc, err := so.client()
	if err != nil {
		return nil, nil, err
	}
	s, err := stack.InstanceS3(ctx, kc, o.Namespace)
	return kc, s, err
}

// S3SyncOptions are s3 sync's own options.
type S3SyncOptions struct {
	S3Target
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

  For a services instance, name it; the upload goes through a port forward
  opened for it:

    kind-aws s3 sync -context <ctx> -namespace <ns> ./data s3://<bucket>/data

{{general}}

Options:
` + s3InstanceUsage + `

  -workers=<n>
    Uploads at once. Default 16.
`)
}

// Run implements cli.Command.
func (c *S3SyncCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), true, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) != 2 {
		return c.usage(c.Name(), "want a directory and an s3://bucket/prefix URL")
	}
	bucket, prefix, err := s3sync.ParseURL(rest[1])
	if err != nil {
		return c.usage(c.Name(), err.Error())
	}
	s3c, stop, err := c.client(ctx())
	if err != nil {
		return c.result(err)
	}
	defer stop()
	up, skip, err := s3sync.SyncDir(ctx(), c.Out, s3c, rest[0], bucket, prefix, c.opts.Workers)
	c.UI.Output(fmt.Sprintf("%d uploaded, %d already there", up, skip))
	return c.result(err)
}

// client is an admin client for the kind-aws cluster's stand-in, or the
// named instance's, whose port forward stop ends.
func (c *S3SyncCommand) client(ctx context.Context) (s3c *s3.Client, stop func(), err error) {
	kc, s, err := c.s3Instance(ctx, c.opts.S3Target)
	if err != nil {
		return nil, nil, err
	}
	if s != nil {
		endpoint, stopForward, ferr := s.Forward(ctx, kc)
		if ferr != nil {
			return nil, nil, ferr
		}
		return s3sync.New(endpoint, s.Region, s.Admin.AccessKeyID, s.Admin.SecretAccessKey), stopForward, nil
	}
	f, pc, err := c.adminKeys(ctx)
	if err != nil {
		return nil, nil, err
	}
	return s3sync.New(stack.HostS3Endpoint(f), f.Region, pc.Admin.AccessKeyID, pc.Admin.SecretAccessKey),
		func() {}, nil
}

// S3EnvOptions are s3 env's own options.
type S3EnvOptions struct {
	S3Target
	LocalPort int32 `long:"local-port"`
}

// S3EnvCommand prints environment variables for the S3 stand-in.
type S3EnvCommand struct {
	Meta
	opts S3EnvOptions
}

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

  A services instance is not published on this machine: the lines are for a
  port forward, and the kubectl command that opens it is printed on stderr.
  Keep it running for as long as you use them:

    eval "$(kind-aws s3 env -context <ctx> -namespace <ns>)"

{{general}}

Options:
` + s3InstanceUsage + `

  -local-port=<port>
    The local port the instance's port forward listens on. Defaults to the
    stand-in's own port (s3.port).
`)
}

// Run implements cli.Command.
func (c *S3EnvCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, &c.opts, args); !ok {
		return ExitUsage
	}
	_, s, err := c.s3Instance(ctx(), c.opts.S3Target)
	if err != nil {
		return c.result(err)
	}
	if s != nil {
		local := c.opts.LocalPort
		if local == 0 {
			local = s.Port
		}
		output.Progress(c.Err, "keep this running: kubectl --context %s port-forward -n %s svc/s3 %d:%d",
			c.opts.Context, s.Namespace, local, s.Port)
		c.UI.Output(s3Exports(fmt.Sprintf("http://127.0.0.1:%d", local), s.Region, s.Admin))
		return 0
	}
	if c.opts.LocalPort != 0 {
		return c.usage(c.Name(), "-local-port is for a services instance (-context and -namespace)")
	}
	f, pc, err := c.adminKeys(ctx())
	if err != nil {
		return c.result(err)
	}
	c.UI.Output(s3Exports(stack.HostS3Endpoint(f), f.Region, *pc.Admin))
	return 0
}

// s3Exports are the shell lines that point AWS tools at endpoint.
func s3Exports(endpoint, region string, k podidentity.Keys) string {
	return fmt.Sprintf("export AWS_ENDPOINT_URL_S3=%s\nexport AWS_ACCESS_KEY_ID=%s\n"+
		"export AWS_SECRET_ACCESS_KEY=%s\nexport AWS_REGION=%s\nunset AWS_SESSION_TOKEN AWS_PROFILE",
		endpoint, k.AccessKeyID, k.SecretAccessKey, region)
}
