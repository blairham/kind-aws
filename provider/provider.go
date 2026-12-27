// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package provider is kind-aws as a cluster provider for
// github.com/blairham/cluster-providers: an EKS-shaped kind cluster (node
// groups with EKS's labels, Pod Identity, the load balancer and ALB
// stand-ins, the ECR stand-in) made, found, granted to and deleted through
// that module's contract. Register it with the others a program ships:
//
//	reg := cluster.NewRegistry()
//	_ = reg.Register(provider.Driver())
//
// A cluster is the one `kind-aws create` makes from [Options.Config] (a
// kind-aws.yml; empty means every default), named by the ref rather than the
// file. Workload identity is EKS Pod Identity: [cluster.Provider.Grant]
// makes a runtime association, as `kind-aws pod-identity create` does, so
// the grant contract behaves as it will on EKS. The webhook fails closed.
//
// Ownership is a record under [cluster.Settings.StateDir], written before a
// cluster is created, so a creation that fails halfway still leaves a cluster
// Delete can remove; an owned cluster whose add-ons never finished installing
// is installed by the next Ensure. A kind cluster with no record from this
// caller (one `kind-aws create` made, or another tool's) is never deleted,
// and is adopted only when asked. The cluster's kubeconfig is written under
// StateDir, never merged into the caller's, and the current context is never
// changed.
//
// Two departures from cluster-providers' rules, the ones its kind provider
// documents, for the same reasons:
//
//   - The kind library and the docker commands kind-aws runs (loading its
//     image, the load balancer controller beside the nodes) use the
//     environment of the program that embeds this package, which is how
//     DOCKER_HOST and the like reach the runtime. [cluster.Settings.Env] is
//     not applied to them. It is what ${VAR} in the file's passwords expands
//     from; the process environment is never read for that.
//   - Creating the kind cluster cannot be interrupted midway, because the
//     kind library's create takes no context. A canceled context makes
//     Ensure return at once with the context's error; the cluster it was
//     making is already marked as owned, so Delete removes it.
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blairham/cluster-providers/cluster"

	"github.com/blairham/kind-aws/addons/config"
)

// Name returns the provider's registered name: "kind-aws".
func Name() string { return "kind-aws" }

// Options configure the clusters the provider makes.
type Options struct {
	// Config is a kind-aws.yml for the clusters the provider makes: region,
	// node groups, load balancer classes, ALB, ECR, S3 and data services.
	// Its name: is ignored; the ref names the cluster. Empty means every
	// default.
	Config string `yaml:"config" long:"config" value-name:"FILE" description:"kind-aws.yml for the cluster (default: every default)"`
	// Image is kind-aws's own image, which runs the Pod Identity webhook and
	// agent and the load balancer controller. Empty means the release image
	// of the kind-aws version this program was built with, or kind-aws:dev
	// for an untagged build (make image builds it).
	Image string `yaml:"image" long:"image" value-name:"REF" description:"kind-aws image for the add-ons"`
	// ClusterOnly leaves the Config's data services (its rds, elasticache,
	// msk and s3 sections and the podIdentity grants on them) out of the
	// cluster's own instance, for a caller that installs them into its own
	// namespace with the addons module's Services, as kind-compose does.
	ClusterOnly bool `yaml:"clusterOnly" long:"cluster-only" description:"leave the data services out of the cluster's own instance"`
	// Mounts are host directories mounted on every node at the same path,
	// fixed when the cluster is made. The Config's mountHome: adds the home
	// directory. Each must be an absolute path.
	Mounts []string `yaml:"mounts" long:"mount" value-name:"DIR" description:"host directory to mount on every node at the same path (repeatable)"`
}

// Driver returns the driver that registers the provider.
func Driver() cluster.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return Name() }
func (driver) Options() any { return &Options{} }

func (driver) Open(_ context.Context, options any, s cluster.Settings) (cluster.Provider, error) {
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{fmt.Sprintf("options are %T, want *provider.Options", options)},
		}
	}
	return New(*o, s)
}

