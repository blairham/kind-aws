// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"io"

	"github.com/blairham/cluster-providers/cluster"

	"github.com/blairham/kind-aws/internal/addons"
	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// Grant associates the ServiceAccount with the role, as `kind-aws
// pod-identity create` does: a runtime association the cluster's next
// install keeps. Granting what is already granted changes nothing; a
// ServiceAccount associated with another role is refused, as EKS refuses a
// second association.
func (p *provider) Grant(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	c, err := p.granting(ctx, ref)
	if err != nil {
		return err
	}
	now, err := addons.Associations(ctx, c.client)
	if err != nil {
		return err
	}
	if a, ok := now.Find(g.Namespace, g.ServiceAccount); ok && a.RoleARN == g.Role {
		return nil
	}
	_, err = addons.ChangeAssociations(ctx, io.Discard, c.client, grant(g))
	return err
}

// grant is the change that adds g's association: nothing when the
// ServiceAccount already has it, an error when it has another role's.
func grant(g cluster.Grant) addons.Change {
	return func(now *podidentity.Config, runtime []config.Association) ([]config.Association, error) {
		if old, ok := now.Find(g.Namespace, g.ServiceAccount); ok {
			if old.RoleARN == g.Role {
				return runtime, nil
			}
			return nil, fmt.Errorf("%s/%s is already associated with %s (%s); revoke it first",
				g.Namespace, g.ServiceAccount, old.RoleARN, old.ID)
		}
		return append(runtime, config.Association{
			Namespace: g.Namespace, ServiceAccount: g.ServiceAccount, RoleARN: g.Role,
		}), nil
	}
}

// Revoke removes the ServiceAccount's association with the role. One that
// is not there is not an error; one the cluster's kind-aws.yml declares is
// refused, since the next install would bring it back.
func (p *provider) Revoke(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	c, err := p.granting(ctx, ref)
	if err != nil {
		return err
	}
	now, err := addons.Associations(ctx, c.client)
	if err != nil {
		return err
	}
	a, ok := now.Find(g.Namespace, g.ServiceAccount)
	if !ok || a.RoleARN != g.Role {
		return nil
	}
	_, err = addons.ChangeAssociations(ctx, io.Discard, c.client, addons.Delete(a.ID))
	return err
}

// Grants lists every association, declared in the cluster's kind-aws.yml or
// made at run time.
func (p *provider) Grants(ctx context.Context, ref cluster.Ref) ([]cluster.Grant, error) {
	c, err := p.granting(ctx, ref)
	if err != nil {
		return nil, err
	}
	now, err := addons.Associations(ctx, c.client)
	if err != nil {
		return nil, err
	}
	out := make([]cluster.Grant, 0, len(now.Associations))
	for _, a := range now.Associations {
		out = append(out, cluster.Grant{Namespace: a.Namespace, ServiceAccount: a.ServiceAccount, Role: a.RoleARN})
	}
	return out, nil
}

// granting connects to a cluster that can take grants: one kind-aws
// installed, whose Pod Identity is running. Any other is unsupported.
func (p *provider) granting(ctx context.Context, ref cluster.Ref) (*connection, error) {
	c, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	if c.info.Capabilities.WorkloadIdentity == nil {
		return nil, &cluster.UnsupportedError{
			Provider: Name(),
			Op:       fmt.Sprintf("granting a workload identity on %q, which kind-aws has not installed", ref.Name),
		}
	}
	return c, nil
}
