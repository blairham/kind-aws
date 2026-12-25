// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/hashicorp/cli"
	"sigs.k8s.io/yaml"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
	"github.com/kindstack-io/kind-aws/addons/stack"
	"github.com/kindstack-io/kind-aws/internal/cluster"
)

// PodIdentityCommand is the parent of the pod-identity commands.
type PodIdentityCommand struct{ Meta }

// Synopsis implements cli.Command.
func (c *PodIdentityCommand) Synopsis() string {
	return "Create, delete and list Pod Identity associations on a running cluster"
}

// Help implements cli.Command.
func (c *PodIdentityCommand) Help() string {
	return `Usage: kind-aws pod-identity <subcommand> [options]

  EKS Pod Identity associations made at run time, as aws eks
  create-pod-identity-association, delete-pod-identity-association and
  list-pod-identity-associations make them on EKS. kind-aws.yml's
  podIdentity: associations are applied by install; these sit beside them
  and are treated the same way by the webhook, the agent, the S3 stand-in
  and RDS IAM database authentication. Install keeps them.

  An association names a namespace and service account of the cluster
  itself. A pod synced from a vcluster runs as the vcluster's host-side
  service account when the vcluster syncs service accounts to the host
  (sync.toHost.serviceAccounts.enabled), so its association names that one.`
}

// Run implements cli.Command.
func (c *PodIdentityCommand) Run([]string) int { return cli.RunResultHelp }

// PodIdentityTarget picks the cluster.
type PodIdentityTarget struct {
	Cluster string `long:"cluster"`
	Context string `long:"context"`
	JSON    bool   `long:"json"`
}

func podIdentityTargetUsage() string {
	return `
  -cluster=<name>
    The kind-aws cluster, reached through kind-aws's own kubeconfig as the
    other commands reach it. Without -cluster or -context, the cluster
    kind-aws.yml (-c) names.

  -context=<name>
    A kube context naming the cluster instead, in the kubeconfig -kubeconfig
    names (default: KUBECONFIG's files, else ~/.kube/config), which is only
    read. Your current context is never used or changed.

  -json
    Print the result as JSON, shaped as the EKS API's.`
}

// podIdentityClient is a client for the targeted cluster and its name.
func (m *Meta) podIdentityClient(t PodIdentityTarget) (*kube.Client, string, error) {
	if t.Cluster != "" && t.Context != "" {
		return nil, "", usageError(errors.New("give -cluster or -context, not both"))
	}
	if t.Context != "" {
		cfg, err := kube.ConfigForContext(m.general.Kubeconfig, t.Context)
		if err != nil {
			return nil, "", err
		}
		kc, err := kube.New(cfg)
		return kc, strings.TrimPrefix(t.Context, "kind-"), err
	}
	var cl *cluster.Cluster
	name := t.Cluster
	if name != "" {
		kcPath := m.general.Kubeconfig
		if kcPath == "" {
			kcPath = cluster.DefaultKubeconfig(name)
		}
		cl = cluster.New(&config.File{Name: name}, kcPath)
	} else {
		f, c, err := m.load()
		if err != nil {
			return nil, "", err
		}
		name, cl = f.Name, c
	}
	if err := m.requireCluster(cl); err != nil {
		return nil, "", err
	}
	if err := m.ensureContext(ctx(), cl); err != nil {
		return nil, "", err
	}
	cfg, err := kube.Config(cl.Kubeconfig())
	if err != nil {
		return nil, "", err
	}
	kc, err := kube.New(cfg)
	return kc, name, err
}

// associationJSON is an association as the EKS API describes one, plus
// whether it was made at run time.
type associationJSON struct {
	ClusterName    string `json:"clusterName"`
	Namespace      string `json:"namespace"`
	ServiceAccount string `json:"serviceAccount"`
	RoleARN        string `json:"roleArn"`
	AssociationARN string `json:"associationArn"`
	AssociationID  string `json:"associationId"`
	Runtime        bool   `json:"runtime"`
}

func describe(clusterName, region string, a podidentity.Association) associationJSON {
	account := ""
	if p := strings.Split(a.RoleARN, ":"); len(p) >= 5 {
		account = p[4]
	}
	return associationJSON{
		ClusterName: clusterName, Namespace: a.Namespace, ServiceAccount: a.ServiceAccount, RoleARN: a.RoleARN,
		AssociationARN: fmt.Sprintf("arn:aws:eks:%s:%s:podidentityassociation/%s/%s", region, account, clusterName, a.ID),
		AssociationID:  a.ID, Runtime: a.Runtime,
	}
}

// PodIdentityCreateOptions are pod-identity create's options.
type PodIdentityCreateOptions struct {
	PodIdentityTarget
	File           string   `long:"file"            short:"f"`
	Namespace      string   `long:"namespace"       short:"n"`
	ServiceAccount string   `long:"service-account"`
	RoleARN        string   `long:"role-arn"`
	S3Read         []string `long:"s3-read"`
	S3Write        []string `long:"s3-write"`
	RDSConnect     []string `long:"rds-connect"`
}

