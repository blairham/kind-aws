// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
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
	specCommonName   = "commonName"
	certManagerAPI   = "cert-manager.io/v1"

	kindIssuer        = "Issuer"
	kindClusterIssuer = "ClusterIssuer"
	kindCertificate   = "Certificate"
)

// certManager installs cert-manager and the kind-aws CA, for the ACM stand-in
// (the ALB router asks it for the certificates its HTTPS listeners serve) and
// for ElastiCache's and MSK's transit encryption. It comes only with one of
// those.
func certManager(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	if !f.NeedsCA() {
		return nil
	}
	install, err := shouldInstallCertManager(ctx, c)
	if err != nil {
		return err
	}
	if !install {
		output.Progress(w, "  using the cluster's cert-manager")
	} else if err := installCertManager(ctx, w, c); err != nil {
		return err
	}
	return applyIssuers(ctx, w, c, caObjects(f))
}

// installCertManager applies the embedded cert-manager release and waits for
// it.
func installCertManager(ctx context.Context, w io.Writer, c *kube.Client) error {
	objs, err := CertManagerObjects()
	if err != nil {
		return err
	}
	output.Progress(w, "  applying cert-manager v1.21.3 (%d objects)", len(objs))
	if err := c.Apply(ctx, nil, objs...); err != nil {
		return err
	}
	for _, d := range []string{"cert-manager", "cert-manager-webhook", "cert-manager-cainjector"} {
		if err := c.WaitDeployment(ctx, CertManagerNamespace, d, certManagerTimeout); err != nil {
			return err
		}
	}
	return nil
}

const certManagerTimeout = 3 * time.Minute

// applyIssuers applies a CA's issuers. cert-manager's webhook validates
// them; it answers a little after it is ready, once its CA bundle is
// injected, so this waits for an apply to succeed.
func applyIssuers(ctx context.Context, w io.Writer, c *kube.Client, issuers []runtime.Object) error {
	var last error
	err := kube.Poll(ctx, certManagerTimeout, func(ctx context.Context) (bool, error) {
		last = c.Apply(ctx, w, issuers...)
		return last == nil, nil
	})
	if err != nil && last != nil {
		return fmt.Errorf("%w (last: %w)", err, last)
	}
	return err
}

// hasCertManager reports whether the cluster serves cert-manager's API, so
// an instance reuses the cert-manager already there instead of installing a
// second one.
func hasCertManager(c *kube.Client) (bool, error) {
	_, err := c.CS.Discovery().ServerResourcesForGroupVersion(certManagerAPI)
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsNotFound(err):
		return false, nil
	default:
		return false, fmt.Errorf("looking for cert-manager: %w", err)
	}
}

// instanceCA makes an instance's own CA in its namespace, as caObjects makes
// the cluster's: namespaced Issuers, so instances never share a name.
func instanceCA(in Instance) []runtime.Object {
	lbl := labels(componentCA)
	return []runtime.Object{
		certManagerObject(kindIssuer, selfSignedIssuer, in.Namespace, lbl, map[string]any{"selfSigned": map[string]any{}}),
		certManagerObject(
			kindCertificate,
			CASecret,
			in.Namespace,
			lbl,
			caSpec(in.caName(), issuerRef(kindIssuer, selfSignedIssuer)),
		),
		certManagerObject(
			kindIssuer,
			CAIssuer,
			in.Namespace,
			lbl,
			map[string]any{"ca": map[string]any{specSecretName: CASecret}},
		),
	}
}

// componentCA labels an instance's own CA.
const componentCA = "ca"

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
	obj := func(kind, name, ns string, spec map[string]any) *unstructured.Unstructured {
		return certManagerObject(kind, name, ns, map[string]string{managedByLabel: "kind-aws"}, spec)
	}
	return []runtime.Object{
		obj(kindClusterIssuer, selfSignedIssuer, "", map[string]any{"selfSigned": map[string]any{}}),
		obj(
			kindCertificate,
			CASecret,
			CertManagerNamespace,
			caSpec(CAName(f), issuerRef(kindClusterIssuer, selfSignedIssuer)),
		),
		obj(kindClusterIssuer, CAIssuer, "", map[string]any{"ca": map[string]any{specSecretName: CASecret}}),
	}
}

// caSpec is a CA's own Certificate, signed by the self-signed issuer ref.
func caSpec(commonName string, ref map[string]any) map[string]any {
	return map[string]any{
		"isCA":         true,
		specCommonName: commonName,
		specSecretName: CASecret,
		"duration":     "87600h", // ten years: trusted once, for as long as the cluster lives
		"privateKey":   map[string]any{"algorithm": "ECDSA", "size": int64(256)},
		"issuerRef":    ref,
	}
}

// certManagerObject is a cert-manager object of kind's, in ns ("" for a
// cluster-scoped one).
func certManagerObject(kind, name, ns string, lbl map[string]string, spec map[string]any) *unstructured.Unstructured {
	l := map[string]any{}
	for k, v := range lbl {
		l[k] = v
	}
	meta := map[string]any{"name": name, "labels": l}
	if ns != "" {
		meta["namespace"] = ns
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": certManagerAPI, "kind": kind, "metadata": meta, "spec": spec,
	}}
}

// caCertificate is a Certificate from the instance's CA for a data service's
// names, written to secret: ECDSA, and lasting as long as the CA rather than
// being renewed under servers that read it once, at start. component labels
// it as the service's; extra adds to its spec.
func caCertificate(
	in Instance,
	component, name, secret string,
	dnsNames []any,
	extra map[string]any,
) *unstructured.Unstructured {
	spec := map[string]any{
		specSecretName: secret,
		"dnsNames":     dnsNames,
		"duration":     "43800h",
		"privateKey":   map[string]any{"algorithm": "ECDSA", "size": int64(256)},
		"issuerRef":    in.issuerRef(),
	}
	for k, v := range extra {
		spec[k] = v
	}
	return certManagerObject(kindCertificate, name, in.Namespace, labels(component), spec)
}

// issuerRef is a Certificate's issuerRef for an issuer of kind.
func issuerRef(kind, name string) map[string]any {
	return map[string]any{"name": name, "kind": kind, "group": "cert-manager.io"}
}

// CAName is the kind-aws CA's common name for this cluster.
func CAName(f *config.File) string { return "kind-aws " + f.ClusterName() + " CA" }
