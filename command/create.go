// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/blairham/kind-aws/internal/addons"
	"github.com/blairham/kind-aws/internal/cluster"
	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/docker"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/lb"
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
		return 1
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
		return 1
	}
	f, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	ok, err := cl.Exists()
	if err != nil {
		return c.result(err)
	}
	if !ok {
		return c.result(fmt.Errorf("kind cluster %s does not exist: run %s create", f.ClusterName(), c.appName()))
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
// applies the add-ons.
func install(ctx context.Context, w io.Writer, f *config.File, cl *cluster.Cluster, o InstallOptions) error {
	if err := f.ValidateSecrets(); err != nil {
		return err
	}
	cfg, err := kube.Config(cl.Kubeconfig())
	if err != nil {
		return err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return err
	}
	if legacy := addons.RefuseLegacy(ctx, kc.CS, f.ClusterName()); legacy != nil {
		return legacy
	}
	image := o.Image
	if image == "" {
		image = DefaultImage(Version)
	}
	id, err := ensureImage(ctx, w, image)
	if err != nil {
		return err
	}
	if err := cl.LoadImages(ctx, w, []string{image}); err != nil {
		return err
	}
	if err := startLBController(ctx, w, f, cl, image, id); err != nil {
		return err
	}
	if err := addons.Install(ctx, w, kc, f, addons.Options{Image: image, ImageID: id}); err != nil {
		return err
	}
	if err := mirrorRegistries(ctx, w, f, cl, kc); err != nil {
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
		output.Progress(w, "  S3:         %s (eval \"$(kind-aws s3 env)\" for its admin keys)", addons.HostS3Endpoint(f))
	}
	if f.ECR != nil {
		output.Progress(w, "  ECR:        %s (kind-aws push <ecr image>, or docker push %s/<repo>:<tag>)",
			f.RegistryHost(), f.RegistryHost())
	}
	if f.LoadBalancer.ALB != nil {
		output.Progress(w, "  ALB:        Ingresses of class alb, on %s at their listen-ports", f.HostAddress())
	}
	return warnPorts(ctx, w, f, kc)
}

// mirrorRegistries points every node's containerd at the ECR stand-in for
// the mirrored hosts, or removes the mirrors when there is no ecr: section.
func mirrorRegistries(ctx context.Context, w io.Writer, f *config.File, cl *cluster.Cluster, kc *kube.Client) error {
	if f.ECR == nil {
		return cl.MirrorRegistries(w, "", nil)
	}
	server, err := addons.RegistryEndpoint(ctx, kc, f)
	if err != nil {
		return err
	}
	return cl.MirrorRegistries(w, server, f.MirroredHosts())
}

// ReleaseImage is where releases publish kind-aws's image.
const ReleaseImage = "ghcr.io/blairham/kind-aws"

// DefaultImage is the image a build of version uses: the release's own for a
// release, the locally built kind-aws:dev for anything else (make image).
func DefaultImage(version string) string {
	v := strings.TrimPrefix(version, "v")
	if !releaseVersion.MatchString(v) {
		return DevImage
	}
	return ReleaseImage + ":" + v
}

// DevImage is what make image builds and a development build uses.
const DevImage = "kind-aws:dev"

// releaseVersion is a release's version: X.Y.Z, no prerelease or build part.
var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// ensureImage returns the image's docker ID, pulling a published image that
// docker does not have. A local-only image (kind-aws:dev) is never pulled.
func ensureImage(ctx context.Context, w io.Writer, image string) (string, error) {
	if id := docker.ImageID(ctx, image); id != "" {
		return id, nil
	}
	if !strings.Contains(image, "/") {
		return "", fmt.Errorf("docker has no image %s: build it with 'make image' (or pass -image)", image)
	}
	output.Progress(w, "pulling %s", image)
	if _, err := docker.Output(ctx, "pull", image); err != nil {
		return "", err
	}
	if id := docker.ImageID(ctx, image); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("pulled %s but docker does not report it", image)
}

// lbControllerName is the controller's container.
func lbControllerName(name string) string { return "kind-aws-lb-controller-" + name }

// legacyLBControllerName is lbControllerName before the rename, which delete
// still removes.
func legacyLBControllerName(name string) string { return "kind-eks-lb-controller-" + name }

// startLBController (re)starts the load balancer controller's container
// when its configuration or image changed.
func startLBController(ctx context.Context, w io.Writer, f *config.File, cl *cluster.Cluster, image, id string) error {
	kc, err := cl.InternalKubeconfig()
	if err != nil {
		return err
	}
	args := []string{
		cmdLBController, "-cluster=" + f.ClusterName(), "-image=" + image, "-address=" + f.LoadBalancer.Address,
	}
	for _, cls := range f.Classes() {
		args = append(args, "-class="+cls)
	}
	if f.LoadBalancer.Default {
		args = append(args, "-default")
	}
	sum := sha256.Sum256([]byte(strings.Join(append(args, id, kc), "\x00")))
	hash := hex.EncodeToString(sum[:8])
	name := lbControllerName(f.ClusterName())
	if out, ierr := docker.Output(
		ctx,
		"inspect",
		"--format",
		`{{index .Config.Labels "kind-aws.spec"}} {{.State.Running}}`,
		name,
	); ierr == nil {
		if strings.TrimSpace(string(out)) == hash+" true" {
			return nil
		}
		if _, rerr := docker.Output(ctx, "rm", "-f", name); rerr != nil {
			return rerr
		}
	}
	output.Progress(w, "starting the load balancer controller (%s)", strings.Join(f.Classes(), ", "))
	run := []string{
		"run", "-d", "--name", name, "--network", "kind", "--restart", "unless-stopped", "--user", "0:0",
		"--label", lb.LabelCluster + "-controller=" + f.ClusterName(), "--label", "kind-aws.spec=" + hash,
		"-v", "/var/run/docker.sock:/var/run/docker.sock",
		"-e", "KIND_AWS_KUBECONFIG=" + kc,
		image,
	}
	_, err = docker.Output(ctx, append(run, args...)...)
	return err
}
