// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package stack installs what makes a cluster EKS-shaped: storage classes,
// GPU capacity, the RDS, ElastiCache, MSK and S3 stand-ins with their DNS
// names, the ECR stand-in, and EKS Pod Identity; and the services layer,
// those data services as a namespaced instance in any cluster.
//
// It is public only because kind-aws's own CLI and image use it: it is not
// the add-on bundle's API, and may change in any release.
package stack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/internal/output"
	"github.com/blairham/kind-aws/addons/kube"
)

// Namespace holds kind-aws's own workloads.
const Namespace = "kind-aws"

// LocalPathProvisioner is kind's default dynamic provisioner.
const LocalPathProvisioner = "rancher.io/local-path"

// Options are the install's inputs beyond kind-aws.yml.
type Options struct {
	// Image is kind-aws's own image, loaded into the nodes.
	Image string
	// ImageID changes when the image is rebuilt under the same tag; it is
	// stamped on the pod templates so they roll.
	ImageID string
	// ClusterLoadBalancer is for a cluster kind-aws did not make: its own
	// load balancer publishes the ALB stand-in's Service (no class), and the
	// Ingresses' status is the address it gives that Service.
	ClusterLoadBalancer bool
}

// Install applies every add-on f asks for and waits for them to be ready.
func Install(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, o Options) error {
	output.Progress(w, "installing add-ons")
	if err := c.Apply(ctx, w, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}}); err != nil {
		return err
	}
	if err := c.Apply(ctx, w, storageClasses(f)...); err != nil {
		return err
	}
	if err := metricsServer(ctx, w, c); err != nil {
		return err
	}
	if err := gpus(ctx, w, c, f); err != nil {
		return err
	}
	// The lease keeps a concurrent association change from interleaving.
	return withLease(ctx, w, c, func(ctx context.Context) error { return installServices(ctx, w, c, f, o) })
}

// installServices is the part of Install that holds the associations lease:
// everything that depends on the associations, and what is applied after it.
func installServices(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, o Options) error {
	// The data services are the default instance: kind-aws's namespace and
	// the cluster's CA.
	in := DefaultInstance()
	// Associations made with kind-aws pod-identity create stay, applied with
	// the file's.
	runtime, err := runtimeFor(ctx, c, f)
	if err != nil {
		return err
	}
	declared := f
	f = withRuntime(f, runtime)
	if err := f.Validate(); err != nil {
		return err
	}
	// Before the associations, which apply RDS: an instance with IAM
	// database authentication serves a certificate from its CA.
	if err := certManager(ctx, w, c, f); err != nil {
		return err
	}
	if _, err := applyAssociations(ctx, w, c, f, runtime, o); err != nil {
		return err
	}
	// What pod-identity create applies associations from: the file as
	// declared, without the runtime associations, which it keeps itself.
	if err := saveClusterConfig(ctx, w, c, declared, o); err != nil {
		return err
	}
	if err := ecr(ctx, w, c, f); err != nil {
		return err
	}
	if err := corednsRewrite(ctx, w, c, in, dataEndpoints(f)); err != nil {
		return err
	}
	if err := albAddon(ctx, w, c, f, o); err != nil {
		return err
	}
	if err := wait(ctx, w, c, f); err != nil {
		return err
	}
	// An install that changed only associations rolled nothing; localiam
	// takes them up from its files.
	return waitLocalIAM(ctx, w, c, f, 3*time.Minute)
}

func wait(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	output.Progress(w, "waiting for add-ons to be ready")
	const timeout = 5 * time.Minute
	if err := waitMetricsServer(ctx, c, timeout); err != nil {
		return err
	}
	if err := waitServices(ctx, c, DefaultInstance(), f, timeout); err != nil {
		return err
	}
	if f.S3 != nil {
		if err := c.WaitDeployment(ctx, Namespace, s3Name, timeout); err != nil {
			return err
		}
	}
	if f.ECR != nil {
		if err := c.WaitDeployment(ctx, Namespace, ecrName, timeout); err != nil {
			return err
		}
	}
	if f.LoadBalancer.ALB != nil {
		if err := c.WaitDeployment(ctx, Namespace, ALBName, timeout); err != nil {
			return err
		}
	}
	if len(f.PodIdentity) > 0 || f.S3 != nil {
		if err := c.WaitDeployment(ctx, Namespace, webhookName, timeout); err != nil {
			return err
		}
		if err := c.WaitDaemonSet(ctx, Namespace, agentName, timeout); err != nil {
			return err
		}
		if err := c.WaitDeployment(ctx, Namespace, stsName, timeout); err != nil {
			return err
		}
	}
	return nil
}

// storageClasses are the EKS classes (gp3, gp2, ...), each a local-path
// class, so claims naming them bind as they would on EBS.
func storageClasses(f *config.File) []runtimeObject {
	bind := storagev1.VolumeBindingWaitForFirstConsumer
	reclaim := corev1.PersistentVolumeReclaimDelete
	objs := make([]runtimeObject, 0, len(f.StorageClass))
	for _, n := range f.StorageClass {
		objs = append(objs, &storagev1.StorageClass{
			ObjectMeta:        metav1.ObjectMeta{Name: n, Labels: labels("storage")},
			Provisioner:       LocalPathProvisioner,
			VolumeBindingMode: &bind,
			ReclaimPolicy:     &reclaim,
		})
	}
	return objs
}

// gpus advertises nvidia.com/gpu on each node of a node group with gpus:,
// as the NVIDIA device plugin would, so GPU requests schedule there.
func gpus(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	for _, g := range f.NodeGroups {
		if g.GPUs == 0 {
			continue
		}
		nodes, err := c.CS.CoreV1().Nodes().List(ctx, metav1.ListOptions{
			LabelSelector: config.NodeGroupLabel + "=" + g.Name,
		})
		if err != nil {
			return err
		}
		patch := fmt.Sprintf(`{"status":{"capacity":{%q:"%d"}}}`, GPUResource, g.GPUs)
		for _, n := range nodes.Items {
			if _, err := c.CS.CoreV1().Nodes().Patch(ctx, n.Name, types.MergePatchType, []byte(patch),
				metav1.PatchOptions{FieldManager: kube.FieldManager}, "status"); err != nil {
				return fmt.Errorf("advertising GPUs on %s: %w", n.Name, err)
			}
			output.Progress(w, "  node %s advertises %d %s", n.Name, g.GPUs, GPUResource)
		}
	}
	return nil
}

// GPUResource is the NVIDIA device plugin's resource name.
const GPUResource = "nvidia.com/gpu"

// The labels every object kind-aws makes carries: what made it, and the
// add-on or data service it is part of.
const (
	managedByLabel = "app.kubernetes.io/managed-by"
	componentLabel = "app.kubernetes.io/component"
)

func labels(component string) map[string]string {
	return map[string]string{
		managedByLabel: "kind-aws",
		componentLabel: component,
	}
}

// existingSecret returns a Secret's data, or nil when it does not exist, so
// generated keys survive a re-install.
func existingSecret(ctx context.Context, c *kube.Client, n string) (map[string][]byte, error) {
	s, err := c.CS.CoreV1().Secrets(Namespace).Get(ctx, n, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return map[string][]byte{}, nil
	}
	if err != nil {
		return nil, err
	}
	return s.Data, nil
}

// randomHex is n random bytes, hex encoded.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return hex.EncodeToString(b)
}
