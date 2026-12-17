// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"fmt"
	"maps"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/kind-aws/internal/kube"
)

// k3s ships CoreDNS from its own add-on manifest and applies it again every
// time the server starts, so a section written into its Corefile is gone
// after a restart. Its supported extension point is the coredns-custom
// ConfigMap: the Deployment mounts it, and the Corefile imports every
// *.override key in it into the .:53 block. On such a cluster each instance's
// section is a key of its own there, kind-aws-<namespace>.override.
const (
	coreDNSCustom  = "coredns-custom"
	overridePrefix = "kind-aws-"
	overrideSuffix = ".override"
	// overrideHeader starts an instance's key; its namespace follows.
	overrideHeader = "# kind-aws: instance "
)

// overrideKey is the namespace's key in coredns-custom.
func overrideKey(namespace string) string { return overridePrefix + namespace + overrideSuffix }

// overrideBody is the content of an instance's key in coredns-custom.
func overrideBody(namespace string, lines []string) string {
	return overrideHeader + namespace + " (managed; edits here are replaced)\n" + strings.Join(lines, "\n") + "\n"
}

// overrideSections are the instances' sections in coredns-custom's data, by
// namespace. Other keys are someone else's and are left alone.
func overrideSections(data map[string]string) map[string][]string {
	sections := map[string][]string{}
	for k, v := range data {
		ns, mine := strings.CutPrefix(k, overridePrefix)
		ns, override := strings.CutSuffix(ns, overrideSuffix)
		if !mine || !override || ns == "" {
			continue
		}
		var lines []string
		for l := range strings.SplitSeq(strings.TrimSuffix(v, "\n"), "\n") {
			if !strings.HasPrefix(l, overrideHeader) {
				lines = append(lines, l)
			}
		}
		sections[ns] = lines
	}
	return sections
}

// customImportDir is the directory CoreDNS reads coredns-custom from, when
// the Deployment mounts the whole ConfigMap and the Corefile's .:53 block
// imports its *.override files (k3s's CoreDNS), and "" otherwise. Both halves
// are what the sections rely on: a key nobody imports does nothing.
func customImportDir(corefile string, d *appsv1.Deployment) string {
	if d == nil {
		return ""
	}
	pod := d.Spec.Template.Spec
	for _, v := range pod.Volumes {
		if v.ConfigMap == nil || v.ConfigMap.Name != coreDNSCustom || len(v.ConfigMap.Items) > 0 {
			continue
		}
		for _, ctr := range pod.Containers {
			for _, m := range ctr.VolumeMounts {
				if m.Name != v.Name || m.SubPath != "" {
					continue
				}
				dir := strings.TrimSuffix(m.MountPath, "/")
				if rootBlockImports(corefile, dir+"/*"+overrideSuffix) {
					return dir
				}
			}
		}
	}
	return ""
}

// rootBlockImports reports whether the Corefile's .:53 server block imports
// glob.
func rootBlockImports(corefile, glob string) bool {
	depth, root := 0, false
	for l := range strings.SplitSeq(corefile, "\n") {
		t := strings.TrimSpace(l)
		if depth == 0 {
			root = strings.HasPrefix(t, ".:53")
		}
		if root && depth == 1 && t == "import "+glob {
			return true
		}
		depth += strings.Count(t, "{") - strings.Count(t, "}")
	}
	return false
}

// coreDNSConfig is where the cluster's CoreDNS keeps kind-aws's sections:
// the Corefile's managed block, or, on k3s, coredns-custom (custom is nil
// until a section is written there).
type coreDNSConfig struct {
	corefile  *corev1.ConfigMap
	custom    *corev1.ConfigMap
	customDir string
}

// readCoreDNS reads the cluster's CoreDNS configuration.
func readCoreDNS(ctx context.Context, cs kubernetes.Interface) (*coreDNSConfig, error) {
	cm, err := cs.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading the coredns ConfigMap: %w", err)
	}
	cfg := &coreDNSConfig{corefile: cm}
	d, err := cs.AppsV1().Deployments(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the coredns Deployment: %w", err)
	}
	if cfg.customDir = customImportDir(cm.Data["Corefile"], d); cfg.customDir == "" {
		return cfg, nil
	}
	custom, err := cs.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNSCustom, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return nil, fmt.Errorf("reading the %s ConfigMap: %w", coreDNSCustom, err)
	default:
		cfg.custom = custom
	}
	return cfg, nil
}

