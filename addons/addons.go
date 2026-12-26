// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package addons is kind-aws's add-on bundle: what kind-aws installs, as
// [cluster-providers] add-ons ([addon.Addon]) that install on any cluster a
// session reaches, not only on a kind cluster kind-aws made.
//
// [Cluster] makes a cluster EKS-shaped: Pod Identity, the STS stand-in,
// storage classes, metrics-server, the cluster's own data services and, as
// its file asks, the ECR and ALB stand-ins. Its options are a whole
// kind-aws.yml, read with [config.Parse], and kind-aws's image.
//
// [Services] is the data services (the RDS, ElastiCache, MSK and S3
// stand-ins) as one instance in a namespace, answering CoreDNS for the AWS
// endpoint names the file declares. Its options are [config.File]'s
// services sections, read with [config.ParseServices].
//
// It keeps cluster-providers' library rules: it reads no file and no
// environment variable, writes nothing to the process's streams, verifies
// the API server's certificate, and removes only what it made. Everything
// it makes carries [cluster.OwnerLabel] with the value kind-aws, which is
// what kind-aws's own CLI and every existing cluster use: a bundle install
// and a `kind-aws services install` of the same namespace are the same
// instance.
//
// The packages under this one other than config (stack, podidentity, kube,
// alb) are public only because kind-aws's own CLI and image use them; they
// are not this bundle's API.
//
// [cluster-providers]: https://github.com/blairham/cluster-providers
package addons

import (
	"context"
	"errors"
	"io"
	"runtime/debug"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	corev1 "k8s.io/api/core/v1"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/stack"
)

// ServicesName is the services add-on's name.
const ServicesName = "kind-aws-services"

// develVersion is the version of a build that does not record one: a
// replaced or workspace module, or a test.
const develVersion = "devel"

// modulePath is this module's path, for its version in a build.
const modulePath = "github.com/blairham/kind-aws/addons"

// ServicesOptions say what instance of the data services to install.
type ServicesOptions struct {
	// File holds the data services: its rds, elasticache, msk and s3
	// sections and the podIdentity grants on them, as
	// [config.ParseServices] reads them. Required.
	File *config.File
	// NodeSelector and Tolerations are added to every stand-in's pods.
	NodeSelector map[string]string
	// Namespace holds the instance and names its CoreDNS section. It is
	// created when missing, and deleted by Uninstall only then. Required,
	// and never kind-aws: that is a kind-aws cluster's own instance.
	Namespace string
	// ImageRegistry, when set, replaces Docker Hub in every stand-in's
	// image, for nodes that pull only through a mirror.
	ImageRegistry string
	// StorageClass is the stand-ins' volumes' class; empty is the
	// cluster's default class.
	StorageClass string
	Tolerations  []corev1.Toleration
}

// Services returns the data services as an add-on: Install installs or
// updates the instance and waits for it to be ready, Status reads it, and
// Uninstall removes its CoreDNS section, then everything it made.
func Services(o ServicesOptions) addon.Addon {
	return &services{opts: o, client: client}
}

type services struct {
	client func(context.Context, cluster.Session) (*kube.Client, error)
	opts   ServicesOptions
}

func (*services) Name() string { return ServicesName }

// check refuses options Install cannot act on, before anything is applied.
func (a *services) check() error {
	var problems []string
	if a.opts.File == nil {
		problems = append(problems, "File is required")
	} else if !a.opts.File.HasServices() {
		problems = append(problems, "File has no rds, elasticache, msk or s3 section")
	}
	switch a.opts.Namespace {
	case "":
		problems = append(problems, "Namespace is required")
	case stack.Namespace:
		problems = append(problems, "Namespace "+stack.Namespace+" is a kind-aws cluster's own instance")
	}
	if len(problems) > 0 {
		return &cluster.OptionsError{Provider: ServicesName, Problems: problems}
	}
	return nil
}

func (a *services) instance() stack.Instance {
	return stack.Instance{
		Namespace:     a.opts.Namespace,
		ImageRegistry: a.opts.ImageRegistry,
		StorageClass:  a.opts.StorageClass,
		NodeSelector:  a.opts.NodeSelector,
		Tolerations:   a.opts.Tolerations,
	}
}

