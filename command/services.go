// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/cli"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/stack"
	"github.com/kindstack-io/kind-aws/internal/eksaddon"
)

// ServicesCommand is the parent of the services commands.
type ServicesCommand struct{ Meta }

// Synopsis implements cli.Command.
func (c *ServicesCommand) Synopsis() string {
	return "Install the data services (RDS, ElastiCache, MSK, S3) into any cluster"
}

// Help implements cli.Command.
func (c *ServicesCommand) Help() string {
	return `Usage: kind-aws services <subcommand> [options]

  The services layer: the RDS, ElastiCache, MSK and S3 stand-ins alone,
  installed into any cluster (a plain kind cluster, k3s, a namespace of a
  shared dev EKS cluster) as an instance in a namespace. The first three
  answer at the endpoint names kind-aws.yml declares; S3 is reached at an
  endpoint URL of the instance's own, which services status prints. Its stand-ins, Secrets, Services and state live there,
  and it owns its own section of the CoreDNS block, so instances in other
  namespaces of the same cluster never clobber each other. Nodes, registry
  mirrors, load balancers and Pod Identity are never touched.

  The kube context is always named: the services commands never fall back
  to your current context, and never change it. A kind-aws cluster's own
  services are kind-aws install's, in its kind-aws namespace.`
}

// Run implements cli.Command.
func (c *ServicesCommand) Run([]string) int { return cli.RunResultHelp }

// ServicesOptions are the options every services command takes.
type ServicesOptions struct {
	Kubeconfig string `long:"kubeconfig"`
	Context    string `long:"context"`
	Namespace  string `long:"namespace"  short:"n"`
}

func servicesOptionsUsage(file bool) string {
	s := `
  -context=<name>
    The kube context of the cluster. Required.

  -n, -namespace=<name>
    The instance's namespace. Required. install creates it when missing.

  -kubeconfig=<path>
    The kubeconfig holding the context. Defaults to KUBECONFIG's files, else
    ~/.kube/config, as kubectl reads them. It is only read.`
	if file {
		s = `
  -f, -c, -config=<path>
    The kind-aws.yml whose rds, elasticache, msk and s3 sections to
    install, and whose podIdentity entries get static keys (below).
    Defaults to ./kind-aws.yml. Its other sections must parse but are
    ignored.
` + s
	}
	return s
}

// eksAddon names, by -eks-cluster and -eks-region, an EKS cluster whose
// managed CoreDNS add-on holds the instance's CoreDNS section (#43).
type eksAddon struct{ cluster, region string }

const eksAddonUsage = `

  -eks-cluster=<name>
    The EKS cluster this is, when its CoreDNS is EKS's managed add-on: the
    instance's section is then kept in the add-on's configuration values
    (its corefile key, beside any values already set) instead of the
    coredns ConfigMap, so an add-on update keeps it, OVERWRITE included.
    Needs AWS credentials (the SDK's usual chain: AWS_PROFILE, ~/.aws, ...)
    allowed eks:DescribeAddon, eks:UpdateAddon and eks:DescribeUpdate.

  -eks-region=<region>
    The EKS cluster's region. Defaults to the AWS configuration's.`

// setCorefileStore sets in.Corefile to the add-on the options name, and leaves
// it nil without -eks-cluster.
func (o eksAddon) setCorefileStore(in *stack.Instance) error {
	if o.cluster == "" {
		if o.region != "" {
			return usageError(errors.New("-eks-region needs -eks-cluster"))
		}
		return nil
	}
	a, err := eksaddon.New(ctx(), o.cluster, o.region)
	if err != nil {
		return err
	}
	in.Corefile = a
	return nil
}

// client is a kube client for the named context.
func (o *ServicesOptions) client() (*kube.Client, error) {
	if o.Context == "" {
		return nil, usageError(errors.New("-context is required: the services commands never use your current context"))
	}
	if o.Namespace == "" {
		return nil, usageError(errors.New("-namespace is required"))
	}
	cfg, err := kube.ConfigForContext(o.Kubeconfig, o.Context)
	if err != nil {
		return nil, err
	}
	return kube.New(cfg)
}

// ServicesInstallOptions are services install's options.
type ServicesInstallOptions struct {
	Config string `long:"config"         short:"c"`
	File   string `                      short:"f"`
	ServicesOptions
	ImageRegistry string   `long:"image-registry"`
	StorageClass  string   `long:"storage-class"`
	NodeSelector  []string `long:"node-selector"`
	Tolerations   []string `long:"toleration"`
	EKSCluster    string   `long:"eks-cluster"`
	EKSRegion     string   `long:"eks-region"`
}

// path is the config file named by -f or -config.
func (o *ServicesInstallOptions) path() string {
	if o.File != "" {
		return o.File
	}
	return o.Config
}