// association is the association the options declare.
func (o *PodIdentityCreateOptions) association() (config.Association, error) {
	if o.File != "" {
		if o.Namespace != "" || o.ServiceAccount != "" || o.RoleARN != "" ||
			len(o.S3Read)+len(o.S3Write)+len(o.RDSConnect) > 0 {
			return config.Association{}, usageError(
				errors.New("-f declares the whole association: give no other association flags"),
			)
		}
		b, err := os.ReadFile(filepath.Clean(o.File))
		if err != nil {
			return config.Association{}, err
		}
		var a config.Association
		if err := yaml.UnmarshalStrict(b, &a); err != nil {
			return a, fmt.Errorf("%s: %w", o.File, err)
		}
		return a, nil
	}
	a := config.Association{Namespace: o.Namespace, ServiceAccount: o.ServiceAccount, RoleARN: o.RoleARN}
	if len(o.S3Read)+len(o.S3Write) > 0 {
		a.S3 = &config.S3Access{Read: o.S3Read, Write: o.S3Write}
	}
	if len(o.RDSConnect) > 0 {
		a.RDS = &config.RDSAccess{Connect: o.RDSConnect}
	}
	return a, nil
}

// PodIdentityCreateCommand creates an association.
type PodIdentityCreateCommand struct {
	Meta
	opts PodIdentityCreateOptions
}

// Name is the command's name.
func (c *PodIdentityCreateCommand) Name() string { return cmdPICreate }

// Synopsis implements cli.Command.
func (c *PodIdentityCreateCommand) Synopsis() string {
	return "Associate a service account with a role (aws eks create-pod-identity-association)"
}

// Help implements cli.Command.
func (c *PodIdentityCreateCommand) Help() string {
	return helpText(`
Usage: kind-aws pod-identity create [options]

  Create a Pod Identity association: pods created from now on running as the
  service account get the role's credentials, allowed what the grants say.
  It returns once the webhook and the agent (and the S3 stand-in and RDS IAM
  instances, when it grants them anything) have rolled to it. It prints the
  association's id, a-..., as EKS does; a service account that already has
  an association is refused.

    kind-aws pod-identity create -cluster dev -namespace app \
      -service-account data-sync -role-arn arn:aws:iam::000000000000:role/data-sync \
      -s3-read my-bucket

  or, with one entry in kind-aws.yml's podIdentity: shape:

    kind-aws pod-identity create -cluster dev -f association.yml

{{general}}

Options:
` + podIdentityTargetUsage() + `

  -n, -namespace=<name>, -service-account=<name>, -role-arn=<arn>
    The service account and the role. Required unless -f is given.

  -s3-read=<bucket>, -s3-write=<bucket>
    S3 stand-in buckets the role may read, or read and write. Repeatable.

  -rds-connect=<arn>
    An rds-db:connect resource the role is granted,
    arn:aws:rds-db:<region>:<account>:dbuser:<resource-id>/<db-user>.
    Repeatable.

  -f, -file=<path>
    A YAML file with one association, as kind-aws.yml's podIdentity:
    entries are written (namespace, serviceAccount, roleArn, s3, rds).
`)
}

// Run implements cli.Command.
func (c *PodIdentityCreateCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), true, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	c.json = c.opts.JSON
	if len(rest) > 0 {
		return c.usage(c.Name(), "unexpected arguments: "+strings.Join(rest, " "))
	}
	a, err := c.opts.association()
	if err != nil {
		return c.usage(c.Name(), err.Error())
	}
	kc, name, err := c.podIdentityClient(c.opts.PodIdentityTarget)
	if err != nil {
		return c.result(err)
	}
	cfg, err := stack.ChangeAssociations(ctx(), c.Err, kc, stack.Create(a))
	if err != nil {
		return c.result(err)
	}
	as, ok := cfg.Find(a.Namespace, a.ServiceAccount)
	if !ok {
		return c.result(errors.New("the association is missing after its creation"))
	}
	d := describe(name, cfg.Region, *as)
	if c.opts.JSON {
		return c.printJSON(map[string]any{"association": d})
	}
	c.UI.Output(fmt.Sprintf("created %s: %s/%s -> %s", d.AssociationID, d.Namespace, d.ServiceAccount, d.RoleARN))
	return 0
}

// PodIdentityDeleteOptions are pod-identity delete's options.
type PodIdentityDeleteOptions struct {
	ID string `long:"association-id"`
	PodIdentityTarget
}

// PodIdentityDeleteCommand deletes an association.
type PodIdentityDeleteCommand struct {
	Meta
	opts PodIdentityDeleteOptions
}

