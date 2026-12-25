// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package cluster creates and deletes the kind cluster: one control plane and
// a worker per node in each node group, labeled and tainted as EKS labels
// and taints a managed node group's nodes.
package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	"sigs.k8s.io/kind/pkg/cluster"
	"sigs.k8s.io/kind/pkg/cluster/nodes"
	"sigs.k8s.io/kind/pkg/cluster/nodeutils"
	"sigs.k8s.io/kind/pkg/cmd"
	"sigs.k8s.io/yaml"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/internal/docker"
	"github.com/kindstack-io/kind-aws/internal/output"
)

// NodeGroupLabel is the label EKS puts on a managed node group's nodes.
const NodeGroupLabel = config.NodeGroupLabel

// Cluster is the kind cluster for one kind-aws.yml.
type Cluster struct {
	f          *config.File
	provider   *cluster.Provider
	kubeconfig string
}

// New returns the cluster for f, whose kubeconfig lives at kubeconfig.
func New(f *config.File, kubeconfig string) *Cluster {
	p := cluster.NewProvider(cluster.ProviderWithLogger(cmd.NewLogger()))
	return &Cluster{f: f, provider: p, kubeconfig: kubeconfig}
}

// NewQuiet is New with kind's own logging off: a library caller's cluster
// writes nothing to the process's streams.
func NewQuiet(f *config.File, kubeconfig string) *Cluster {
	return &Cluster{f: f, provider: cluster.NewProvider(), kubeconfig: kubeconfig}
}

// DefaultKubeconfig is where the cluster's kubeconfig is written when no path
// is given: never ~/.kube/config, so the current context never changes.
func DefaultKubeconfig(name string) string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "." // no home directory: beside the working directory
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "kind-aws", name, "kubeconfig")
}

// Kubeconfig is the path of the cluster's kubeconfig.
func (c *Cluster) Kubeconfig() string { return c.kubeconfig }

// Name is the kind cluster's name.
func (c *Cluster) Name() string { return c.f.ClusterName() }

// Exists reports whether the kind cluster exists.
func (c *Cluster) Exists() (bool, error) {
	names, err := c.provider.List()
	if err != nil {
		return false, err
	}
	return slices.Contains(names, c.f.ClusterName()), nil
}

// Create creates the cluster unless it exists, and (re)writes its kubeconfig.
func (c *Cluster) Create(w io.Writer) error {
	ok, err := c.Exists()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.kubeconfig), 0o700); err != nil {
		return err
	}
	if ok {
		output.Progress(w, "kind cluster %s exists; using it", c.f.ClusterName())
		return c.provider.ExportKubeConfig(c.f.ClusterName(), c.kubeconfig, false)
	}
	return c.create(w)
}

// reachWait bounds the check that the cluster's API server answers.
const reachWait = 5 * time.Second

// EnsureContext keeps the cluster's context current, as kind reports it now,
// when the cluster exists and its API server answers: in kind-aws's own
// kubeconfig (the one status, load, s3 and trust connect through) always,
// and in the user's kubeconfig (KUBECONFIG's, else ~/.kube/config) when user
// is set. Entries of the same names are replaced and the current context is
// left as it was. It writes to w only when it added or updated something, so
// every command that reaches the cluster can call it, before it builds a
// client: a context that went missing comes back, and one left pointing at
// an old port (docker restarted) is corrected.
func (c *Cluster) EnsureContext(ctx context.Context, w io.Writer, user bool) error {
	ok, err := c.Exists()
	if err != nil || !ok {
		return err
	}
	raw, ok := c.reachable(ctx)
	if !ok {
		return nil
	}
	return c.refresh(w, raw, user)
}

// refresh writes raw's context into kind-aws's own kubeconfig, and into the
// user's when user is set.
func (c *Cluster) refresh(w io.Writer, raw []byte, user bool) error {
	if err := refreshOwn(w, raw, c.kubeconfig); err != nil {
		return err
	}
	if !user {
		return nil
	}
	return mergeContext(w, raw, userKubeconfig())
}

