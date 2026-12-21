// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// A pod labeled TrustLabel=true trusts kind-aws's CAs (#27): the stand-ins'
// certificates (ElastiCache's and MSK's TLS, the RDS proxy, the ALB) are for
// the AWS names and chain to a CA of kind-aws's, where AWS's chain to a
// public one. So a client that verifies with the system trust store, changed
// in nothing, connects. An init container from kind-aws's image writes its
// own public roots plus the CAs to an emptyDir; every container gets that
// bundle over the system one and as the variables clients read.
const (
	// TrustLabel is the pod label that asks for the CAs.
	TrustLabel = "kind-aws.blairham.github.io/trust-ca"
	// TrustBundleFile is the public roots plus the CAs; TrustCAFile, the CAs
	// alone (NODE_EXTRA_CA_CERTS adds to Node's own roots).
	TrustBundleFile = "ca-certificates.crt"
	TrustCAFile     = "kind-aws-ca.pem"
	// TrustDir is where every container finds both.
	TrustDir = "/kind-aws-ca"
	// CAEnv carries the CAs (PEM) to the init container.
	CAEnv = "KIND_AWS_CA"
	// SystemBundle is the system trust store's file on Debian, Ubuntu and
	// Alpine (and what OpenSSL's default certificate file links to there).
	SystemBundle = "/etc/ssl/certs/ca-certificates.crt"

	trustVolume = "kind-aws-ca-bundle"
	trustInit   = "kind-aws-ca-bundle"
)

// WantsTrust reports whether the pod asks for kind-aws's CAs.
func WantsTrust(pod *corev1.Pod) bool { return pod.Labels[TrustLabel] == "true" }

// InjectTrust gives the pod caPEM, the CAs, through an init container from
// image that runs ca-bundle. It reports false when the pod already has them.
// Each container keeps what it sets itself: a variable it sets, and a mount it
// has at SystemBundle.
func InjectTrust(pod *corev1.Pod, image string, caPEM []byte) bool {
	for _, v := range pod.Spec.Volumes {
		if v.Name == trustVolume {
			return false
		}
	}
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
		Name: trustVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
	})
	env := []corev1.EnvVar{
		{Name: "SSL_CERT_FILE", Value: TrustDir + "/" + TrustBundleFile},      // OpenSSL, Go, curl, Ruby
		{Name: "AWS_CA_BUNDLE", Value: TrustDir + "/" + TrustBundleFile},      // the AWS SDKs and CLI
		{Name: "REQUESTS_CA_BUNDLE", Value: TrustDir + "/" + TrustBundleFile}, // Python requests
		{Name: "NODE_EXTRA_CA_CERTS", Value: TrustDir + "/" + TrustCAFile},    // Node, beside its own roots
	}
	for _, cs := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for i := range cs {
			c := &cs[i]
			c.Env = mergeEnv(c.Env, env)
			c.VolumeMounts = append(c.VolumeMounts,
				corev1.VolumeMount{Name: trustVolume, MountPath: TrustDir, ReadOnly: true})
			if !mounts(c, SystemBundle) {
				c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
					Name: trustVolume, MountPath: SystemBundle, SubPath: TrustBundleFile, ReadOnly: true,
				})
			}
		}
	}
	// First: the pod's own init containers may need it.
	pod.Spec.InitContainers = append([]corev1.Container{{
		Name:            trustInit,
		Image:           image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Args:            []string{"ca-bundle", "-out=" + TrustDir},
		Env:             []corev1.EnvVar{{Name: CAEnv, Value: string(caPEM)}},
		VolumeMounts:    []corev1.VolumeMount{{Name: trustVolume, MountPath: TrustDir}},
	}}, pod.Spec.InitContainers...)
	return true
}

func mounts(c *corev1.Container, path string) bool {
	for _, m := range c.VolumeMounts {
		if m.MountPath == path {
			return true
		}
	}
	return false
}

// CASource is the CAs a pod in a namespace trusts, PEM; nil when there are
// none.
type CASource func(ctx context.Context, ns string) ([]byte, error)

// SecretCAs reads the CAs from the Secret named secret: the cluster's, in
// clusterNS, and the instance's in the pod's own namespace, when there is one
// (a services instance has a CA of its own). Only the certificate is taken.
func SecretCAs(cs kubernetes.Interface, clusterNS, secret string) CASource {
	return func(ctx context.Context, ns string) ([]byte, error) {
		var out []byte
		for _, n := range []string{clusterNS, ns} {
			s, err := cs.CoreV1().Secrets(n).Get(ctx, secret, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out = appendCert(out, s.Data["tls.crt"])
		}
		return out, nil
	}
}

// appendCert adds the PEM certificates in b that out does not hold yet.
func appendCert(out, b []byte) []byte {
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			return out
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		c := pem.EncodeToMemory(blk)
		if !bytes.Contains(out, c) {
			out = append(out, c...)
		}
	}
}

// WriteBundle is ca-bundle's work: system, the public roots, plus caPEM to
// bundle, and caPEM alone to ca.
func WriteBundle(system, caPEM []byte, bundle, ca func([]byte) error) error {
	if len(bytes.TrimSpace(caPEM)) == 0 {
		return errors.New(CAEnv + " holds no certificate")
	}
	all := append(bytes.TrimRight(system, "\n"), '\n')
	if len(bytes.TrimSpace(system)) == 0 {
		all = nil
	}
	if err := bundle(append(all, caPEM...)); err != nil {
		return err
	}
	return ca(caPEM)
}
