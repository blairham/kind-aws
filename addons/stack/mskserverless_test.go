// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

const slBoot = "boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com"

func slMSK() (*config.File, config.MSK) {
	s := config.MSKServerless{ClusterName: "events", Bootstrap: slBoot}
	s.ClientAuthentication.Sasl.IAM.Enabled = true
	f := &config.File{Region: "us-east-1", MSKServerless: []config.MSKServerless{s}}
	return f, f.AllMSK()[0]
}

// The bootstrap name resolves to a Service over every broker's 9098, and the
// certificate and localiam's proxy both know it.
func TestMSKServerlessBootstrap(t *testing.T) {
	t.Parallel()
	f, m := slMSK()
	eps := dataEndpoints(f)
	if !slices.Contains(eps, endpoint{Name: slBoot, Service: "msk-events-boot"}) || len(eps) != 4 {
		t.Errorf("endpoints %v", eps)
	}
	var boot *corev1.Service
	var names []any
	for _, o := range mskObjects(DefaultInstance(), m, "1") {
		if s, ok := o.(*corev1.Service); ok && s.Name == "msk-events-boot" {
			boot = s
		}
		if u, ok := o.(*unstructured.Unstructured); ok && u.GetKind() == kindCertificate {
			names, _, _ = unstructured.NestedSlice(u.Object, "spec", "dnsNames")
		}
	}
	if boot == nil || boot.Spec.Selector[mskCluster] != "msk-events" || len(boot.Spec.Ports) != 1 ||
		boot.Spec.Ports[0].Port != config.MSKPortIAM || boot.Spec.Ports[0].TargetPort.IntValue() != config.MSKPortIAM {
		t.Errorf("bootstrap Service %+v", boot)
	}
	if !slices.Contains(names, any(slBoot)) {
		t.Errorf("certificate names %v", names)
	}
	if c := mskProxyContainer(DefaultInstance(), m); !slices.ContainsFunc(c.Args, func(a string) bool {
		return strings.HasPrefix(a, "-kafka-host=") && strings.HasSuffix(a, ","+slBoot)
	}) {
		t.Errorf("proxy args %v", c.Args)
	}
	if objs := mskObjects(DefaultInstance(), testMSK(), "1"); slices.ContainsFunc(objs, func(o runtimeObject) bool {
		s, ok := o.(*corev1.Service)
		return ok && strings.HasSuffix(s.Name, "-boot")
	}) {
		t.Error("a provisioned cluster has a bootstrap Service")
	}
}

// Install waits for a Serverless cluster's brokers as for a provisioned one's.
func TestInstallWaitsForAServerlessCluster(t *testing.T) {
	t.Parallel()
	f, _ := slMSK()
	err := waitStandIns(t.Context(), &kube.Client{CS: fake.NewClientset()}, DefaultInstance(), f, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "msk-events") {
		t.Errorf("waited for nothing: %v", err)
	}
}
