// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"io"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/stack"
	"github.com/blairham/kind-aws/internal/cluster"
	"github.com/blairham/kind-aws/internal/lifecycle"
	"github.com/blairham/kind-aws/internal/output"
)

// InstallOptions are create's and install's own options.
type InstallOptions struct {
	Image string `long:"image"`
}

func installOptionsUsage() string {
	return `
  -image=<ref>
    kind-aws's own image, which runs the pod identity webhook and agent and
    the load balancer controller. It is pulled into docker if missing, then
    loaded into the nodes. Defaults to ghcr.io/blairham/kind-aws:<version>
    for a release, and kind-aws:dev (make image) for a development build.`
}

// CreateCommand creates the cluster and installs the add-ons.
type CreateCommand struct {
	Meta
	opts InstallOptions
}

// Name is the command's name.
func (c *CreateCommand) Name() string { return cmdCreate }

// Synopsis implements cli.Command.
func (c *CreateCommand) Synopsis() string {
	return "Create the EKS-shaped kind cluster (if missing) and install its add-ons"
}

// Help implements cli.Command.
func (c *CreateCommand) Help() string {
	return helpText(`
Usage: kind-aws create [options]

  Create the kind cluster kind-aws.yml describes, unless it exists: a control
  plane, plus a worker for each node in each node group, labeled
  eks.amazonaws.com/nodegroup=<group> with the group's labels and taints.
  Then install everything else the file asks for, as install does.

  Run it again at any time: an existing cluster is kept and the add-ons are
  re-applied.

General Options:
` + generalOptionsUsage() + `

Options:
` + installOptionsUsage())
}

// Run implements cli.Command.
func (c *CreateCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, &c.opts, args); !ok {
		return ExitUsage
	}
	f, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	if err := cl.Create(c.Out); err != nil {
		return c.result(err)
	}
	if err := c.ensureContext(ctx(), cl); err != nil {
		return c.result(err)
	}
	return c.result(install(ctx(), c.Out, f, cl, c.opts))
}

// InstallCommand installs the add-ons on the existing cluster.
type InstallCommand struct {
	Meta
	opts InstallOptions
}

// Name is the command's name.
func (c *InstallCommand) Name() string { return cmdInstall }

// Synopsis implements cli.Command.
func (c *InstallCommand) Synopsis() string {
	return "Install or update the add-ons on the existing cluster"
}

// Help implements cli.Command.
func (c *InstallCommand) Help() string {
	return helpText(`
Usage: kind-aws install [options]

  Apply every add-on kind-aws.yml asks for to its existing cluster, and wait
  for them to be ready:

    metrics-server   always, as on EKS (kubectl top, HPAs)
    storageClasses   each a class on kind's local-path provisioner
    nodeGroups gpus  nvidia.com/gpu advertised on the group's nodes
    rds              a MySQL per instance, and CoreDNS answering the real
                     endpoint name with it, so DB_HOST stays the same
    elasticache      a Valkey or Redis OSS primary (and its read replicas)
                     per replication group at its real endpoint names, with
                     TLS from the cluster's CA and the AUTH token as AWS
                     serves them
    msk              a Kafka broker pod per MSK broker (KRaft), each at its
                     real broker name, on the ports MSK opens: 9092
                     plaintext, 9094 TLS, 9096 SASL/SCRAM
    s3               an S3 API (SeaweedFS) with the buckets, published on
                     this machine; 'kind-aws s3 env' prints how to reach it
    ecr              a registry every node pulls the ECR registries' images
                     from, and nothing else; 'kind-aws push' fills it
    podIdentity      EKS Pod Identity: a webhook that gives pods running as
                     an associated service account EKS's environment and
                     token, and an agent at 169.254.170.23 that exchanges it
                     for the role's credentials (scoped to its buckets)
    loadBalancer     a controller serving LoadBalancer Services of the
                     listed classes: their ports are published on this
                     machine and the address written to their status

  Keys already issued are kept, so pods holding credentials keep working.

General Options:
` + generalOptionsUsage() + `

Options:
` + installOptionsUsage())
}

// Run implements cli.Command.
func (c *InstallCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, &c.opts, args); !ok {
		return ExitUsage
	}
	f, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	if err := c.requireCluster(cl); err != nil {
		return c.result(err)
	}
	if err := cl.Create(c.Out); err != nil { // rewrites the kubeconfig
		return c.result(err)
	}
	if err := c.ensureContext(ctx(), cl); err != nil {
		return c.result(err)
	}
	return c.result(install(ctx(), c.Out, f, cl, c.opts))
}

// install loads kind-aws's image, starts the load balancer controller and
// applies the add-ons (lifecycle.Install), then says how to reach them.
func install(ctx context.Context, w io.Writer, f *config.File, cl *cluster.Cluster, o InstallOptions) error {
	image := o.Image
	if image == "" {
		image = DefaultImage(Version)
	}
	kc, err := lifecycle.Install(ctx, w, f, cl, image)
	if err != nil {
		return err
	}
	output.Progress(
		w,
		"\ncluster %s is ready\n  kubeconfig: %s (context %s)",
		f.ClusterName(),
		cl.Kubeconfig(),
		f.Context(),
	)
	if f.S3 != nil {
		output.Progress(w, "  S3:         %s (eval \"$(kind-aws s3 env)\" for its admin keys)", stack.HostS3Endpoint(f))
	}
	if f.ECR != nil {
		output.Progress(w, "  ECR:        %s (kind-aws push <ecr image>, or docker push %s/<repo>:<tag>)",
			f.RegistryHost(), f.RegistryHost())
	}
	if f.LoadBalancer.ALB != nil {
		output.Progress(w, "  ALB:        Ingresses of class alb, on %s at their listen-ports", f.HostAddress())
	}
	if f.API != nil {
		api := stack.HostAPIEndpoint(f)
		output.Progress(w, "  AWS API:    %s (export AWS_ENDPOINT_URL=%s)", api, api)
	}
	return warnPorts(ctx, w, f, kc)
}

// ReleaseImage is where releases publish kind-aws's image.
const ReleaseImage = lifecycle.ReleaseImage

// DevImage is what make image builds and a development build uses.
const DevImage = lifecycle.DevImage

// DefaultImage is the image a build of version uses: the release's own for a
// release, the locally built kind-aws:dev for anything else (make image).
func DefaultImage(version string) string { return lifecycle.DefaultImage(version) }