// Name is the command's name.
func (c *PodIdentityDeleteCommand) Name() string { return cmdPIDelete }

// Synopsis implements cli.Command.
func (c *PodIdentityDeleteCommand) Synopsis() string {
	return "Delete an association (aws eks delete-pod-identity-association)"
}

// Help implements cli.Command.
func (c *PodIdentityDeleteCommand) Help() string {
	return helpText(`
Usage: kind-aws pod-identity delete [options] -association-id=<id>

  Delete an association that pod-identity create made. Running pods keep
  the credentials they hold until they expire, as on EKS; new requests for
  credentials are refused. One kind-aws.yml declares is refused: remove it
  there and run kind-aws install. An unknown id is an error.

{{general}}

Options:
` + podIdentityTargetUsage() + `

  -association-id=<id>
    The association, a-..., as create and list print it. Required.
`)
}

// Run implements cli.Command.
func (c *PodIdentityDeleteCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), true, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	c.json = c.opts.JSON
	if len(rest) > 0 || c.opts.ID == "" {
		return c.usage(c.Name(), "want -association-id")
	}
	kc, name, err := c.podIdentityClient(c.opts.PodIdentityTarget)
	if err != nil {
		return c.result(err)
	}
	var gone podidentity.Association
	var region string
	_, err = stack.ChangeAssociations(ctx(), c.Err, kc,
		func(now *podidentity.Config, runtime []config.Association) ([]config.Association, error) {
			if a, ok := now.FindID(c.opts.ID); ok {
				gone, region = *a, now.Region
			}
			return stack.Delete(c.opts.ID)(now, runtime)
		})
	if err != nil {
		return c.result(err)
	}
	d := describe(name, region, gone)
	if c.opts.JSON {
		return c.printJSON(map[string]any{"association": d})
	}
	c.UI.Output(fmt.Sprintf("deleted %s: %s/%s", d.AssociationID, d.Namespace, d.ServiceAccount))
	return 0
}

// PodIdentityListOptions are pod-identity list's options.
type PodIdentityListOptions struct {
	Namespace      string `long:"namespace"       short:"n"`
	ServiceAccount string `long:"service-account"`
	PodIdentityTarget
}

// PodIdentityListCommand lists the associations.
type PodIdentityListCommand struct {
	Meta
	opts PodIdentityListOptions
}

// Name is the command's name.
func (c *PodIdentityListCommand) Name() string { return cmdPIList }

// Synopsis implements cli.Command.
func (c *PodIdentityListCommand) Synopsis() string {
	return "List the associations (aws eks list-pod-identity-associations)"
}

// Help implements cli.Command.
func (c *PodIdentityListCommand) Help() string {
	return helpText(`
Usage: kind-aws pod-identity list [options]

  List the cluster's associations, kind-aws.yml's and pod-identity create's,
  optionally only those of a namespace or service account.

{{general}}

Options:
` + podIdentityTargetUsage() + `

  -n, -namespace=<name>, -service-account=<name>
    Only the associations of this namespace, or service account.
`)
}

// Run implements cli.Command.
func (c *PodIdentityListCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), true, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	c.json = c.opts.JSON
	if len(rest) > 0 {
		return c.usage(c.Name(), "unexpected arguments: "+strings.Join(rest, " "))
	}
	kc, name, err := c.podIdentityClient(c.opts.PodIdentityTarget)
	if err != nil {
		return c.result(err)
	}
	cfg, err := stack.Associations(ctx(), kc)
	if err != nil {
		return c.result(err)
	}
	list := filterAssociations(cfg, name, c.opts.Namespace, c.opts.ServiceAccount)
	if c.opts.JSON {
		return c.printJSON(map[string]any{"associations": list})
	}
	tw := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tNAMESPACE\tSERVICE ACCOUNT\tROLE\tFROM") //nolint:errcheck // Flush reports it
	for _, d := range list {
		from := "kind-aws.yml"
		if d.Runtime {
			from = "create"
		}
		row := []string{d.AssociationID, d.Namespace, d.ServiceAccount, d.RoleARN, from}
		_, _ = fmt.Fprintln(tw, strings.Join(row, "\t")) //nolint:errcheck // Flush reports it
	}
	return c.result(tw.Flush())
}

// filterAssociations are cfg's associations of a namespace and service
// account ("" for any), sorted by namespace and service account.
func filterAssociations(cfg *podidentity.Config, clusterName, ns, sa string) []associationJSON {
	list := []associationJSON{}
	for _, a := range cfg.Associations {
		if (ns == "" || a.Namespace == ns) && (sa == "" || a.ServiceAccount == sa) {
			list = append(list, describe(clusterName, cfg.Region, a))
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Namespace != list[j].Namespace {
			return list[i].Namespace < list[j].Namespace
		}
		return list[i].ServiceAccount < list[j].ServiceAccount
	})
	return list
}
