// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package eksaddon keeps kind-aws's CoreDNS sections in EKS's managed
// CoreDNS add-on, through its configurationValues' corefile key (#43). EKS
// renders the whole Corefile from that key on every add-on update, OVERWRITE
// included, so the sections survive an update that would replace a Corefile
// edited in the ConfigMap. Every other value set on the add-on is kept as it
// is.
package eksaddon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/eks/types"
)

// Name is the add-on's name, and corefileKey the configuration value that
// holds its whole Corefile.
const (
	Name        = "coredns"
	corefileKey = "corefile"
)

// API is the part of the EKS API the add-on needs; *eks.Client is one.
type API interface {
	DescribeAddon(context.Context, *eks.DescribeAddonInput, ...func(*eks.Options)) (*eks.DescribeAddonOutput, error)
	UpdateAddon(context.Context, *eks.UpdateAddonInput, ...func(*eks.Options)) (*eks.UpdateAddonOutput, error)
	DescribeUpdate(context.Context, *eks.DescribeUpdateInput, ...func(*eks.Options)) (*eks.DescribeUpdateOutput, error)
}

// CoreDNS is a cluster's CoreDNS add-on.
type CoreDNS struct {
	API     API
	Cluster string
	// Poll is how often an update's status is asked for; zero is 5s.
	Poll time.Duration
	// Timeout bounds the wait for an update; zero is 10 minutes.
	Timeout time.Duration
}

// New is the add-on of the named cluster, through the AWS SDK's default
// credentials and region (AWS_PROFILE, AWS_REGION, ~/.aws), region
// overriding when it is set.
func New(ctx context.Context, cluster, region string) (*CoreDNS, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if region != "" {
		opts = append(opts, awsconfig.WithRegion(region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("loading AWS credentials: %w", err)
	}
	return &CoreDNS{API: eks.NewFromConfig(cfg), Cluster: cluster}, nil
}

// Values are the add-on's configuration values, as DescribeAddon gives them.
type Values map[string]any

// Corefile is the corefile value, and whether it is set.
func (v Values) Corefile() (string, bool) {
	s, ok := v[corefileKey].(string)
	return s, ok
}

// Read returns the add-on's configuration values. An add-on that is not
// installed is an error naming it: the option asked for the managed add-on.
func (a *CoreDNS) Read(ctx context.Context) (Values, error) {
	out, err := a.API.DescribeAddon(ctx, &eks.DescribeAddonInput{
		ClusterName: aws.String(a.Cluster), AddonName: aws.String(Name),
	})
	var nf *types.ResourceNotFoundException
	if errors.As(err, &nf) {
		return nil, fmt.Errorf("EKS cluster %s has no managed %s add-on: install it, or leave out -eks-cluster "+
			"to edit the coredns ConfigMap directly", a.Cluster, Name)
	}
	if err != nil {
		return nil, fmt.Errorf("describing the %s add-on of EKS cluster %s: %w", Name, a.Cluster, err)
	}
	v := Values{}
	if s := aws.ToString(out.Addon.ConfigurationValues); s != "" {
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, fmt.Errorf("the %s add-on's configuration values are not a JSON object: %w", Name, err)
		}
	}
	return v, nil
}

// put sets the corefile value in v, or with an empty corefile removes it
// (the add-on renders its default again), keeping every other value, and
// waits for EKS to apply it. PRESERVE leaves whatever else was changed on
// the add-on's objects as it is.
func (a *CoreDNS) put(ctx context.Context, v Values, corefile string) error {
	next := Values{}
	for k, val := range v {
		next[k] = val
	}
	if corefile == "" {
		delete(next, corefileKey)
	} else {
		next[corefileKey] = corefile
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	out, err := a.API.UpdateAddon(ctx, &eks.UpdateAddonInput{
		ClusterName:         aws.String(a.Cluster),
		AddonName:           aws.String(Name),
		ConfigurationValues: aws.String(string(b)),
		ResolveConflicts:    types.ResolveConflictsPreserve,
	})
	if err != nil {
		return fmt.Errorf("updating the %s add-on of EKS cluster %s: %w", Name, a.Cluster, err)
	}
	return a.wait(ctx, aws.ToString(out.Update.Id))
}

func (a *CoreDNS) wait(ctx context.Context, id string) error {
	poll, timeout := a.Poll, a.Timeout
	if poll == 0 {
		poll = 5 * time.Second
	}
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		out, err := a.API.DescribeUpdate(ctx, &eks.DescribeUpdateInput{
			Name: aws.String(a.Cluster), AddonName: aws.String(Name), UpdateId: aws.String(id),
		})
		if err != nil {
			return fmt.Errorf("waiting for %s add-on update %s: %w", Name, id, err)
		}
		switch out.Update.Status {
		case types.UpdateStatusSuccessful:
			return nil
		case types.UpdateStatusFailed, types.UpdateStatusCancelled:
			msg := string(out.Update.Status)
			for _, e := range out.Update.Errors {
				msg += fmt.Sprintf("; %s: %s", e.ErrorCode, aws.ToString(e.ErrorMessage))
			}
			return fmt.Errorf("%s add-on update %s: %s", Name, id, msg)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s add-on update %s: %w", Name, id, ctx.Err())
		case <-time.After(poll):
		}
	}
}

// Corefile is the corefile value, and whether the add-on has one
// (addons.CorefileStore).
func (a *CoreDNS) Corefile(ctx context.Context) (string, bool, error) {
	v, err := a.Read(ctx)
	if err != nil {
		return "", false, err
	}
	s, ok := v.Corefile()
	return s, ok, nil
}

// SetCorefile sets the corefile value, or with "" removes it, reading the
// add-on's values again first so a value set since is kept
// (addons.CorefileStore).
func (a *CoreDNS) SetCorefile(ctx context.Context, corefile string) error {
	v, err := a.Read(ctx)
	if err != nil {
		return err
	}
	return a.put(ctx, v, corefile)
}