// sections are every instance's section, wherever it is kept. A Corefile
// section on k3s was written before kind-aws used coredns-custom; it counts
// until the instance's next install or uninstall moves or removes it.
func (cfg *coreDNSConfig) sections() map[string][]string {
	_, sections := corefileSections(cfg.corefile.Data["Corefile"])
	if cfg.custom != nil {
		maps.Copy(sections, overrideSections(cfg.custom.Data))
	}
	return sections
}

// check is an error when lines cannot be the namespace's section: a name
// another instance already rewrites, or (outside k3s) a Corefile with no
// .:53 block to hold it.
func (cfg *coreDNSConfig) check(namespace string, lines []string) error {
	if err := refuseShared(cfg.sections(), namespace, lines); err != nil {
		return err
	}
	if cfg.customDir == "" {
		_, err := SetCorefileSection(cfg.corefile.Data["Corefile"], namespace, lines)
		return err
	}
	return nil
}

// checkSection is an error when lines cannot be the namespace's section in
// the cluster's CoreDNS (coreDNSConfig.check).
func checkSection(ctx context.Context, c *kube.Client, namespace string, lines []string) error {
	cfg, err := readCoreDNS(ctx, c.CS)
	if err != nil {
		return err
	}
	return cfg.check(namespace, lines)
}

// write makes lines the namespace's section, or removes it when lines is
// empty, and reports whether anything changed. On k3s the section is the
// namespace's key in coredns-custom, and a section the Corefile still has
// from before is taken out of it.
func (cfg *coreDNSConfig) write(
	ctx context.Context,
	cs kubernetes.Interface,
	namespace string,
	lines []string,
) (bool, error) {
	if err := cfg.check(namespace, lines); err != nil {
		return false, err
	}
	changed := false
	if cfg.customDir != "" {
		ch, err := cfg.writeCustom(ctx, cs, namespace, lines)
		if err != nil {
			return false, err
		}
		changed, lines = ch, nil
	}
	corefile := cfg.corefile.Data["Corefile"]
	if lines == nil && CorefileSection(corefile, namespace) == nil {
		return changed, nil
	}
	updated, err := SetCorefileSection(corefile, namespace, lines)
	if err != nil || updated == corefile {
		return changed, err
	}
	cm := cfg.corefile.DeepCopy()
	cm.Data["Corefile"] = updated
	_, err = cs.CoreV1().ConfigMaps(kubeSystem).Update(ctx, cm, metav1.UpdateOptions{FieldManager: kube.FieldManager})
	return err == nil, err
}

// writeCustom sets or removes the namespace's key in coredns-custom, and
// never touches another key.
func (cfg *coreDNSConfig) writeCustom(
	ctx context.Context,
	cs kubernetes.Interface,
	namespace string,
	lines []string,
) (bool, error) {
	cms := cs.CoreV1().ConfigMaps(kubeSystem)
	key := overrideKey(namespace)
	if cfg.custom == nil {
		if len(lines) == 0 {
			return false, nil
		}
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: coreDNSCustom, Namespace: kubeSystem},
			Data:       map[string]string{key: overrideBody(namespace, lines)},
		}
		_, err := cms.Create(ctx, cm, metav1.CreateOptions{FieldManager: kube.FieldManager})
		if apierrors.IsAlreadyExists(err) {
			// Another instance created it in between: read it again.
			return false, apierrors.NewConflict(corev1.Resource("configmaps"), coreDNSCustom, err)
		}
		return err == nil, err
	}
	cm := cfg.custom.DeepCopy()
	old, had := cm.Data[key]
	if len(lines) == 0 {
		if !had {
			return false, nil
		}
		delete(cm.Data, key)
	} else {
		body := overrideBody(namespace, lines)
		if had && old == body {
			return false, nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[key] = body
	}
	_, err := cms.Update(ctx, cm, metav1.UpdateOptions{FieldManager: kube.FieldManager})
	return err == nil, err
}
