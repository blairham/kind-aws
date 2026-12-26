// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/blairham/kind-aws/addons/config"
)

func TestAPIObjects(t *testing.T) {
	f := &config.File{Name: "dev", API: &config.API{Port: 4566}, S3: &config.S3{Port: 8333}}
	var (
		svc  *corev1.Service
		role *rbacv1.Role
		dep  *appsv1.Deployment
	)
	for _, o := range apiObjects(f, Options{Image: "kind-aws:dev", ImageID: "x"}) {
		switch v := o.(type) {
		case *corev1.Service:
			svc = v
		case *rbacv1.Role:
			role = v
		case *appsv1.Deployment:
			dep = v
		}
	}
	if svc == nil || svc.Spec.Type != corev1.ServiceTypeLoadBalancer || *svc.Spec.LoadBalancerClass != config.OwnClass ||
		svc.Spec.Ports[0].Port != 4566 {
		t.Errorf("the Service is published in kind-aws's own class on api.port: %+v", svc)
	}
	// The gateway reads the installed config and nothing else.
	if role == nil || len(role.Rules) != 1 || !slices.Equal(role.Rules[0].ResourceNames, []string{ClusterConfigSecret}) ||
		!slices.Equal(role.Rules[0].Verbs, []string{"get"}) {
		t.Errorf("role: %+v", role)
	}
	args := dep.Spec.Template.Spec.Containers[0].Args
	for _, want := range []string{"api", "-s3=" + S3Endpoint(f), "-sts=" + STSEndpoint(Namespace)} {
		if !slices.Contains(args, want) {
			t.Errorf("args %v lack %s", args, want)
		}
	}
	f.S3 = nil
	for _, a := range apiArgs(f) {
		if a == "-s3=" || len(a) > 4 && a[:4] == "-s3=" {
			t.Errorf("without s3: there is nothing to relay S3 to, got %s", a)
		}
	}
}

func TestHostAPIEndpoint(t *testing.T) {
	f := &config.File{API: &config.API{Port: 4566}, LoadBalancer: config.LoadBalancer{Address: "0.0.0.0"}}
	if got := HostAPIEndpoint(f); got != "http://127.0.0.1:4566" {
		t.Errorf("got %s", got)
	}
}