// Install implements addon.Addon.
func (a *services) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	c, err := a.client(ctx, s)
	if err != nil {
		return nil, err
	}
	id, err := a.identity(ctx, s, c)
	if err != nil {
		return nil, err
	}
	prev, err := made(ctx, c, a.opts.Namespace)
	if err != nil {
		return nil, err
	}
	in, keys, err := a.podIdentity(ctx, io.Discard, id, prev)
	if err != nil {
		return nil, err
	}
	// The record goes in with the instance, so the associations it lists
	// are the ones the next Install replaces and Uninstall removes.
	if err := stack.InstallServices(ctx, io.Discard, c, a.opts.File, in, a.record(keys)); err != nil {
		return nil, err
	}
	if err := stack.EnsureServiceAccounts(ctx, io.Discard, c, a.opts.Namespace, a.serviceAccounts()); err != nil {
		return nil, err
	}
	return a.status(ctx, c)
}

// Status implements addon.Addon.
func (a *services) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if a.opts.Namespace == "" {
		return nil, &cluster.OptionsError{Provider: ServicesName, Problems: []string{"Namespace is required"}}
	}
	c, err := a.client(ctx, s)
	if err != nil {
		return nil, err
	}
	return a.status(ctx, c)
}

func (a *services) status(ctx context.Context, c *kube.Client) (*addon.Status, error) {
	st, err := stack.ServicesStatus(ctx, c, a.opts.Namespace)
	if errors.Is(err, stack.ErrNoInstance) {
		return &addon.Status{Version: version()}, nil
	}
	if err != nil {
		return nil, err
	}
	return servicesStatus(st), nil
}

// servicesStatus is the add-on's view of an instance: installed once
// anything of it is there, ready once every stand-in has its replicas.
func servicesStatus(st *stack.Status) *addon.Status {
	out := &addon.Status{Version: version(), Installed: true, Ready: len(st.Workloads) > 0}
	for _, w := range st.Workloads {
		out.Ready = out.Ready && w.Ready >= w.Want
	}
	for _, e := range st.Endpoints {
		out.Endpoints = append(out.Endpoints, addon.Endpoint{
			Name: e.Component + "/" + e.Service, Namespace: e.Namespace, Service: e.Service, Port: int(e.Port),
		})
	}
	return out
}

// Uninstall implements addon.Addon.
func (a *services) Uninstall(ctx context.Context, s cluster.Session) error {
	if err := a.checkNamespace(); err != nil {
		return err
	}
	c, err := a.client(ctx, s)
	if err != nil {
		return err
	}
	prev, err := made(ctx, c, a.opts.Namespace)
	if err != nil {
		return err
	}
	if len(prev) > 0 {
		id, ierr := a.identity(ctx, s, c)
		if ierr != nil {
			return ierr
		}
		if _, cerr := stack.ChangeAssociations(ctx, io.Discard, id.client, stack.ReplaceRuntime(prev, nil)); cerr != nil {
			return cerr
		}
	}
	return stack.UninstallServices(ctx, io.Discard, c, a.opts.Namespace, nil)
}

func (a *services) checkNamespace() error {
	switch a.opts.Namespace {
	case "":
		return &cluster.OptionsError{Provider: ServicesName, Problems: []string{"Namespace is required"}}
	case stack.Namespace:
		return &cluster.OptionsError{Provider: ServicesName, Problems: []string{
			"Namespace " + stack.Namespace + " is a kind-aws cluster's own instance",
		}}
	}
	return nil
}

// client is a kube client for the session's cluster, verifying its
// certificate ([cluster.RESTConfig]).
func client(ctx context.Context, s cluster.Session) (*kube.Client, error) {
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		return nil, err
	}
	return kube.New(cfg)
}

// version is this module's version in the running build, or devel.
func version() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return develVersion
	}
	for _, d := range bi.Deps {
		if d.Path == modulePath {
			if d.Replace != nil {
				return develVersion
			}
			return d.Version
		}
	}
	if bi.Main.Path == modulePath && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return develVersion
}
