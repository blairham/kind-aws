// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"io"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/kube"
)

// k3sCorefile is the Corefile k3s v1.37's CoreDNS add-on ships with.
const k3sCorefile = `# File managed by k3s. DO NOT EDIT.
.:53 {
    errors
    health
    ready
    kubernetes cluster.local in-addr.arpa ip6.arpa {
      pods insecure
      fallthrough in-addr.arpa ip6.arpa
    }
    hosts /etc/coredns/NodeHosts {
      ttl 60
      reload 15s
      fallthrough
    }
    prometheus :9153
    cache 30
    loop
    reload
    loadbalance
    import /etc/coredns/custom/*.override
    forward . /etc/resolv.conf
}
import /etc/coredns/custom/*.server
`

// coreDNSDeployment is CoreDNS's Deployment; with custom, it mounts
// coredns-custom as k3s's does.
func coreDNSDeployment(custom bool) *appsv1.Deployment {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: kubeSystem}}
	pod := &d.Spec.Template.Spec
	pod.Volumes = []corev1.Volume{{Name: "config-volume", VolumeSource: corev1.VolumeSource{
		ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: coreDNS}},
	}}}
	ctr := corev1.Container{
		Name:         coreDNS,
		VolumeMounts: []corev1.VolumeMount{{Name: "config-volume", MountPath: "/etc/coredns"}},
	}
	if custom {
		pod.Volumes = append(pod.Volumes, corev1.Volume{Name: "custom-config-volume", VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: coreDNSCustom}, Optional: new(true),
			},
		}})
		ctr.VolumeMounts = append(
			ctr.VolumeMounts,
			corev1.VolumeMount{Name: "custom-config-volume", MountPath: "/etc/coredns/custom"},
		)
	}
	pod.Containers = []corev1.Container{ctr}
	return d
}

func corefileCM(corefile string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: coreDNS, Namespace: kubeSystem},
		Data:       map[string]string{"Corefile": corefile},
	}
}

// k3s is detected by what the sections rely on: the Deployment mounting all
// of coredns-custom, and the .:53 block importing its *.override files.
func TestK3sCoreDNSDetected(t *testing.T) {
	if got := customImportDir(k3sCorefile, coreDNSDeployment(true)); got != "/etc/coredns/custom" {
		t.Errorf("k3s's CoreDNS: %q", got)
	}
	for name, tc := range map[string]struct {
		d        *appsv1.Deployment
		corefile string
	}{
		"kind's CoreDNS":        {corefile: kindCorefile, d: coreDNSDeployment(false)},
		"no Deployment":         {corefile: k3sCorefile},
		"mounted, not imported": {corefile: kindCorefile, d: coreDNSDeployment(true)},
		"imported, not mounted": {corefile: k3sCorefile, d: coreDNSDeployment(false)},
		"only *.server imported": {
			corefile: strings.Replace(k3sCorefile, "    import /etc/coredns/custom/*.override\n", "", 1),
			d:        coreDNSDeployment(true),
		},
		"imported outside .:53": {
			corefile: strings.Replace(k3sCorefile, "    import /etc/coredns/custom/*.override\n", "", 1) +
				"import /etc/coredns/custom/*.override\n",
			d: coreDNSDeployment(true),
		},
		"imported from another directory": {
			corefile: strings.ReplaceAll(k3sCorefile, "/etc/coredns/custom/", "/etc/coredns/other/"),
			d:        coreDNSDeployment(true),
		},
		"only some keys projected": {corefile: k3sCorefile, d: func() *appsv1.Deployment {
			d := coreDNSDeployment(true)
			d.Spec.Template.Spec.Volumes[1].ConfigMap.Items = []corev1.KeyToPath{{Key: "a.override", Path: "a.override"}}
			return d
		}()},
	} {
		if got := customImportDir(tc.corefile, tc.d); got != "" {
			t.Errorf("%s: taken for k3s (%q)", name, got)
		}
	}
}

