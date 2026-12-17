// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func envOf(c corev1.Container) map[string]string {
	out := map[string]string{}
	for _, e := range c.Env {
		out[e.Name] = e.Value
	}
	return out
}

// A mutated pod is pointed at the STS stand-in, in every container, init
// containers included; without it aws sts get-caller-identity sends the
// association's keys to real STS (#60).
func TestInjectPointsPodsAtTheSTSStandIn(t *testing.T) {
	const ep = "http://sts.kind-aws.svc.cluster.local"
	pod := &corev1.Pod{Spec: corev1.PodSpec{
		Containers:     []corev1.Container{{Name: "app"}},
		InitContainers: []corev1.Container{{Name: "migrate"}},
	}}
	if !Inject(pod, &Config{Region: "us-east-1", STSEndpoint: ep}) {
		t.Fatal("not injected")
	}
	for _, c := range append(pod.Spec.Containers, pod.Spec.InitContainers...) {
		if got := envOf(c)["AWS_ENDPOINT_URL_STS"]; got != ep {
			t.Errorf("%s: AWS_ENDPOINT_URL_STS = %q, want %q", c.Name, got, ep)
		}
	}
}

// A container that sets its own STS endpoint keeps it, as it keeps any
// variable it sets; and a config without the stand-in sets none.
func TestInjectKeepsAContainersOwnSTSEndpoint(t *testing.T) {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		{Name: "own", Env: []corev1.EnvVar{{Name: "AWS_ENDPOINT_URL_STS", Value: "http://mine"}}},
	}}}
	Inject(pod, &Config{STSEndpoint: "http://sts.kind-aws.svc.cluster.local"})
	if got := envOf(pod.Spec.Containers[0])["AWS_ENDPOINT_URL_STS"]; got != "http://mine" {
		t.Errorf("own endpoint replaced: %q", got)
	}
	n := 0
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "AWS_ENDPOINT_URL_STS" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("AWS_ENDPOINT_URL_STS set %d times", n)
	}

	bare := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}}}
	Inject(bare, &Config{})
	if _, ok := envOf(bare.Spec.Containers[0])["AWS_ENDPOINT_URL_STS"]; ok {
		t.Error("AWS_ENDPOINT_URL_STS set without a stand-in")
	}
}
