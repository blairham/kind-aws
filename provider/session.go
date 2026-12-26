// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/addons/stack"
)

// session is a connection to a kind-aws cluster. A kind cluster's API server
// is published on this machine, so it holds nothing to release.
type session struct {
	cl         engine.Cluster
	kubeconfig []byte
	caps       cluster.Capabilities
	nodes      func(name string) ([]string, error)
}

func (s *session) Cluster() engine.Cluster { return s.cl }

// Kubeconfig returns a copy of the cluster's kubeconfig, one context.
func (s *session) Kubeconfig(context.Context) ([]byte, error) { return slices.Clone(s.kubeconfig), nil }

func (s *session) Capabilities() cluster.Capabilities { return s.caps }

// Host is false: a kind-aws cluster is not layered.
func (*session) Host() (cluster.Session, bool) { return nil, false }

// Names is nil: a kind-aws cluster is not layered.
func (*session) Names() cluster.NameMap { return nil }

// Close holds nothing to release.
func (*session) Close() error { return nil }

// Nodes implements cluster.NodeAccess: a kind-aws cluster's nodes are kind
// containers, on docker's kind network.
func (s *session) Nodes(context.Context) (*cluster.Nodes, error) {
	names, err := s.nodes(s.cl.Name)
	if err != nil {
		return nil, fmt.Errorf("kind-aws: listing the nodes of %q: %w", s.cl.Name, err)
	}
	return &cluster.Nodes{Runtime: "docker", Network: "kind", Names: names}, nil
}

var _ cluster.NodeAccess = (*session)(nil)

// Open connects to a running cluster.
func (p *provider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	c, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &session{
		cl:         engine.Cluster{Provider: Name(), Name: ref.Name, ID: c.info.ID},
		kubeconfig: slices.Clone(c.kubeconfig),
		caps:       c.info.Capabilities,
		nodes:      p.b.ListNodes,
	}, nil
}

// Describe adds the server, version and nodes, and kind-aws's own facts:
// the region and the image its add-ons run.
func (p *provider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	c, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	d := &cluster.Description{Info: c.info}
	if c.client.Rest != nil {
		d.Server = c.client.Rest.Host
	}
	v, err := c.client.CS.Discovery().ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("kind-aws: cluster %q: the server version: %w", ref.Name, err)
	}
	d.Version = v.GitVersion
	nodes, err := c.client.CS.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("kind-aws: cluster %q: listing nodes: %w", ref.Name, err)
	}
	for _, n := range nodes.Items {
		var roles []string
		for k := range n.Labels {
			if role, ok := strings.CutPrefix(k, "node-role.kubernetes.io/"); ok && role != "" {
				roles = append(roles, role)
			}
		}
		sort.Strings(roles)
		d.Nodes = append(d.Nodes, cluster.Node{Name: n.Name, Labels: n.Labels, Roles: roles})
	}
	if f := c.installed; f != nil {
		d.Details = append(d.Details, cluster.Detail{Name: "region", Value: f.RegionName()})
		if image, ierr := stack.InstalledImage(ctx, c.client); ierr == nil && image != "" {
			d.Details = append(d.Details, cluster.Detail{Name: "image", Value: image})
		}
	} else {
		d.Details = append(d.Details, cluster.Detail{Name: "add-ons", Value: "not installed"})
	}
	return d, nil
}