// instance is the Instance the options describe.
func (o *ServicesInstallOptions) instance() (stack.Instance, error) {
	in := stack.Instance{
		Namespace:     o.Namespace,
		ImageRegistry: o.ImageRegistry,
		StorageClass:  o.StorageClass,
	}
	for _, s := range o.NodeSelector {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return in, fmt.Errorf("-node-selector %q: want key=value", s)
		}
		if in.NodeSelector == nil {
			in.NodeSelector = map[string]string{}
		}
		in.NodeSelector[k] = v
	}
	for _, s := range o.Tolerations {
		t, err := stack.ParseToleration(s)
		if err != nil {
			return in, err
		}
		in.Tolerations = append(in.Tolerations, t)
	}
	return in, nil
}

// ServicesInstallCommand installs or updates an instance.
type ServicesInstallCommand struct {
	Meta
	opts ServicesInstallOptions
}

// Synopsis implements cli.Command.
func (c *ServicesInstallCommand) Synopsis() string {
	return "Install or update the data services as an instance in a namespace"
}

// Help implements cli.Command.
func (c *ServicesInstallCommand) Help() string {
	return strings.TrimSpace(`
Usage: kind-aws services install -context <ctx> -namespace <ns> [options]

  Install kind-aws.yml's rds, elasticache, msk and s3 sections into the
  namespace as one instance, and wait for them to be ready: each stand-in
  runs there, and CoreDNS answers each endpoint name the file declares with
  it, in the instance's own section of the managed block. Only those names
  are rewritten. A name another instance already rewrites is refused. A
  stand-in that is not ready within 5 minutes fails the install, which names
  each of its pods that is not and why: a container's reason and the end of
  its log once it has crashed, a Pending pod's latest warning, a refused
  create.

  S3 is not rewritten: a pod is pointed at it with AWS_ENDPOINT_URL_S3
  (services status prints the URL) and path-style addressing. Without Pod
  Identity, each podIdentity entry gets static keys in the kind-aws-iam
  Secret (<namespace>.<serviceAccount>.AWS_ACCESS_KEY_ID and
  .AWS_SECRET_ACCESS_KEY), with the entry's s3 and rds grants. The buckets
  are created through a port forward.

  TLS (ElastiCache transit encryption, MSK's TLS listeners, the RDS IAM
  proxy, RDS for PostgreSQL) comes from a CA of the instance's own, a
  namespaced cert-manager Issuer. The cluster's
  cert-manager is used when it has one; otherwise kind-aws installs its
  own, which needs cluster-wide rights. docs/rbac.yaml is the role an
  install needs otherwise.

  Run it again at any time to update the instance. From this machine, reach
  a stand-in through the API server: services status prints the
  port-forwards.

  On k3s, which applies its CoreDNS manifest again whenever the server
  starts, the section is instead a key of its own in the coredns-custom
  ConfigMap (kind-aws-<namespace>.override), which k3s imports and keeps.
  When CoreDNS is EKS's managed add-on, -eks-cluster keeps the section in
  the add-on's own configuration values, where an add-on update keeps it.
  Without it, install warns: an add-on update can
  overwrite the Corefile.

Options:
` + servicesOptionsUsage(true) + `

  -image-registry=<host[/path]>
    Pull the stand-ins' Docker Hub images through this registry instead:
    mysql:8.4 becomes <host[/path]>/library/mysql:8.4. For nodes that pull
    only through a mirror, such as an ECR pull-through cache.

  -storage-class=<name>
    The stand-ins' volumes' StorageClass. Defaults to the cluster's
    default class.

  -node-selector=<key=value>
    Run the stand-ins only on nodes with this label. Repeatable.

  -toleration=<key[=value]:Effect>
    Let the stand-ins run on nodes with this taint (key:Effect for any
    value, key alone for any effect, * for every taint). Repeatable.` + eksAddonUsage)
}

// Run implements cli.Command.
func (c *ServicesInstallCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdSvcInstall, false, &c.opts, args); !ok {
		return ExitUsage
	}
	in, err := c.opts.instance()
	if err != nil {
		return c.result(err)
	}
	if err = (eksAddon{c.opts.EKSCluster, c.opts.EKSRegion}).setCorefileStore(&in); err != nil {
		return c.result(err)
	}
	f, err := config.LoadServices(c.opts.path())
	if err != nil {
		return c.result(err)
	}
	kc, err := c.opts.client()
	if err != nil {
		return c.result(err)
	}
	if err := stack.InstallServices(ctx(), c.Out, kc, f, in); err != nil {
		return c.result(err)
	}
	c.UI.Output(fmt.Sprintf("\nservices instance %s is ready (context %s)", in.Namespace, c.opts.Context))
	return 0
}

// ServicesUninstallOptions are services uninstall's options.
type ServicesUninstallOptions struct {
	ServicesOptions
	EKSCluster string `long:"eks-cluster"`
	EKSRegion  string `long:"eks-region"`
}

// ServicesUninstallCommand removes an instance.
type ServicesUninstallCommand struct {
	Meta
	opts ServicesUninstallOptions
}

