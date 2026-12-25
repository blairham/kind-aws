// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/stack"
)

// ClusterName is the cluster add-on's name.
const ClusterName = "kind-aws"

// ClusterOptions say what to make a cluster look like.
type ClusterOptions struct {
	// File is the cluster's kind-aws.yml, as [config.Parse] reads it.
	// Required.
	File *config.File
	// Image is kind-aws's own image, which the Pod Identity webhook and
	// agent and the ALB stand-in's router run from. The cluster's nodes must
	// be able to pull it: a release's ghcr.io/blairham/kind-aws:<version>,
	// or one the cluster's provider loaded. Required.
	Image string
}

// Cluster returns the add-ons that make a cluster EKS-shaped: Pod Identity,
// the STS stand-in, the gp2/gp3 storage classes, metrics-server, the
// cluster's own data services (the file's rds, elasticache, msk and s3
// sections, in kind-aws's namespace) and, as the file asks, the ECR and ALB
// stand-ins and GPU capacity. Install refuses with a
// [*cluster.UnsupportedError] what the session's cluster cannot carry: the
// ECR stand-in on a cluster with no registry its nodes pull from, the ALB
// stand-in where LoadBalancer Services get no address, and a node group the
// cluster does not have.
//
// The storage classes use the local-path provisioner (rancher.io/local-path),
// which kind and k3s run.
func Cluster(o ClusterOptions) addon.Addon {
	return &clusterAddon{opts: o, client: client}
}

type clusterAddon struct {
	client func(context.Context, cluster.Session) (*kube.Client, error)
	opts   ClusterOptions
}

func (*clusterAddon) Name() string { return ClusterName }

// check refuses options Install cannot act on, before anything is applied.
func (a *clusterAddon) check() error {
	var problems []string
	if a.opts.File == nil {
		problems = append(problems, "File is required")
	}
	if a.opts.Image == "" {
		problems = append(problems, "Image is required")
	}
	if len(problems) > 0 {
		return &cluster.OptionsError{Provider: ClusterName, Problems: problems}
	}
	return nil
}

// unsupported is what of f the cluster with caps cannot carry, as an
// UnsupportedError, or nil.
func unsupported(f *config.File, caps cluster.Capabilities) error {
	if f.ECR != nil && caps.Registry == nil {
		return &cluster.UnsupportedError{
			Provider: ClusterName,
			Op:       "ecr on a cluster whose nodes pull from no registry it offers",
		}
	}
	if f.LoadBalancer.ALB != nil && caps.LoadBalancer != cluster.LoadBalancerProvided {
		return &cluster.UnsupportedError{
			Provider: ClusterName,
			Op:       "loadBalancer.alb on a cluster whose LoadBalancer Services get no address",
		}
	}
	for _, g := range f.NodeGroups {
		if !slices.ContainsFunc(caps.NodeGroups, func(n cluster.NodeGroup) bool { return n.Name == g.Name }) {
			return &cluster.UnsupportedError{
				Provider: ClusterName,
				Op:       fmt.Sprintf("node group %s on a cluster that does not have it", g.Name),
			}
		}
	}
	return nil
}

// Install implements addon.Addon.
func (a *clusterAddon) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if err := unsupported(a.opts.File, s.Capabilities()); err != nil {
		return nil, err
	}
	c, err := a.client(ctx, s)
	if err != nil {
		return nil, err
	}
	if err := stack.RefuseLegacy(ctx, c.CS, a.opts.File.ClusterName()); err != nil {
		return nil, err
	}
	if err := stack.Install(
		ctx,
		io.Discard,
		c,
		a.opts.File,
		stack.Options{Image: a.opts.Image, ClusterLoadBalancer: true},
	); err != nil {
		return nil, err
	}
	return clusterStatus(ctx, c)
}

// Status implements addon.Addon.
func (a *clusterAddon) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	c, err := a.client(ctx, s)
	if err != nil {
		return nil, err
	}
	return clusterStatus(ctx, c)
}

// clusterStatus is installed once an install recorded its file, and ready
// once each of kind-aws's workloads in its namespace has its replicas.
func clusterStatus(ctx context.Context, c *kube.Client) (*addon.Status, error) {
	st := &addon.Status{Version: version()}
	_, err := c.CS.CoreV1().Secrets(stack.Namespace).Get(ctx, stack.ClusterConfigSecret, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return st, nil
	case err != nil:
		return nil, err
	}
	st.Installed = true
	ready, err := workloadsReady(ctx, c, stack.Namespace)
	if err != nil {
		return nil, err
	}
	st.Ready = ready
	return st, nil
}

// managedBy selects what kind-aws labeled as its own.
const managedBy = "app.kubernetes.io/managed-by=kind-aws"

// workloadsReady reports whether every Deployment, DaemonSet and
// StatefulSet kind-aws labeled in ns is ready, and there is at least one.
func workloadsReady(ctx context.Context, c *kube.Client, ns string) (bool, error) {
	sel := metav1.ListOptions{LabelSelector: managedBy}
	deps, err := c.CS.AppsV1().Deployments(ns).List(ctx, sel)
	if err != nil {
		return false, err
	}
	dss, err := c.CS.AppsV1().DaemonSets(ns).List(ctx, sel)
	if err != nil {
		return false, err
	}
	sts, err := c.CS.AppsV1().StatefulSets(ns).List(ctx, sel)
	if err != nil {
		return false, err
	}
	n := 0
	for _, d := range deps.Items {
		n++
		if d.Spec.Replicas != nil && d.Status.ReadyReplicas < *d.Spec.Replicas {
			return false, nil
		}
	}
	for _, d := range dss.Items {
		n++
		if d.Status.NumberReady < d.Status.DesiredNumberScheduled {
			return false, nil
		}
	}
	for _, s := range sts.Items {
		n++
		if s.Spec.Replicas != nil && s.Status.ReadyReplicas < *s.Spec.Replicas {
			return false, nil
		}
	}
	return n > 0, nil
}

// Uninstall implements addon.Addon. It refuses while a services instance
// other than the cluster's own remains ([stack.ErrInstancesRemain]).
func (a *clusterAddon) Uninstall(ctx context.Context, s cluster.Session) error {
	c, err := a.client(ctx, s)
	if err != nil {
		return err
	}
	return stack.Uninstall(ctx, io.Discard, c)
}