func customData(t *testing.T, cs *fake.Clientset) map[string]string {
	t.Helper()
	cm, err := cs.CoreV1().ConfigMaps(kubeSystem).Get(context.Background(), coreDNSCustom, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return cm.Data
}

func corefileData(t *testing.T, cs *fake.Clientset) string {
	t.Helper()
	cm, err := cs.CoreV1().ConfigMaps(kubeSystem).Get(context.Background(), coreDNS, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return cm.Data["Corefile"]
}

// On k3s each instance's section is a coredns-custom key of its own, which
// k3s keeps when it applies its CoreDNS manifest again. The Corefile is never
// written, another key in coredns-custom is never touched, and removing one
// instance leaves the other's key byte-identical.
func TestK3sSectionsAreKeysOfTheirOwn(t *testing.T) {
	ctx := context.Background()
	theirs := map[string]string{"theirs.override": "log\n", "theirs.server": "example.org:53 {\n}\n"}
	cs := fake.NewClientset(corefileCM(k3sCorefile), coreDNSDeployment(true), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: coreDNSCustom, Namespace: kubeSystem}, Data: theirs,
	})
	c := &kube.Client{CS: cs}
	a, b := Instance{Namespace: "team-a"}, Instance{Namespace: "team-b"}
	if err := corednsRewrite(ctx, io.Discard, c, a, dataEndpoints(twoRDS())); err != nil {
		t.Fatal(err)
	}
	if err := corednsRewrite(ctx, io.Discard, c, b, dataEndpoints(cacheFile())); err != nil {
		t.Fatal(err)
	}
	data := customData(t, cs)
	bKey := data["kind-aws-team-b.override"]
	if want := overrideBody("team-a", rewriteBlock(a, dataEndpoints(twoRDS()))); data["kind-aws-team-a.override"] != want {
		t.Errorf("team-a's key:\n%s", data["kind-aws-team-a.override"])
	}
	if got := corefileData(t, cs); got != k3sCorefile {
		t.Errorf("the Corefile was written:\n%s", got)
	}
	cfg, err := readCoreDNS(ctx, cs)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.sections()["theirs"]; ok {
		t.Error("someone else's key was taken for an instance's section")
	}
	if got := rewrittenNames(cfg.sections()["team-a"]); strings.Join(got, " ") !=
		"app-db.abc123.us-east-1.rds.amazonaws.com other.abc123.us-east-1.rds.amazonaws.com" {
		t.Errorf("team-a's names read back: %v", got)
	}
	// A name team-a owns is refused to team-c, before anything is written.
	err = corednsRewrite(ctx, io.Discard, c, Instance{Namespace: "team-c"}, dataEndpoints(twoRDS()))
	if err == nil || !strings.Contains(err.Error(), "instance team-a already rewrites") {
		t.Errorf("team-c taking team-a's names: %v", err)
	}
	if err := corednsRewrite(ctx, io.Discard, c, a, nil); err != nil {
		t.Fatal(err)
	}
	data = customData(t, cs)
	if _, ok := data["kind-aws-team-a.override"]; ok {
		t.Error("team-a's key is still there after uninstall")
	}
	if data["kind-aws-team-b.override"] != bKey {
		t.Errorf("team-b's key changed:\n%s", data["kind-aws-team-b.override"])
	}
	for k, v := range theirs {
		if data[k] != v {
			t.Errorf("someone else's key %s: %q", k, data[k])
		}
	}
}

// With no coredns-custom yet (k3s does not create it), the first install
// creates it; a section a k3s cluster's Corefile still has from before moves
// out of the Corefile into the key.
func TestK3sCreatesCustomAndMovesACorefileSection(t *testing.T) {
	ctx := context.Background()
	a := Instance{Namespace: "team-a"}
	lines := rewriteBlock(a, dataEndpoints(twoRDS()))
	old, err := SetCorefileSection(k3sCorefile, a.Namespace, lines)
	if err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset(corefileCM(old), coreDNSDeployment(true))
	if err := corednsRewrite(ctx, io.Discard, &kube.Client{CS: cs}, a, dataEndpoints(twoRDS())); err != nil {
		t.Fatal(err)
	}
	if got := customData(t, cs)["kind-aws-team-a.override"]; got != overrideBody(a.Namespace, lines) {
		t.Errorf("team-a's key:\n%s", got)
	}
	if got := corefileData(t, cs); got != k3sCorefile {
		t.Errorf("the Corefile kept the old section:\n%s", got)
	}
}

// Outside k3s the managed block is written as before, and coredns-custom is
// never created.
func TestCorefileBlockOutsideK3s(t *testing.T) {
	ctx := context.Background()
	a := Instance{Namespace: "team-a"}
	cs := fake.NewClientset(corefileCM(kindCorefile), coreDNSDeployment(false))
	if err := corednsRewrite(ctx, io.Discard, &kube.Client{CS: cs}, a, dataEndpoints(twoRDS())); err != nil {
		t.Fatal(err)
	}
	want, err := SetCorefileSection(kindCorefile, a.Namespace, rewriteBlock(a, dataEndpoints(twoRDS())))
	if err != nil {
		t.Fatal(err)
	}
	if got := corefileData(t, cs); got != want {
		t.Errorf("the Corefile:\n%s", got)
	}
	_, err = cs.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNSCustom, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("coredns-custom: %v", err)
	}
}