// Synopsis implements cli.Command.
func (c *ServicesUninstallCommand) Synopsis() string {
	return "Remove a services instance, its data and its CoreDNS section"
}

// Help implements cli.Command.
func (c *ServicesUninstallCommand) Help() string {
	return strings.TrimSpace(`
Usage: kind-aws services uninstall -context <ctx> -namespace <ns> [options]

  Remove the instance in the namespace: its CoreDNS section first, so its
  names stop resolving, then its stand-ins, their Secrets, Services,
  certificates and volumes (their data goes with them), its CA and its
  state. The namespace goes too when install created it. Other instances,
  their sections, and anything else in the namespace are left alone.

Options:
` + servicesOptionsUsage(false) + eksAddonUsage)
}

// Run implements cli.Command.
func (c *ServicesUninstallCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdSvcUninstall, false, &c.opts, args); !ok {
		return ExitUsage
	}
	kc, err := c.opts.client()
	if err != nil {
		return c.result(err)
	}
	var in stack.Instance
	err = (eksAddon{c.opts.EKSCluster, c.opts.EKSRegion}).setCorefileStore(&in)
	if err != nil {
		return c.result(err)
	}
	if err := stack.UninstallServices(ctx(), c.Out, kc, c.opts.Namespace, in.Corefile); err != nil {
		return c.result(err)
	}
	c.UI.Output("uninstalled services instance " + c.opts.Namespace)
	return 0
}

// ServicesStatusCommand reports an instance.
type ServicesStatusCommand struct {
	Meta
	opts ServicesStatusOptions
}

// ServicesStatusOptions are services status's options.
type ServicesStatusOptions struct {
	ServicesOptions
	JSON bool `long:"json"`
}

// Synopsis implements cli.Command.
func (c *ServicesStatusCommand) Synopsis() string {
	return "Show a services instance's stand-ins and the names CoreDNS rewrites for it"
}

// Help implements cli.Command.
func (c *ServicesStatusCommand) Help() string {
	return strings.TrimSpace(`
Usage: kind-aws services status -context <ctx> -namespace <ns> [options]

  Show the instance in the namespace: each stand-in and its readiness, the
  endpoint names its CoreDNS section rewrites, the S3 stand-in's endpoint
  and buckets, and the port-forwards that
  reach each stand-in from this machine through the API server. Works on a
  kind-aws cluster's own instance too (-namespace kind-aws).

  Exits 5 when a stand-in is not ready, or when a name the instance
  installed is missing from its CoreDNS section (as after an EKS add-on
  update overwrote the Corefile).

Options:
` + servicesOptionsUsage(false) + "\n" + jsonUsage)
}

// Run implements cli.Command.
func (c *ServicesStatusCommand) Run(args []string) int {
	if _, ok := c.Parse(cmdSvcStatus, false, &c.opts, args); !ok {
		return ExitUsage
	}
	c.json = c.opts.JSON
	kc, err := c.opts.client()
	if err != nil {
		return c.result(err)
	}
	s, err := stack.ServicesStatus(ctx(), kc, c.opts.Namespace)
	if err != nil {
		return c.result(err)
	}
	report := servicesReport(c.opts.Context, c.opts.Namespace, s)
	code := ExitOK
	if !report.Ready {
		code = ExitUnhealthy
	}
	if c.opts.JSON {
		c.printJSON(report)
		return code
	}
	c.printServicesStatus(report)
	return code
}

// printServicesStatus prints the report for people.
func (c *ServicesStatusCommand) printServicesStatus(r servicesStatusJSON) {
	c.UI.Output(fmt.Sprintf("services instance %s (context %s)", r.Namespace, r.Context))
	c.UI.Output("\nstand-ins:")
	for _, s := range r.StandIns {
		mark := "ready"
		if !s.Ready {
			mark = "NOT READY"
		}
		c.UI.Output(fmt.Sprintf("  %-12s %-40s %d/%d %s", s.Component, s.Kind+"/"+s.Name, s.ReadyPods, s.Want, mark))
	}
	if len(r.Rewrites)+len(r.Missing) > 0 { // S3 alone has none
		c.UI.Output("\ncoredns rewrites:")
	}
	for _, n := range r.Rewrites {
		c.UI.Output("  " + n)
	}
	for _, n := range r.Missing {
		c.UI.Output("  " + n + " MISSING (run services install again)")
	}
	if r.S3 != nil {
		c.UI.Output("\ns3 (AWS_ENDPOINT_URL_S3, path-style):\n  " + r.S3.Endpoint)
		for _, b := range r.S3.Buckets {
			c.UI.Output("  s3://" + b)
		}
	}
	if len(r.Forwards) > 0 {
		c.UI.Output("\nfrom this machine:")
		for _, f := range r.Forwards {
			c.UI.Output("  kubectl --context " + r.Context + " " + f)
		}
	}
	if r.Warning != "" {
		c.UI.Warn("\n" + r.Warning)
	}
}