// New returns the provider. Settings need an owner and a StateDir, which
// must be an absolute path. A Config that does not load is an
// [*cluster.OptionsError].
func New(o Options, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	var problems []string
	switch {
	case s.StateDir == "":
		problems = append(problems, "the kind-aws provider needs a state directory for ownership records and kubeconfigs")
	case !filepath.IsAbs(s.StateDir):
		problems = append(problems, fmt.Sprintf("state directory %q is not an absolute path", s.StateDir))
	}
	var base *config.File
	if o.Config != "" {
		f, err := config.LoadWithEnv(o.Config, lookupIn(s.Env))
		if err != nil {
			problems = append(problems, "config: "+err.Error())
		}
		base = f
	}
	for _, m := range o.Mounts {
		if !filepath.IsAbs(m) {
			problems = append(problems, fmt.Sprintf("mount %q is not an absolute path", m))
		}
	}
	if problems != nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: problems}
	}
	image := o.Image
	if image == "" {
		image = defaultImage()
	}
	p := newProvider(s, base, image, kindBackend{})
	p.clusterOnly, p.mounts = o.ClusterOnly, slices.Clone(o.Mounts)
	return p, nil
}

// lookupIn looks a variable up in env, a list of "KEY=value".
func lookupIn(env []string) func(string) string {
	return func(key string) string {
		for _, kv := range slices.Backward(env) {
			if k, v, ok := strings.Cut(kv, "="); ok && k == key {
				return v
			}
		}
		return ""
	}
}

func newProvider(s cluster.Settings, base *config.File, image string, b backend) *provider {
	return &provider{settings: s, base: base, image: image, b: b, home: os.UserHomeDir}
}

type provider struct {
	b backend
	// base is the file every cluster is made from; nil means every default.
	base     *config.File
	image    string
	settings cluster.Settings
	// clusterOnly and mounts are Options' ClusterOnly and Mounts; home
	// is the home directory mountHome: mounts.
	home        func() (string, error)
	mounts      []string
	clusterOnly bool
}

func (*provider) Name() string { return Name() }

// dir is where the cluster's record and kubeconfig live.
func (p *provider) dir(name string) string {
	return filepath.Join(p.settings.StateDir, "kind-aws", name)
}

func (p *provider) ownerFile(name string) string  { return filepath.Join(p.dir(name), "owner") }
func (p *provider) kubeconfig(name string) string { return filepath.Join(p.dir(name), "kubeconfig") }

// owner reads the cluster's ownership record; empty when there is none.
func (p *provider) owner(name string) (string, error) {
	b, err := os.ReadFile(p.ownerFile(name))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("kind-aws: reading the ownership record of %q: %w", name, err)
	}
	return strings.TrimSpace(string(b)), nil
}

func (p *provider) mark(name string) error {
	if err := os.MkdirAll(p.dir(name), 0o700); err != nil {
		return fmt.Errorf("kind-aws: recording ownership of %q: %w", name, err)
	}
	if err := os.WriteFile(p.ownerFile(name), []byte(p.settings.Owner+"\n"), 0o600); err != nil {
		return fmt.Errorf("kind-aws: recording ownership of %q: %w", name, err)
	}
	return nil
}

func (p *provider) forget(name string) error {
	if err := os.RemoveAll(p.dir(name)); err != nil {
		return fmt.Errorf("kind-aws: removing the record of %q: %w", name, err)
	}
	return nil
}

// file is the kind-aws.yml for the cluster ref names: the provider's file
// under the ref's name. A name kind-aws cannot use is an
// [*cluster.OptionsError].
func (p *provider) file(ref cluster.Ref) (*config.File, error) {
	if ref.Name == "" {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: []string{"a kind-aws cluster needs a name"}}
	}
	var (
		f   *config.File
		err error
	)
	if p.base == nil {
		f, err = config.ForCluster(ref.Name)
	} else {
		c := *p.base
		c.Name = ref.Name
		f, err = &c, c.Validate()
	}
	if err != nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: []string{err.Error()}}
	}
	return f, p.shape(f)
}

