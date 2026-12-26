// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"
	"io"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/addons/awsapi"
	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/internal/output"
	"github.com/blairham/kind-aws/addons/kube"
)

const (
	// APIName is the AWS API gateway's Deployment, ServiceAccount and
	// Service.
	APIName = "aws-api"
	// apiPort is the gateway's port in its pod; the Service publishes it on
	// api.port.
	apiPort = 4566
	// apiPortName names the gateway's port in its pod and Service.
	apiPortName = "http"
	kindRole    = "Role"
)

// HostAPIEndpoint is the AWS API gateway's URL on this machine, through the
// load balancer controller: what AWS_ENDPOINT_URL is set to.
func HostAPIEndpoint(f *config.File) string {
	return fmt.Sprintf("http://%s:%d", f.HostAddress(), f.API.Port)
}

// apiAddon runs the AWS API gateway (awsapi), published on this machine in
// kind-aws's own load balancer class. Without an api: section it is
// removed.
func apiAddon(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, o Options) error {
	if f.API == nil {
		return removeAPI(ctx, w, c)
	}
	return c.Apply(ctx, w, apiObjects(f, o)...)
}

func removeAPI(ctx context.Context, w io.Writer, c *kube.Client) error {
	err := c.CS.AppsV1().Deployments(Namespace).Delete(ctx, APIName, metav1.DeleteOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	output.Progress(w, "  removed the AWS API gateway (no api: in kind-aws.yml)")
	err = c.CS.CoreV1().Services(Namespace).Delete(ctx, APIName, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// apiObjects are the gateway and what it may read: the installed config
// (ClusterConfigSecret) and nothing else, through a Role limited to it.
func apiObjects(f *config.File, o Options) []runtimeObject {
	lbl := labels(APIName)
	sel := map[string]string{appLabel: APIName}
	for k, v := range sel {
		lbl[k] = v
	}
	role := "kind-aws:" + APIName
	class := config.OwnClass
	return []runtimeObject{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: APIName, Namespace: Namespace, Labels: lbl}},
		&rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: Namespace, Labels: lbl},
			Rules: []rbacv1.PolicyRule{{
				APIGroups: []string{""}, Resources: []string{resSecrets}, ResourceNames: []string{ClusterConfigSecret},
				Verbs: []string{verbGet},
			}},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: Namespace, Labels: lbl},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacGroup, Kind: kindRole, Name: role},
			Subjects:   []rbacv1.Subject{{Kind: subjectSA, Name: APIName, Namespace: Namespace}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: APIName, Namespace: Namespace, Labels: lbl},
			Spec: corev1.ServiceSpec{
				Type:              corev1.ServiceTypeLoadBalancer,
				LoadBalancerClass: &class,
				Selector:          sel,
				Ports: []corev1.ServicePort{{
					Name: apiPortName, Port: f.API.Port, TargetPort: intstr.FromInt32(apiPort),
				}},
			},
		},
		apiDeployment(f, o, lbl, sel),
	}
}

// apiArgs are the gateway's command line: where each relayed service's own
// server is. STS is the cluster's localiam stand-in, which runs once Pod
// Identity does; until then the gateway answers STS with 502.
func apiArgs(f *config.File) []string {
	args := []string{
		"api", fmt.Sprintf("-listen=:%d", apiPort),
		"-sts=" + STSEndpoint(Namespace),
	}
	if f.S3 != nil {
		args = append(args, "-s3="+S3Endpoint(f))
	}
	return args
}

func apiDeployment(f *config.File, o Options, lbl, sel map[string]string) *appsv1.Deployment {
	one := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: APIName, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: podTemplateAnnotations(o)},
				Spec: corev1.PodSpec{
					ServiceAccountName: APIName,
					Containers: []corev1.Container{{
						Name:            APIName,
						Image:           o.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args:            apiArgs(f),
						Ports:           []corev1.ContainerPort{{Name: apiPortName, ContainerPort: apiPort}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Path: awsapi.HealthPath, Port: intstr.FromInt32(apiPort),
							}},
							PeriodSeconds: 3,
						},
					}},
				},
			},
		},
	}
}
