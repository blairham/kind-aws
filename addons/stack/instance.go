// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kindstack-io/kind-aws/addons/config"
)

// Instance is one install of the data services: the namespace its stand-ins,
// Secrets, Services and state live in, and how they fit the cluster they run
// in. Nothing in it is specific to one cloud's services.
//
// A kind-aws cluster's own install is DefaultInstance. `services install`
// makes others, one per namespace, in any cluster: each owns its own section
// of the managed CoreDNS block, named for its namespace.
type Instance struct {
	// NodeSelector and Tolerations are added to every stand-in's pods.
	NodeSelector map[string]string
	// Namespace holds the instance; it also names its CoreDNS section.
	Namespace string
	// ImageRegistry, when set, replaces Docker Hub in every stand-in's image
	// (mysql:8.0 is pulled as <ImageRegistry>/library/mysql:8.0), for nodes
	// that pull only through a mirror such as an ECR pull-through cache.
	ImageRegistry string
	// StorageClass is the stand-ins' volumes' class; empty is the cluster's
	// default class.
	StorageClass string
	Tolerations  []corev1.Toleration
	// ClusterIssuer signs the stand-ins' certificates with the cluster-wide
	// kind-aws CA, which a kind-aws cluster's ALB stand-in shares. Otherwise
	// the instance has a CA of its own, a namespaced Issuer, so two
	// instances never contend for one cluster-scoped name.
	ClusterIssuer bool
	// SessionKey, when set, is a kind-aws cluster's Pod Identity session key:
	// the instance's S3 and RDS IAM then also accept the sessions its agent
	// issues, beside the instance's static keys.
	SessionKey string
	// SessionServices names, by association key, the service a session for
	// that association carries when it is not the association's own: under a
	// vcluster, the ServiceAccount's host copy (SessionService).
	SessionServices map[string]string
	// Corefile, when set, keeps the instance's CoreDNS section in the cluster's
	// CoreDNS manager's own configuration rather than the coredns ConfigMap.
	Corefile CorefileStore
}

// sessionService is the service the sessions for a carry.
func (in Instance) sessionService(a config.Association) string {
	if s, ok := in.SessionServices[a.Key()]; ok {
		return s
	}
	return serviceName(a)
}

// DefaultInstance is a kind-aws cluster's own install of the data services,
// in kind-aws's namespace, with the cluster's CA.
func DefaultInstance() Instance { return Instance{Namespace: Namespace, ClusterIssuer: true} }

// host is a Service's in-cluster name.
func (in Instance) host(service string) string {
	return service + "." + in.Namespace + ".svc.cluster.local"
}

// image is ref as the instance's nodes pull it: unchanged without an
// ImageRegistry, otherwise a Docker Hub reference moved under it. A
// reference to another registry is left alone.
func (in Instance) image(ref string) string {
	if in.ImageRegistry == "" {
		return ref
	}
	path := ref
	first, rest, ok := strings.Cut(ref, "/")
	switch {
	case !ok:
		path = "library/" + ref
	case first == "docker.io" || first == "index.docker.io":
		path = rest
		if !strings.Contains(rest, "/") {
			path = "library/" + rest
		}
	case strings.ContainsAny(first, ".:") || first == "localhost":
		return ref // another registry's image
	}
	return strings.TrimSuffix(in.ImageRegistry, "/") + "/" + path
}

// pods adds the instance's scheduling constraints to a stand-in's pods.
func (in Instance) pods(spec *corev1.PodSpec) {
	if len(in.NodeSelector) > 0 {
		spec.NodeSelector = map[string]string{}
		for k, v := range in.NodeSelector {
			spec.NodeSelector[k] = v
		}
	}
	if len(in.Tolerations) > 0 {
		spec.Tolerations = append([]corev1.Toleration{}, in.Tolerations...)
	}
}

// storageClass is a volume claim's class: nil (the cluster's default) unless
// the instance names one.
func (in Instance) storageClass() *string {
	if in.StorageClass == "" {
		return nil
	}
	s := in.StorageClass
	return &s
}

// dataClaim is a StatefulSet's volume claim template for a stand-in's data.
func (in Instance) dataClaim(size string, lbl map[string]string) corev1.PersistentVolumeClaim {
	return corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: volData, Labels: lbl},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: in.storageClass(),
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceStorage: resource.MustParse(size),
			}},
		},
	}
}

// issuerRef is a stand-in Certificate's issuer: the cluster's CA, or the
// instance's own.
func (in Instance) issuerRef() map[string]any {
	if in.ClusterIssuer {
		return issuerRef(kindClusterIssuer, CAIssuer)
	}
	return issuerRef(kindIssuer, CAIssuer)
}

// caName is the common name of an instance's own CA.
func (in Instance) caName() string { return "kind-aws " + in.Namespace + " CA" }

// ParseToleration reads a toleration written as kubectl taint writes a taint:
// key[=value]:Effect, key:Effect or key (any effect), or * for every taint.
func ParseToleration(s string) (corev1.Toleration, error) {
	if s == "*" {
		return corev1.Toleration{Operator: corev1.TolerationOpExists}, nil
	}
	kv, effect, _ := strings.Cut(s, ":")
	switch corev1.TaintEffect(effect) {
	case "", corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule, corev1.TaintEffectNoExecute:
	default:
		return corev1.Toleration{}, fmt.Errorf("toleration %q: effect %q is not NoSchedule, PreferNoSchedule or NoExecute",
			s, effect)
	}
	k, v, hasValue := strings.Cut(kv, "=")
	if k == "" {
		return corev1.Toleration{}, fmt.Errorf("toleration %q: no key", s)
	}
	t := corev1.Toleration{Key: k, Effect: corev1.TaintEffect(effect), Operator: corev1.TolerationOpExists}
	if hasValue {
		t.Operator, t.Value = corev1.TolerationOpEqual, v
	}
	return t, nil
}
