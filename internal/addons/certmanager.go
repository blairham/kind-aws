// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
)

// certManagerManifest is cert-manager's release manifest
// (github.com/cert-manager/cert-manager/releases/download/v1.21.3/cert-manager.yaml,
// sha256 c04a51295adda2b1a775146751f973e787190778c7f35180861d9678876e5c74),
// gzipped to stay under the repository's file size limit.
//
//go:embed manifests/cert-manager-v1.21.3.yaml.gz
var certManagerManifest []byte

const (
	// CertManagerNamespace is where cert-manager runs and where the CA's
	// Secret lives (a ClusterIssuer reads its CA from there).
	CertManagerNamespace = "cert-manager"
	// CAIssuer is the ClusterIssuer that signs the ACM stand-in's
	// certificates.
	CAIssuer = "kind-aws-ca"
	// CASecret is that CA's Secret, in CertManagerNamespace.
	CASecret = "kind-aws-ca"

	selfSignedIssuer = "kind-aws-selfsigned"
	specSecretName   = "secretName"
	certManagerAPI   = "cert-manager.io/v1"
)

// certManager installs cert-manager and the kind-aws CA, for the ACM stand-in
// (the ALB router asks it for the certificates its HTTPS listeners serve) and
// for ElastiCache's transit encryption. It comes only with one of those.
func certManager(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	if !f.NeedsCA() {
		return nil
	}
	objs, err := CertManagerObjects()
	if err != nil {
		return err
	}
	output.Progress(w, "  applying cert-manager v1.21.3 (%d objects)", len(objs))
	if err := c.Apply(ctx, nil, objs...); err != nil {
		return err
	}
	const timeout = 3 * time.Minute
	for _, d := range []string{"cert-manager", "cert-manager-webhook", "cert-manager-cainjector"} {
		if err := c.WaitDeployment(ctx, CertManagerNamespace, d, timeout); err != nil {
			return err
		}
	}
	// The webhook validates the issuers; it answers a little after it is
	// ready, once its CA bundle is injected.
	issuers := caObjects(f)
	return kube.Poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		return c.Apply(ctx, w, issuers...) == nil, nil
	})
}

// CertManagerObjects is the release manifest's objects.
func CertManagerObjects() ([]runtime.Object, error) {
	zr, err := gzip.NewReader(bytes.NewReader(certManagerManifest))
	if err != nil {
		return nil, fmt.Errorf("cert-manager manifest: %w", err)
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(zr, 4096)
	var objs []runtime.Object
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("cert-manager manifest: %w", err)
		}
		if len(u.Object) > 0 {
			objs = append(objs, u)
		}
	}
	return objs, nil
}

// caObjects make the kind-aws CA: a self-signed issuer signs the CA's own
// certificate, and the CA issuer signs with it. cert-manager keeps the CA's
// Secret across installs, so a certificate trusted once stays trusted.
func caObjects(f *config.File) []runtime.Object {
	obj := certManagerObject
	return []runtime.Object{
		obj("ClusterIssuer", selfSignedIssuer, "", map[string]any{"selfSigned": map[string]any{}}),
		obj("Certificate", CASecret, CertManagerNamespace, map[string]any{
			"isCA":         true,
			"commonName":   CAName(f),
			specSecretName: CASecret,
			"duration":     "87600h", // ten years: trusted once, for as long as the cluster lives
			"privateKey":   map[string]any{"algorithm": "ECDSA", "size": int64(256)},
			"issuerRef":    clusterIssuerRef(selfSignedIssuer),
		}),
		obj("ClusterIssuer", CAIssuer, "", map[string]any{"ca": map[string]any{specSecretName: CASecret}}),
	}
}

// certManagerObject is a cert-manager object of kind's, in ns ("" for a
// cluster-scoped one).
func certManagerObject(kind, name, ns string, spec map[string]any) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "labels": map[string]any{"app.kubernetes.io/managed-by": "kind-aws"}}
	if ns != "" {
		meta["namespace"] = ns
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": certManagerAPI, "kind": kind, "metadata": meta, "spec": spec,
	}}
}

// caCertificate is a Certificate from the kind-aws CA for a data service's
// names, written to secret: ECDSA, and lasting as long as the CA rather than
// being renewed under servers that read it once, at start. extra adds to
// its spec.
func caCertificate(name, secret string, dnsNames []any, extra map[string]any) *unstructured.Unstructured {
	spec := map[string]any{
		specSecretName: secret,
		"dnsNames":     dnsNames,
		"duration":     "43800h",
		"privateKey":   map[string]any{"algorithm": "ECDSA", "size": int64(256)},
		"issuerRef":    clusterIssuerRef(CAIssuer),
	}
	for k, v := range extra {
		spec[k] = v
	}
	return certManagerObject("Certificate", name, Namespace, spec)
}

// clusterIssuerRef is a Certificate's issuerRef for a ClusterIssuer.
func clusterIssuerRef(name string) map[string]any {
	return map[string]any{"name": name, "kind": "ClusterIssuer", "group": "cert-manager.io"}
}

// CAName is the kind-aws CA's common name for this cluster.
func CAName(f *config.File) string { return "kind-aws " + f.ClusterName() + " CA" }
