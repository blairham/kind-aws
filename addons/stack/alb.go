// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/kind-aws/addons/alb"
	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/internal/output"
	"github.com/blairham/kind-aws/addons/kube"
)

const (
	resServices  = "services"
	rbacGroup    = "rbac.authorization.k8s.io"
	subjectSA    = "ServiceAccount"
	albReadyPath = "/healthz"

	// ALBName is the router's Deployment, ServiceAccount and Service.
	ALBName = "alb"
	// albHealthPort is the router's readiness port, apart from the
	// listeners the Ingresses ask for.
	albHealthPort = 10254
)

// albAddon runs the ALB stand-in: the alb IngressClass and the router that
// serves its Ingresses. The router makes its own Service, with a port per
// listener, in kind-aws's own load balancer class. Without an alb: section
// the router and its Service are removed.
func albAddon(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, o Options) error {
	if f.LoadBalancer.ALB == nil {
		return removeALB(ctx, w, c)
	}
	return c.Apply(ctx, w, albObjects(f, o)...)
}

func removeALB(ctx context.Context, w io.Writer, c *kube.Client) error {
	err := c.CS.AppsV1().Deployments(Namespace).Delete(ctx, ALBName, metav1.DeleteOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	output.Progress(w, "  removed the ALB stand-in (no loadBalancer.alb in kind-aws.yml)")
	err = c.CS.CoreV1().Services(Namespace).Delete(ctx, ALBName, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func albObjects(f *config.File, o Options) []runtimeObject {
	lbl := labels(ALBName)
	ic := &networkingv1.IngressClass{
		ObjectMeta: metav1.ObjectMeta{Name: alb.ClassName, Labels: lbl},
		Spec:       networkingv1.IngressClassSpec{Controller: alb.Controller},
	}
	if f.LoadBalancer.ALB.Default {
		ic.Annotations = map[string]string{"ingressclass.kubernetes.io/is-default-class": "true"}
	}
	role := "kind-aws:" + ALBName
	return []runtimeObject{
		ic,
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: ALBName, Namespace: Namespace, Labels: lbl}},
		&rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: role, Labels: lbl},
			Rules: []rbacv1.PolicyRule{
				{
					APIGroups: []string{"networking.k8s.io"}, Resources: []string{"ingresses", "ingressclasses"},
					Verbs: []string{"get", "list"},
				},
				{APIGroups: []string{"networking.k8s.io"}, Resources: []string{"ingresses/status"}, Verbs: []string{"update"}},
				{APIGroups: []string{""}, Resources: []string{resServices}, Verbs: []string{"get", "list"}},
			},
		},
		&rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: role, Labels: lbl},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacGroup, Kind: kindClusterRole, Name: role},
			Subjects:   []rbacv1.Subject{{Kind: subjectSA, Name: ALBName, Namespace: Namespace}},
		},
		// Its own Service only: the router writes no other.
		&rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: Namespace, Labels: lbl},
			Rules: []rbacv1.PolicyRule{{
				APIGroups: []string{""}, Resources: []string{resServices}, Verbs: []string{"create"},
			}, {
				APIGroups: []string{""}, Resources: []string{resServices}, ResourceNames: []string{ALBName},
				Verbs: []string{"update", "delete"},
			}, {
				// The ACM stand-in: the certificates its HTTPS listeners serve,
				// in this namespace only.
				APIGroups: []string{"cert-manager.io"}, Resources: []string{"certificates"},
				Verbs: []string{"get", "list", "create", "update", "delete"},
			}, {
				APIGroups: []string{""}, Resources: []string{resSecrets}, Verbs: []string{"get", "delete"},
			}},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: Namespace, Labels: lbl},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacGroup, Kind: "Role", Name: role},
			Subjects:   []rbacv1.Subject{{Kind: subjectSA, Name: ALBName, Namespace: Namespace}},
		},
		albDeployment(f, o, lbl),
	}
}

func albDeployment(f *config.File, o Options, lbl map[string]string) *appsv1.Deployment {
	sel := map[string]string{appLabel: ALBName}
	for k, v := range sel {
		lbl[k] = v
	}
	args := make([]string, 0, 7+len(f.HostPorts()))
	hp := f.HostPorts()
	if o.ClusterLoadBalancer {
		// The cluster's default load balancer publishes the Service, at the
		// address it gives it.
		args = append(args, "alb", "-namespace="+Namespace, "-service="+ALBName, "-service-address",
			fmt.Sprintf("-health=:%d", albHealthPort), "-issuer="+CAIssuer)
	} else {
		args = append(args,
			"alb", "-namespace="+Namespace, "-service="+ALBName, "-class="+config.OwnClass,
			"-address="+f.LoadBalancer.Address, fmt.Sprintf("-health=:%d", albHealthPort), "-issuer="+CAIssuer,
		)
	}
	ports := make([]int32, 0, len(hp))
	for p := range hp {
		ports = append(ports, p)
	}
	slices.Sort(ports)
	for _, p := range ports {
		args = append(args, "-host-port="+strconv.Itoa(int(p))+"="+strconv.Itoa(int(hp[p])))
	}
	one := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: ALBName, Namespace: Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: map[string]string{"kind-aws/image-id": o.ImageID}},
				Spec: corev1.PodSpec{
					ServiceAccountName: ALBName,
					// Listeners on 80 and 443 without root.
					SecurityContext: &corev1.PodSecurityContext{Sysctls: []corev1.Sysctl{{
						Name: "net.ipv4.ip_unprivileged_port_start", Value: "0",
					}}},
					Containers: []corev1.Container{{
						Name:            ALBName,
						Image:           o.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args:            args,
						Ports:           []corev1.ContainerPort{{Name: "health", ContainerPort: albHealthPort}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
								Path: albReadyPath, Port: intstr.FromInt32(albHealthPort),
							}},
							PeriodSeconds: 3,
						},
					}},
				},
			},
		},
	}
}
