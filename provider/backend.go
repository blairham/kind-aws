// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/blairham/cluster-providers/cluster"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	kindcluster "sigs.k8s.io/kind/pkg/cluster"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/stack"
	kacluster "github.com/blairham/kind-aws/internal/cluster"
	"github.com/blairham/kind-aws/internal/lifecycle"
)

// backend is what the provider does to kind and docker; tests replace it.
type backend interface {
	// List names the kind clusters.
	List() ([]string, error)
	// Create makes the kind cluster f describes, writing its kubeconfig to
	// kubeconfig, and installs kind-aws's add-ons from image.
	Create(ctx context.Context, f *config.File, kubeconfig, image string) error
	// Install installs the add-ons on the existing cluster.
	Install(ctx context.Context, f *config.File, kubeconfig, image string) error
	// Delete deletes the cluster, its kubeconfig and the containers beside
	// it.
	Delete(ctx context.Context, f *config.File, kubeconfig string) error
	// Kubeconfig is the cluster's kubeconfig as kind reports it now, so a
	// moved API server port is followed.
	Kubeconfig(name string) ([]byte, error)
	// Client connects to the cluster with kubeconfig.
	Client(kubeconfig []byte) (*kube.Client, error)
	// ListNodes names the cluster's node containers, the control plane
	// first, then the workers sorted.
	ListNodes(name string) ([]string, error)
}

// kindBackend is the real backend: the kind library and internal/lifecycle,
// writing nothing to the process's streams.
type kindBackend struct{}

func (kindBackend) List() ([]string, error) { return kindcluster.NewProvider().List() }

func (kindBackend) ListNodes(name string) ([]string, error) {
	ns, err := kindcluster.NewProvider().ListNodes(name)
	if err != nil {
		return nil, err
	}
	var control, workers []string
	for _, n := range ns {
		role, rerr := n.Role()
		if rerr != nil {
			return nil, rerr
		}
		if role == "control-plane" {
			control = append(control, n.String())
		} else {
			workers = append(workers, n.String())
		}
	}
	slices.Sort(control)
	slices.Sort(workers)
	return append(control, workers...), nil
}

func (kindBackend) Create(ctx context.Context, f *config.File, kubeconfig, image string) error {
	cl := kacluster.NewQuiet(f, kubeconfig)
	if err := cl.Create(io.Discard); err != nil {
		return err
	}
	_, err := lifecycle.Install(ctx, io.Discard, f, cl, image)
	return err
}

func (kindBackend) Install(ctx context.Context, f *config.File, kubeconfig, image string) error {
	cl := kacluster.NewQuiet(f, kubeconfig)
	if err := cl.Create(io.Discard); err != nil { // rewrites the kubeconfig
		return err
	}
	_, err := lifecycle.Install(ctx, io.Discard, f, cl, image)
	return err
}

func (kindBackend) Delete(ctx context.Context, f *config.File, kubeconfig string) error {
	var warnings []error
	err := lifecycle.Delete(ctx, io.Discard, func(m string) { warnings = append(warnings, errors.New(m)) }, f,
		kacluster.NewQuiet(f, kubeconfig))
	if err != nil {
		return err
	}
	if warnings != nil {
		return fmt.Errorf("the cluster is deleted, but not everything beside it: %w", errors.Join(warnings...))
	}
	return nil
}

func (kindBackend) Kubeconfig(name string) ([]byte, error) {
	s, err := kindcluster.NewProvider().KubeConfig(name, false)
	return []byte(s), err
}

func (kindBackend) Client(kubeconfig []byte) (*kube.Client, error) {
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	if cfg.Insecure {
		return nil, &cluster.InsecureError{Provider: Name()}
	}
	return kube.New(cfg)
}

// connection is a running cluster as connect read it.
type connection struct {
	client *kube.Client
	// installed is the kind-aws.yml the cluster's last install applied; nil
	// when no install finished (or kind-aws never installed it).
	installed  *config.File
	kubeconfig []byte
	info       cluster.Info
}

// connect reads a running cluster: its kubeconfig, its ID, the file its
// last install applied and the capabilities that file gives it.
func (p *provider) connect(ctx context.Context, ref cluster.Ref) (*connection, error) {
	if _, err := p.file(ref); err != nil {
		return nil, err
	}
	ok, err := p.exists(ref.Name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &cluster.NotFoundError{Provider: Name(), Ref: ref}
	}
	owner, err := p.owner(ref.Name)
	if err != nil {
		return nil, err
	}
	kc, err := p.b.Kubeconfig(ref.Name)
	if err != nil {
		return nil, fmt.Errorf("kind-aws: the kubeconfig of %q: %w", ref.Name, err)
	}
	c, err := p.b.Client(kc)
	if err != nil {
		return nil, fmt.Errorf("kind-aws: cluster %q: %w", ref.Name, err)
	}
	ns, err := c.CS.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("kind-aws: cluster %q: reading its ID: %w", ref.Name, err)
	}
	installed, err := installedFile(ctx, c)
	if errors.Is(err, errNotInstalled) {
		installed, err = nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("kind-aws: cluster %q: %w", ref.Name, err)
	}
	return &connection{
		client:     c,
		installed:  installed,
		kubeconfig: kc,
		info: cluster.Info{
			Ref:          ref,
			Provider:     Name(),
			ID:           string(ns.UID),
			Owner:        owner,
			Capabilities: capabilities(installed),
		},
	}, nil
}

// errNotInstalled means no kind-aws install finished on the cluster.
const errNotInstalled = installError("kind-aws has not finished installing it")

type installError string

func (e installError) Error() string { return string(e) }

// installedFile is the file the cluster's last install applied, or
// errNotInstalled when none finished: no kind-aws namespace, or no saved
// config in it.
func installedFile(ctx context.Context, c *kube.Client) (*config.File, error) {
	if _, err := c.CS.CoreV1().
		Secrets(stack.Namespace).
		Get(ctx, stack.ClusterConfigSecret, metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errNotInstalled
		}
		return nil, err
	}
	return stack.InstalledConfig(ctx, c)
}