// reachable returns the cluster's kubeconfig as kind reports it now, and
// whether the API server it names answers. A stopped control plane has no
// kubeconfig to report, and is not reachable either.
func (c *Cluster) reachable(ctx context.Context) ([]byte, bool) {
	s, err := c.provider.KubeConfig(c.f.ClusterName(), false)
	if err != nil {
		return nil, false
	}
	raw := []byte(s)
	cfg, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		return nil, false
	}
	cfg.Timeout = reachWait
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, reachWait)
	defer cancel()
	return raw, dc.RESTClient().Get().AbsPath("/version").Do(ctx).Error() == nil
}

func (c *Cluster) create(w io.Writer) error {
	cfg, err := KindConfig(c.f)
	if err != nil {
		return err
	}
	output.Progress(w, "creating kind cluster %s (%d nodes)", c.f.ClusterName(), len(cfg.Nodes))
	return c.provider.Create(c.f.ClusterName(),
		cluster.CreateWithV1Alpha4Config(cfg),
		cluster.CreateWithNodeImage(c.f.NodeImage),
		cluster.CreateWithKubeconfigPath(c.kubeconfig),
		cluster.CreateWithDisplayUsage(false),
		cluster.CreateWithDisplaySalutation(false),
	)
}

// Delete deletes the cluster (DeleteOwn), and its context from the user's
// kubeconfig, where create put it.
func (c *Cluster) Delete(w io.Writer) error {
	if err := c.DeleteOwn(w); err != nil {
		return err
	}
	return c.ForgetUserContext(w)
}

// ForgetUserContext removes the cluster's context from the user's kubeconfig
// (KUBECONFIG's, else ~/.kube/config), where create merged it.
func (c *Cluster) ForgetUserContext(w io.Writer) error {
	dest := userKubeconfig()
	removed, err := removeContext(dest, c.f.Context())
	if err != nil {
		return fmt.Errorf("removing the %s context from %s: %w", c.f.Context(), dest, err)
	}
	if removed {
		output.Progress(w, "removed context %s from %s", c.f.Context(), dest)
	}
	return nil
}

// DeleteOwn deletes the cluster and its context from kind-aws's own
// kubeconfig. It never reads or writes the user's.
func (c *Cluster) DeleteOwn(io.Writer) error {
	if err := c.provider.Delete(c.f.ClusterName(), c.kubeconfig); err != nil {
		return err
	}
	return forgetKubeconfig(c.kubeconfig, c.f.ClusterName())
}

// InternalKubeconfig is a kubeconfig that reaches the API server from a
// container on the kind network.
func (c *Cluster) InternalKubeconfig() (string, error) {
	return c.provider.KubeConfig(c.f.ClusterName(), true)
}

// KindConfig is the kind cluster configuration for f.
func KindConfig(f *config.File) (*v1alpha4.Cluster, error) {
	cfg := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{Kind: "Cluster", APIVersion: "kind.x-k8s.io/v1alpha4"},
		Nodes: []v1alpha4.Node{{
			Role: v1alpha4.ControlPlaneRole,
			// Workloads run here when there are no node groups, so it is
			// placed like a node too: the region's first zone.
			Labels: topologyLabels(f.RegionName(), config.DefaultZones(f.RegionName())[0], config.DefaultInstanceType),
		}},
		// Always, so an ecr: section added later needs no new cluster.
		ContainerdConfigPatches: []string{containerdRegistryConfig},
	}
	for _, g := range f.NodeGroups {
		zones := f.GroupZones(g)
		var patches []string
		if len(g.Taints) > 0 {
			p, err := joinTaints(g.Taints)
			if err != nil {
				return nil, err
			}
			patches = append(patches, p)
		}
		for i := range g.Count {
			// In turn round the zones, as EKS spreads a group over its
			// subnets; the file's own labels win.
			labels := topologyLabels(f.RegionName(), zones[i%len(zones)], g.Type())
			labels[NodeGroupLabel] = g.Name
			maps.Copy(labels, g.Labels)
			cfg.Nodes = append(cfg.Nodes, v1alpha4.Node{
				Role:                 v1alpha4.WorkerRole,
				Labels:               labels,
				KubeadmConfigPatches: patches,
			})
		}
	}
	for i := range cfg.Nodes {
		for _, p := range f.HostMounts {
			cfg.Nodes[i].ExtraMounts = append(cfg.Nodes[i].ExtraMounts, v1alpha4.Mount{HostPath: p, ContainerPath: p})
		}
	}
	v1alpha4.SetDefaultsCluster(cfg)
	return cfg, nil
}

