// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

const (
	pemA = "-----BEGIN CERTIFICATE-----\nQUFB\n-----END CERTIFICATE-----\n"
	pemB = "-----BEGIN CERTIFICATE-----\nQkJC\n-----END CERTIFICATE-----\n"
)

// A labeled pod gets the bundle first among its init containers, and every
// container (init ones too) the bundle over the system file and as the
// variables clients read; a container's own variable and its own mount at
// the system file are kept; a second injection changes nothing.
func TestInjectTrust(t *testing.T) {
	pod := &corev1.Pod{Spec: corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "app"},
			{
				Name: "own", Env: []corev1.EnvVar{{Name: "SSL_CERT_FILE", Value: "/mine"}},
				VolumeMounts: []corev1.VolumeMount{{Name: "x", MountPath: SystemBundle}},
			},
		},
		InitContainers: []corev1.Container{{Name: "migrate"}},
	}}
	if !InjectTrust(pod, "kind-aws:dev", []byte(pemA)) {
		t.Fatal("not injected")
	}
	init := pod.Spec.InitContainers[0]
	if init.Name != trustInit || init.Image != "kind-aws:dev" || envOf(init)[CAEnv] != pemA ||
		strings.Join(init.Args, " ") != "ca-bundle -out="+TrustDir {
		t.Errorf("first init container %+v", init)
	}
	for _, c := range []corev1.Container{pod.Spec.Containers[0], pod.Spec.InitContainers[1]} {
		e := envOf(c)
		if e["SSL_CERT_FILE"] != TrustDir+"/"+TrustBundleFile || e["AWS_CA_BUNDLE"] != e["SSL_CERT_FILE"] ||
			e["REQUESTS_CA_BUNDLE"] != e["SSL_CERT_FILE"] || e["NODE_EXTRA_CA_CERTS"] != TrustDir+"/"+TrustCAFile {
			t.Errorf("%s: env %v", c.Name, e)
		}
		if !hasMount(c, SystemBundle, TrustBundleFile) || !hasMount(c, TrustDir, "") {
			t.Errorf("%s: mounts %+v", c.Name, c.VolumeMounts)
		}
	}
	own := pod.Spec.Containers[1]
	if envOf(own)["SSL_CERT_FILE"] != "/mine" || hasMount(own, SystemBundle, TrustBundleFile) {
		t.Errorf("own: env %v mounts %+v", envOf(own), own.VolumeMounts)
	}
	if InjectTrust(pod, "kind-aws:dev", []byte(pemA)) {
		t.Error("injected twice")
	}
}

func hasMount(c corev1.Container, path, sub string) bool {
	for _, m := range c.VolumeMounts {
		if m.Name == trustVolume && m.MountPath == path && m.SubPath == sub && m.ReadOnly {
			return true
		}
	}
	return false
}

// The webhook gives the CAs only to a labeled pod, association or not, and
// reads the cluster's CA and the pod namespace's, once each, certificate only.
func TestWebhookGivesTheCAsToALabeledPod(t *testing.T) {
	cs := fake.NewClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "kind-aws-ca", Namespace: "cert-manager"},
			Data:       map[string][]byte{"tls.crt": []byte(pemA), "tls.key": []byte("secret")},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "kind-aws-ca", Namespace: "shop"},
			Data:       map[string][]byte{"tls.crt": []byte(pemB + pemA)},
		},
	)
	h := &Webhook{
		Log:        log.New(io.Discard, "", 0),
		Config:     func(context.Context) (*Config, error) { return &Config{}, nil },
		TrustImage: "kind-aws:dev",
		CAs:        SecretCAs(cs, "cert-manager", "kind-aws-ca"),
	}
	for _, tc := range []struct {
		ns      string
		want    string
		labeled bool
	}{
		{ns: "shop", labeled: true, want: pemA + pemB},
		{ns: "other", labeled: true, want: pemA},
		{ns: "shop"},
	} {
		pod := corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: tc.ns},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		}
		if tc.labeled {
			pod.Labels = map[string]string{TrustLabel: "true"}
		}
		raw, err := json.Marshal(pod)
		if err != nil {
			t.Fatal(err)
		}
		patch, err := h.mutate(t.Context(), &admissionv1.AdmissionRequest{Object: runtime.RawExtension{Raw: raw}})
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if patch != nil {
				t.Errorf("%s unlabeled: patched %s", tc.ns, patch)
			}
			continue
		}
		var ops []struct {
			Path  string             `json:"path"`
			Value []corev1.Container `json:"value"`
		}
		_ = json.Unmarshal(patch, &ops) //nolint:errcheck // the volumes op does not fit; checked below
		var got string
		for _, op := range ops {
			if op.Path == "/spec/initContainers" && len(op.Value) == 1 {
				got = envOf(op.Value[0])[CAEnv]
			}
		}
		if got != tc.want {
			t.Errorf("%s: the CAs %q, want %q", tc.ns, got, tc.want)
		}
	}
}

// The bundle is the system roots then the CAs; without system roots (an
// image without them) the CAs alone; and with no CA it refuses.
func TestWriteBundle(t *testing.T) {
	var bundle, ca []byte
	keep := func(to *[]byte) func([]byte) error { return func(b []byte) error { *to = b; return nil } }
	if err := WriteBundle([]byte("ROOTS"), []byte(pemA), keep(&bundle), keep(&ca)); err != nil {
		t.Fatal(err)
	}
	if string(bundle) != "ROOTS\n"+pemA || string(ca) != pemA {
		t.Errorf("bundle %q ca %q", bundle, ca)
	}
	if err := WriteBundle(nil, []byte(pemA), keep(&bundle), keep(&ca)); err != nil || !bytes.Equal(bundle, []byte(pemA)) {
		t.Errorf("no roots: %q, %v", bundle, err)
	}
	if err := WriteBundle([]byte("ROOTS"), []byte(" \n"), keep(&bundle), keep(&ca)); err == nil {
		t.Error("no CA: no error")
	}
}
