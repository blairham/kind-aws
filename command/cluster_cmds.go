// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-eks/internal/cluster"
	"github.com/blairham/kind-eks/internal/docker"
	"github.com/blairham/kind-eks/internal/kube"
	"github.com/blairham/kind-eks/internal/lb"
)

// DeleteCommand deletes the cluster and everything kind-eks ran beside it.
type DeleteCommand struct{ Meta }

// Name is the command's name.
func (c *DeleteCommand) Name() string { return cmdDelete }

// Synopsis implements cli.Command.
func (c *DeleteCommand) Synopsis() string {
	return "Delete the cluster, its load balancer proxies and its data"
}

// Help implements cli.Command.
func (c *DeleteCommand) Help() string {
	return helpText(`
Usage: kind-eks delete [options]

  Delete the kind cluster, the load balancer controller and every proxy it
  started. Everything in the cluster goes with it: the RDS and S3 stand-ins'
  data and every volume.

{{general}}
`)
}

// Run implements cli.Command.
func (c *DeleteCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, nil, args); !ok {
		return 1
	}
	f, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	if _, err := docker.Output(ctx(), "rm", "-f", lbControllerName(f.ClusterName())); err != nil {
		c.UI.Warn("load balancer controller: " + err.Error())
	}
	if out, err := docker.Output(
		ctx(),
		"ps",
		"-aq",
		"--filter",
		"label="+lb.LabelCluster+"="+f.ClusterName(),
	); err == nil {
		for _, id := range splitFields(string(out)) {
			if _, rerr := docker.Output(ctx(), "rm", "-f", id); rerr != nil {
				c.UI.Warn("load balancer proxy " + id + ": " + rerr.Error())
			}
		}
	}
	if err := cl.Delete(c.Out); err != nil {
		return c.result(err)
	}
	c.UI.Output("deleted kind cluster " + f.ClusterName())
	return 0
}

// LoadOptions are load's own options.
type LoadOptions struct {
	NodeGroups []string `long:"node-group"`
}

// LoadCommand loads docker images into the nodes.
type LoadCommand struct {
	Meta
	opts LoadOptions
}

// Name is the command's name.
func (c *LoadCommand) Name() string { return cmdLoad }

// Synopsis implements cli.Command.
func (c *LoadCommand) Synopsis() string {
	return "Load docker images into the nodes, in place of pulls from a private registry"
}

// Help implements cli.Command.
func (c *LoadCommand) Help() string {
	return helpText(`
Usage: kind-eks load [options] <image>...

  Copy images from docker into every node, under their own names, so pods
  that name them (an ECR reference, for one) start without pulling: their
  pull policy is IfNotPresent unless the tag is latest. Pull each image into
  docker first (for ECR: aws ecr get-login-password | docker login ...).
  Images already in a node at the same ID are skipped.

  With an ecr: section, prefer kind-eks push: pods then pull, as on EKS.

{{general}}

Options:

  -node-group=<name>
    Load only into this node group's nodes. Repeatable. Large images need
    only be where the pods that use them can run.
`)
}

// Run implements cli.Command.
func (c *LoadCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), true, &c.opts, args)
	if !ok {
		return 1
	}
	if len(rest) == 0 {
		return c.usage(c.Name(), "name at least one image")
	}
	_, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	var only []string
	if len(c.opts.NodeGroups) > 0 {
		if only, err = groupNodes(cl.Kubeconfig(), c.opts.NodeGroups); err != nil {
			return c.result(err)
		}
	}
	return c.result(cl.LoadImages(ctx(), c.Out, rest, only...))
}

// KubeconfigCommand prints the kubeconfig's path.
type KubeconfigCommand struct{ Meta }

// Name is the command's name.
func (c *KubeconfigCommand) Name() string { return cmdKubeconfig }

// Synopsis implements cli.Command.
func (c *KubeconfigCommand) Synopsis() string { return "Print the path of the cluster's kubeconfig" }

// Help implements cli.Command.
func (c *KubeconfigCommand) Help() string {
	return helpText(`
Usage: kind-eks kubeconfig [options]

  Print the path of the cluster's kubeconfig. Its context is kind-<name>.

    export KUBECONFIG=$(kind-eks kubeconfig)

{{general}}
`)
}

// Run implements cli.Command.
func (c *KubeconfigCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), true, nil, args); !ok {
		return 1
	}
	_, cl, err := c.load()
	if err != nil {
		return c.result(err)
	}
	c.UI.Output(cl.Kubeconfig())
	return 0
}

// VersionCommand prints the version.
type VersionCommand struct{ Meta }

// Name is the command's name.
func (c *VersionCommand) Name() string { return cmdVersion }

// Synopsis implements cli.Command.
func (c *VersionCommand) Synopsis() string { return "Print the version" }

// Help implements cli.Command.
func (c *VersionCommand) Help() string { return "Usage: kind-eks version" }

// Run implements cli.Command.
func (c *VersionCommand) Run([]string) int {
	c.UI.Output(appName + " " + Version)
	return 0
}

func splitFields(s string) []string { return strings.Fields(s) }

// groupNodes lists the nodes of the named node groups.
func groupNodes(kubeconfig string, groups []string) ([]string, error) {
	cfg, err := kube.Config(kubeconfig)
	if err != nil {
		return nil, err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return nil, err
	}
	nodes, err := kc.CS.CoreV1().Nodes().List(ctx(), metav1.ListOptions{
		LabelSelector: cluster.NodeGroupLabel + " in (" + strings.Join(groups, ",") + ")",
	})
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range nodes.Items {
		names = append(names, n.Name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no nodes in node group(s) %s", strings.Join(groups, ", "))
	}
	return names, nil
}
