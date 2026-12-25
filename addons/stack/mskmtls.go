// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

const (
	mskClientCADir  = "/client-cas"
	mskClientCAFile = "ca.pem"
	mskVolClientCA  = "client-cas"
	// mskListenerTLS is the 9094 listener's name in listener.name.* keys.
	mskListenerTLS = "client_secure"
	caCertKey      = "ca.crt"
)

// privateCAObjects stand in for each AWS Private CA the MSK clusters name: a
// CA of its own (self-signed, as a root CA in AWS Private CA is) and an
// issuer of its name, which signs the client certificates workloads ask
// cert-manager for. On a kind-aws cluster it is a ClusterIssuer, so any
// namespace may use it; in a services instance, an Issuer in its namespace.
func privateCAObjects(in Instance, f *config.File) []runtime.Object {
	kind, ns, lbl := kindClusterIssuer, CertManagerNamespace, labels(componentMSK)
	if !in.ClusterIssuer {
		kind, ns = kindIssuer, in.Namespace
	}
	cas := f.PrivateCAs()
	objs := make([]runtime.Object, 0, 2*len(cas))
	for _, arn := range cas {
		n := config.PrivateCAName(arn)
		spec := caSpec("kind-aws private CA "+strings.TrimPrefix(n, "acm-pca-"), issuerRef(kind, selfSignedIssuer))
		spec[specSecretName] = n
		objs = append(objs,
			certManagerObject(kindCertificate, n, ns, lbl, spec),
			certManagerObject(kind, n, clusterScoped(kind, ns), lbl, map[string]any{"ca": map[string]any{specSecretName: n}}),
		)
	}
	return objs
}

// clusterScoped is "" for a ClusterIssuer, else ns.
func clusterScoped(kind, ns string) string {
	if kind == kindClusterIssuer {
		return ""
	}
	return ns
}

// privateCANamespace is where the private CAs' Secrets are.
func privateCANamespace(in Instance) string {
	if in.ClusterIssuer {
		return CertManagerNamespace
	}
	return in.Namespace
}

// mskClientCAs is the ConfigMap of the certificates of the private CAs m
// accepts, once cert-manager has made them: the brokers' truststore for 9094.
func mskClientCAs(ctx context.Context, c *kube.Client, in Instance, m config.MSK) (*corev1.ConfigMap, error) {
	var pems []string
	for _, arn := range m.ClientCAs() {
		n := config.PrivateCAName(arn)
		var pem []byte
		err := kube.Poll(ctx, certManagerTimeout, func(ctx context.Context) (bool, error) {
			s, err := c.CS.CoreV1().Secrets(privateCANamespace(in)).Get(ctx, n, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			pem = s.Data[caCertKey]
			return len(pem) > 0, nil
		})
		if err != nil {
			return nil, fmt.Errorf("msk %s: waiting for cert-manager to make the private CA %s: %w", m.ClusterName, arn, err)
		}
		pems = append(pems, strings.TrimSpace(string(pem)))
	}
	lbl := labels(componentMSK)
	lbl[mskCluster] = m.Name()
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: m.Name() + "-client-cas", Namespace: in.Namespace, Labels: lbl},
		Data:       map[string]string{mskClientCAFile: strings.Join(pems, "\n") + "\n"},
	}, nil
}

// applyPrivateCAs makes the private CAs, before any cluster needs their
// certificates.
func applyPrivateCAs(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File) error {
	objs := privateCAObjects(in, f)
	if len(objs) == 0 {
		return nil
	}
	return applyIssuers(ctx, w, c, objs)
}

// withMSKMutualTLS mounts the client CAs into the brokers; a change of CAs
// rolls them, as Kafka reads its truststore at start.
func withMSKMutualTLS(cas *corev1.ConfigMap, objs []runtimeObject) {
	sum := sha256.Sum256([]byte(cas.Data[mskClientCAFile]))
	for _, o := range objs {
		sts, ok := o.(*appsv1.StatefulSet)
		if !ok {
			continue
		}
		tmpl := &sts.Spec.Template
		if tmpl.Annotations == nil {
			tmpl.Annotations = map[string]string{}
		}
		tmpl.Annotations["kind-aws/client-cas-sha256"] = hex.EncodeToString(sum[:])
		tmpl.Spec.Volumes = append(tmpl.Spec.Volumes, corev1.Volume{
			Name: mskVolClientCA,
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: cas.Name},
			}},
		})
		c := &tmpl.Spec.Containers[0]
		c.VolumeMounts = append(c.VolumeMounts,
			corev1.VolumeMount{Name: mskVolClientCA, MountPath: mskClientCADir, ReadOnly: true})
	}
}

// mskMutualTLSProperties make 9094 ask for a client certificate from one of
// the cluster's private CAs: required, or with unauthenticated access on too,
// requested (a client with none, or one no CA here signed, is anonymous).
func mskMutualTLSProperties(m config.MSK) []string {
	if !m.MutualTLS() {
		return nil
	}
	auth := "required"
	if m.Unauthenticated() {
		auth = "requested"
	}
	p := "listener.name." + mskListenerTLS + "."
	return []string{
		p + "ssl.client.auth=" + auth,
		p + "ssl.truststore.type=PEM",
		p + "ssl.truststore.location=" + mskClientCADir + "/" + mskClientCAFile,
	}
}
