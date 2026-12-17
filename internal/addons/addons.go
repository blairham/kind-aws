// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package addons installs what makes a kind cluster EKS-shaped: storage
// classes, GPU capacity, the RDS, ElastiCache, MSK and S3 stand-ins with their DNS
// names, the ECR stand-in, and EKS Pod Identity.
package addons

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

	"github.com/blairham/kind-aws/internal/cluster"
	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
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
	if err := rds(ctx, w, c, f); err != nil {
		return err
	}
	// Built once: the S3 identities and the pod identity config must carry
	// the same keys.
	shared, err := sharedConfig(ctx, c, f)
	if err != nil {
		return err
	}
	if err := s3(ctx, w, c, f, shared); err != nil {
		return err
	}
	if err := podIdentity(ctx, w, c, f, shared, o); err != nil {
		return err
	}
	if err := ecr(ctx, w, c, f); err != nil {
		return err
	}
	if err := certManager(ctx, w, c, f); err != nil {
		return err
	}
	// After cert-manager: transit encryption's certificates come from its CA.
	if err := elasticache(ctx, w, c, f); err != nil {
		return err
	}
	if err := msk(ctx, w, c, f); err != nil {
		return err
	}
	if err := corednsRewrite(ctx, w, c, dataEndpoints(f)); err != nil {
		return err
	}
	if err := albAddon(ctx, w, c, f, o); err != nil {
		return err
	}
	return wait(ctx, w, c, f)
}

func wait(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	output.Progress(w, "waiting for add-ons to be ready")
	const timeout = 5 * time.Minute
	if err := waitMetricsServer(ctx, c, timeout); err != nil {
		return err
	}
	for _, r := range f.RDS {
		if err := c.WaitStatefulSet(ctx, Namespace, r.ServiceName(), timeout); err != nil {
			return err
		}
	}
	for _, e := range f.ElastiCache {
		if err := c.WaitDeployment(ctx, Namespace, e.ServiceName(), timeout); err != nil {
			return err
		}
		if e.Replicas() > 0 {
			if err := c.WaitDeployment(ctx, Namespace, e.ReaderServiceName(), timeout); err != nil {
				return err
			}
		}
	}
	for _, m := range f.MSK {
		if err := c.WaitStatefulSet(ctx, Namespace, m.Name(), timeout); err != nil {
			return err
		}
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
			LabelSelector: cluster.NodeGroupLabel + "=" + g.Name,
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

func labels(component string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/managed-by": "kind-aws",
		"app.kubernetes.io/component":  component,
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
