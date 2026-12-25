// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"
	"io"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// RegistryImage is the CNCF Distribution registry (Apache-2.0) that stands in
// for ECR.
const RegistryImage = "registry:3.0.0"

const (
	ecrName         = "ecr"
	ecrPortName     = "registry"
	ecrInternalPort = 5000
)

// ecr runs the registry the nodes pull ECR images from, published on this
// machine through kind-aws's own load balancer class, where kind-aws push
// and docker push reach it.
func ecr(ctx context.Context, w io.Writer, c *kube.Client, f *config.File) error {
	if f.ECR == nil {
		return nil
	}
	return c.Apply(ctx, w, ecrObjects(f)...)
}

func ecrObjects(f *config.File) []runtimeObject {
	lbl := labels(ecrName)
	sel := map[string]string{appLabel: ecrName}
	for k, v := range sel {
		lbl[k] = v
	}
	class := config.OwnClass
	return []runtimeObject{
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: ecrName + "-data", Namespace: Namespace, Labels: lbl},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(f.ECR.Storage),
				}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: ecrName, Namespace: Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				Type:              corev1.ServiceTypeLoadBalancer,
				LoadBalancerClass: &class,
				Selector:          sel,
				Ports: []corev1.ServicePort{{
					Name: ecrPortName, Port: f.ECR.Port, TargetPort: intstr.FromInt32(ecrInternalPort),
				}},
			},
		},
		ecrDeployment(lbl, sel),
	}
}

func ecrDeployment(lbl, sel map[string]string) *appsv1.Deployment {
	one := int32(1)
	const volData = "data"
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: ecrName, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  ecrPortName,
						Image: RegistryImage,
						Env: []corev1.EnvVar{
							{Name: "REGISTRY_HTTP_ADDR", Value: fmt.Sprintf(":%d", ecrInternalPort)},
							{Name: "REGISTRY_STORAGE_DELETE_ENABLED", Value: "true"},
						},
						Ports: []corev1.ContainerPort{{Name: ecrPortName, ContainerPort: ecrInternalPort}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Path: "/v2/", Port: intstr.FromInt32(ecrInternalPort),
							}},
							PeriodSeconds: 3,
						},
						VolumeMounts: []corev1.VolumeMount{{Name: volData, MountPath: "/var/lib/registry"}},
					}},
					Volumes: []corev1.Volume{{Name: volData, VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: ecrName + "-data"},
					}}},
				},
			},
		},
	}
}

// RegistryEndpoint is the URL the nodes' containerd reaches the ECR stand-in
// at: its Service's cluster IP, which kube-proxy routes on every node.
// containerd resolves names with the node's resolver, not the cluster's, so
// the Service's DNS name would not do.
func RegistryEndpoint(ctx context.Context, c *kube.Client, f *config.File) (string, error) {
	svc, err := c.CS.CoreV1().Services(Namespace).Get(ctx, ecrName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("the ECR stand-in's Service: %w", err)
	}
	if svc.Spec.ClusterIP == "" || svc.Spec.ClusterIP == corev1.ClusterIPNone {
		return "", fmt.Errorf("the ECR stand-in's Service has no cluster IP")
	}
	return fmt.Sprintf("http://%s:%d", svc.Spec.ClusterIP, f.ECR.Port), nil
}
