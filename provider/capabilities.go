// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"runtime/debug"
	"strings"

	"github.com/blairham/cluster-providers/cluster"

	"github.com/kindstack-io/kind-aws/addons/config"
	kacluster "github.com/kindstack-io/kind-aws/internal/cluster"
	"github.com/kindstack-io/kind-aws/internal/lifecycle"
)

// capabilities are what a cluster whose last install applied f offers. A
// cluster kind-aws never finished installing (f nil) offers nothing
// optional.
func capabilities(f *config.File) cluster.Capabilities {
	if f == nil {
		return cluster.Capabilities{}
	}
	c := cluster.Capabilities{
		// Every install runs Pod Identity: a runtime association, which
		// Grant makes, is how a workload gets a role, and the webhook
		// refuses a pod it cannot decide on.
		WorkloadIdentity: &cluster.WorkloadIdentity{
			Request:  cluster.IdentityByAssociation,
			FailMode: cluster.FailClosed,
		},
	}
	// The controller always runs, but serves a Service with no class only
	// when the file asks; the other classes are AWS's, which a workload
	// names itself.
	if f.LoadBalancer.Default {
		c.LoadBalancer = cluster.LoadBalancerProvided
	}
	if alb := f.LoadBalancer.ALB; alb != nil {
		c.IngressClass = "alb"
		c.DefaultIngress = alb.Default
	}
	// The nodes pull the stand-in's own name as well as the ECR names, so
	// an image pushed there runs under the name it was pushed as.
	if f.ECR != nil {
		c.Registry = &cluster.ImageRegistry{Push: f.RegistryHost()}
	}
	for _, g := range f.NodeGroups {
		ng := cluster.NodeGroup{Name: g.Name, Labels: map[string]string{kacluster.NodeGroupLabel: g.Name}}
		for _, t := range g.Taints {
			taint := t.Key
			if t.Value != "" {
				taint += "=" + t.Value
			}
			ng.Taints = append(ng.Taints, taint+":"+t.Effect)
		}
		c.NodeGroups = append(c.NodeGroups, ng)
	}
	return c
}

// modulePath is kind-aws's module, whose version picks the default image.
const modulePath = "github.com/kindstack-io/kind-aws"

// defaultImage is the release image of the kind-aws version this program
// was built with, or kind-aws:dev for a development build.
func defaultImage() string {
	bi, _ := debug.ReadBuildInfo()
	return imageFor(bi)
}

// imageFor picks the image from a program's build information: kind-aws's
// module, as the main module or a dependency (through any replace).
func imageFor(bi *debug.BuildInfo) string {
	if bi == nil {
		return lifecycle.DevImage
	}
	version := ""
	if bi.Main.Path == modulePath {
		version = bi.Main.Version
	}
	for _, d := range bi.Deps {
		if d.Path == modulePath {
			version = d.Version
			if d.Replace != nil {
				version = d.Replace.Version
			}
		}
	}
	return lifecycle.DefaultImage(strings.TrimPrefix(version, "v"))
}