// joinTaints is the kubeadm patch that registers a worker with taints.
func joinTaints(taints []config.Taint) (string, error) {
	type taint struct {
		Key    string `json:"key"`
		Value  string `json:"value,omitempty"`
		Effect string `json:"effect"`
	}
	ts := make([]taint, 0, len(taints))
	for _, t := range taints {
		ts = append(ts, taint(t))
	}
	b, err := yaml.Marshal(map[string]any{
		"kind":             "JoinConfiguration",
		"nodeRegistration": map[string]any{"taints": ts},
	})
	return string(b), err
}

// Nodes lists the cluster's node containers.
func (c *Cluster) Nodes() ([]nodes.Node, error) {
	return c.provider.ListInternalNodes(c.f.ClusterName())
}

// LoadImages copies docker images into the nodes (all of them when only is
// empty, else the named ones), so pods whose image is one of them start
// without pulling (the pull policy is IfNotPresent).
func (c *Cluster) LoadImages(ctx context.Context, w io.Writer, images []string, only ...string) error {
	all, err := c.Nodes()
	if err != nil {
		return err
	}
	ns, err := pick(all, only)
	if err != nil {
		return err
	}
	sort.Slice(ns, func(i, j int) bool { return ns[i].String() < ns[j].String() })
	arch := docker.ServerArch(ctx)
	for _, image := range images {
		id := docker.ImageID(ctx, image)
		if id == "" {
			return fmt.Errorf("docker has no image %s: pull or build it first", image)
		}
		for _, n := range ns {
			if nodeHas(n, image, id) {
				continue
			}
			output.Progress(w, "loading %s into %s", image, n)
			if err := loadInto(ctx, n, image, arch); err != nil {
				return err
			}
		}
	}
	return nil
}

// pick is the nodes named in only, or all of them when only is empty.
func pick(all []nodes.Node, only []string) ([]nodes.Node, error) {
	if len(only) == 0 {
		return all, nil
	}
	var ns []nodes.Node
	for _, n := range all {
		if slices.Contains(only, n.String()) {
			ns = append(ns, n)
		}
	}
	if len(ns) == 0 {
		return nil, fmt.Errorf("no node among %v", only)
	}
	return ns, nil
}

// nodeHas reports whether a node holds the image at docker's ID. A node
// that cannot say is treated as not having it, so the image is loaded.
func nodeHas(n nodes.Node, image, id string) bool {
	have, err := nodeutils.ImageID(n, image)
	return err == nil && have != "" && strings.HasSuffix(id, strings.TrimPrefix(have, "sha256:"))
}

func loadInto(ctx context.Context, n nodes.Node, image, arch string) error {
	r, wait, err := docker.Save(ctx, image, arch)
	if err != nil {
		return err
	}
	loadErr := nodeutils.LoadImageArchive(n, r)
	// Close before waiting: if the load stopped early, docker save is blocked
	// writing to this pipe and would never exit.
	if cerr := r.Close(); cerr != nil && loadErr == nil {
		loadErr = cerr
	}
	if werr := wait(); werr != nil {
		return werr
	}
	if loadErr != nil {
		return fmt.Errorf("loading %s into %s: %w", image, n, loadErr)
	}
	return nil
}

// forgetKubeconfig removes the kubeconfig kind-aws keeps for a deleted
// cluster, and its directory once nothing else is in it. kind's delete only
// takes the cluster's entries out of the file, leaving an empty one behind
// (kind-aws#129). A kubeconfig the user named (-kubeconfig) is theirs, and
// only kind's own edit to it is made.
func forgetKubeconfig(path, name string) error {
	if path != DefaultKubeconfig(name) {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Anything else there was not kind-aws's to delete, so only an empty
	// directory goes.
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case len(entries) > 0:
		return nil
	}
	return os.Remove(dir)
}

// topologyLabels are the well-known labels a node on EKS carries for its
// placement and size, which topology spread constraints, zone-aware
// clients and node selectors read.
func topologyLabels(region, zone, instanceType string) map[string]string {
	return map[string]string{
		corev1.LabelTopologyRegion:     region,
		corev1.LabelTopologyZone:       zone,
		corev1.LabelInstanceTypeStable: instanceType,
	}
}
