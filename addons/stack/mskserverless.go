// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kindstack-io/kind-aws/addons/config"
)

// MSK Serverless (#37) runs as a provisioned cluster (config.MSKServerless's
// AsMSK) with one thing more: its bootstrap name, which CoreDNS answers with
// this Service over every broker's 9098. The certificate and localiam's
// proxy know the name too, so a client that dials it and signs for it gets
// in; metadata then sends it to each broker by its own name.

// mskHosts are the names a cluster's clients dial: its brokers', and a
// Serverless cluster's bootstrap.
func mskHosts(m config.MSK) []string {
	hosts := append([]string(nil), m.Brokers...)
	if b := m.ServerlessBootstrap(); b != "" {
		hosts = append(hosts, b)
	}
	return hosts
}

// mskBootstrapServiceName is the Service a Serverless bootstrap resolves to.
func mskBootstrapServiceName(m config.MSK) string { return m.Name() + "-boot" }

func mskBootstrapService(in Instance, m config.MSK, lbl map[string]string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: mskBootstrapServiceName(m), Namespace: in.Namespace, Labels: lbl},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{mskCluster: m.Name()},
			Ports: []corev1.ServicePort{{
				Name: fmt.Sprint("tcp-", config.MSKPortIAM), Port: config.MSKPortIAM,
				TargetPort: intstr.FromInt32(config.MSKPortIAM),
			}},
		},
	}
}