// shape applies Options to the file a cluster is made from: the data
// services left out with ClusterOnly, and the host mounts.
func (p *provider) shape(f *config.File) error {
	if p.clusterOnly {
		f.RDS, f.ElastiCache, f.MSK, f.MSKServerless, f.S3, f.PodIdentity = nil, nil, nil, nil, nil, nil
	}
	f.HostMounts = slices.Clone(p.mounts)
	if f.MountHome {
		h, err := p.home()
		if err != nil {
			return fmt.Errorf("kind-aws: mountHome: %w", err)
		}
		f.HostMounts = append(f.HostMounts, h)
	}
	return nil
}

func (p *provider) exists(name string) (bool, error) {
	names, err := p.b.List()
	if err != nil {
		return false, fmt.Errorf("kind-aws: listing clusters: %w", err)
	}
	return slices.Contains(names, name), nil
}

// Lookup reports a running cluster. It changes nothing.
func (p *provider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	c, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &c.info, nil
}

// Ensure creates the cluster and installs its add-ons, or returns it when
// this caller owns it. A cluster with no record from this caller is refused
// unless req.Adopt.
func (p *provider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	f, err := p.file(req.Ref)
	if err != nil {
		return nil, err
	}
	name := req.Ref.Name
	ok, err := p.exists(name)
	if err != nil {
		return nil, err
	}
	if ok {
		return p.claim(ctx, req, f)
	}
	// The record comes first, so a half-made cluster is still ours.
	if merr := p.mark(name); merr != nil {
		return nil, merr
	}
	if cerr := p.run(ctx, func(ctx context.Context) error {
		return p.b.Create(ctx, f, p.kubeconfig(name), p.image)
	}); cerr != nil {
		return nil, fmt.Errorf("kind-aws: creating %q: %w", name, cerr)
	}
	info, err := p.Lookup(ctx, req.Ref)
	if err != nil {
		return nil, err
	}
	info.Created = true
	return info, nil
}

// run runs work, returning at once when ctx ends: the kind library's create
// cannot be interrupted, so it finishes on its own.
func (p *provider) run(ctx context.Context, work func(context.Context) error) error {
	done := make(chan error, 1)
	go func() { done <- work(ctx) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

// claim returns a running cluster this caller owns, or adopts one it does
// not when req.Adopt. An owned cluster whose add-ons never finished
// installing (Ensure was interrupted) is installed now; an adopted one is
// taken as it is.
func (p *provider) claim(ctx context.Context, req cluster.Request, f *config.File) (*cluster.Info, error) {
	name := req.Ref.Name
	owner, err := p.owner(name)
	if err != nil {
		return nil, err
	}
	if owner != p.settings.Owner {
		if !req.Adopt {
			return nil, &cluster.NotOwnedError{Provider: Name(), Ref: req.Ref, Owner: owner}
		}
		if merr := p.mark(name); merr != nil {
			return nil, merr
		}
		return p.Lookup(ctx, req.Ref)
	}
	c, err := p.connect(ctx, req.Ref)
	if err != nil {
		return nil, err
	}
	if c.installed != nil {
		return &c.info, nil
	}
	if err := p.run(ctx, func(ctx context.Context) error {
		return p.b.Install(ctx, f, p.kubeconfig(name), p.image)
	}); err != nil {
		return nil, fmt.Errorf("kind-aws: installing %q: %w", name, err)
	}
	return p.Lookup(ctx, req.Ref)
}

// Delete removes the cluster and the containers kind-aws runs beside it when
// this caller's record is on it, and the record with it. A missing cluster
// is not an error, and its leftover record is removed.
func (p *provider) Delete(ctx context.Context, ref cluster.Ref) error {
	f, err := p.file(ref)
	if err != nil {
		return err
	}
	owner, err := p.owner(ref.Name)
	if err != nil {
		return err
	}
	ok, err := p.exists(ref.Name)
	if err != nil {
		return err
	}
	if !ok {
		if owner == p.settings.Owner {
			return p.forget(ref.Name)
		}
		return nil
	}
	if owner != p.settings.Owner {
		return &cluster.NotOwnedError{Provider: Name(), Ref: ref, Owner: owner}
	}
	if err := p.b.Delete(ctx, f, p.kubeconfig(ref.Name)); err != nil {
		return fmt.Errorf("kind-aws: deleting %q: %w", ref.Name, err)
	}
	return p.forget(ref.Name)
}
