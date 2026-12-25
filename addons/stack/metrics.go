// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// metricsServerManifest is metrics-server's release manifest
// (github.com/kubernetes-sigs/metrics-server, components.yaml), embedded so
// an install needs no network beyond the image pull. EKS clusters run it as
// an add-on; kubectl top, HPAs and k9s's usage columns need it.
//
//go:embed manifests/metrics-server-v0.9.1.yaml
var metricsServerManifest []byte

const (
	metricsServerName      = "metrics-server"
	metricsServerNamespace = "kube-system"
	// kind's kubelets serve certificates that are not signed for their IPs.
	kubeletInsecureTLS = "--kubelet-insecure-tls"
)

// metricsServer installs metrics-server, which every EKS cluster kind-aws
// stands in for has, unless the cluster already runs a metrics server that
// is not kind-aws's (shouldInstallMetricsServer).
func metricsServer(ctx context.Context, w io.Writer, c *kube.Client) error {
	install, err := shouldInstallMetricsServer(ctx, c)
	if err != nil {
		return err
	}
	if !install {
		output.Progress(w, "  using the cluster's metrics server")
		return nil
	}
	objs, err := MetricsServerObjects()
	if err != nil {
		return err
	}
	return c.Apply(ctx, w, objs...)
}

// MetricsServerObjects is the release manifest's objects, with the one
// change kind needs.
func MetricsServerObjects() ([]runtime.Object, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(metricsServerManifest), 4096)
	var objs []runtime.Object
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("metrics-server manifest: %w", err)
		}
		if len(u.Object) == 0 {
			continue
		}
		if u.GetKind() == "Deployment" && u.GetName() == metricsServerName {
			if err := addContainerArg(u, kubeletInsecureTLS); err != nil {
				return nil, err
			}
		}
		objs = append(objs, u)
	}
	return objs, nil
}

// addContainerArg appends arg to the first container's args, once.
func addContainerArg(u *unstructured.Unstructured, arg string) error {
	cs, found, err := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
	if err != nil || !found || len(cs) == 0 {
		return fmt.Errorf("metrics-server manifest: no containers in the Deployment (%w)", err)
	}
	c, ok := cs[0].(map[string]any)
	if !ok {
		return errors.New("metrics-server manifest: container is not an object")
	}
	args, _, err := unstructured.NestedStringSlice(c, "args")
	if err != nil {
		return err
	}
	if !slices.Contains(args, arg) {
		args = append(args, arg)
	}
	if err := unstructured.SetNestedStringSlice(c, args, "args"); err != nil {
		return err
	}
	cs[0] = c
	return unstructured.SetNestedSlice(u.Object, cs, "spec", "template", "spec", "containers")
}

// waitMetricsServer waits for metrics-server and its APIService.
func waitMetricsServer(ctx context.Context, c *kube.Client, timeout time.Duration) error {
	if err := c.WaitDeployment(ctx, metricsServerNamespace, metricsServerName, timeout); err != nil {
		return err
	}
	err := kube.Poll(ctx, timeout, func(context.Context) (bool, error) {
		_, err := c.CS.Discovery().ServerResourcesForGroupVersion("metrics.k8s.io/v1beta1")
		return err == nil, nil // not served yet: keep waiting
	})
	if err != nil {
		return fmt.Errorf("waiting for the metrics API: %w", err)
	}
	return nil
}
