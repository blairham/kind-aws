// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
	if !Inject(pod, &Config{Region: "us-east-1", STSEndpoint: ep}, nil) {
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
	Inject(pod, &Config{STSEndpoint: "http://sts.kind-aws.svc.cluster.local"}, nil)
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
	Inject(bare, &Config{}, nil)
	if _, ok := envOf(bare.Spec.Containers[0])["AWS_ENDPOINT_URL_STS"]; ok {
		t.Error("AWS_ENDPOINT_URL_STS set without a stand-in")
	}
}

// A request cannot break the webhook's log line with what it says, whether
// the pod is mutated or refused for an error: every value it controls carries a line
// break here, and the log must stay one line (CodeQL go/log-injection, #70).
func TestARequestCannotForgeALogEntry(t *testing.T) {
	const forged = "x\nwebhook: forged entry"
	cfg := &Config{Associations: []Association{{Namespace: forged, ServiceAccount: forged, RoleARN: "arn:r"}}}
	pod, err := json.Marshal(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: forged, Namespace: forged},
		Spec:       corev1.PodSpec{ServiceAccountName: forged, Containers: []corev1.Container{{Name: "app"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"mutated": {want: "role arn:r"},
		"failed":  {err: errors.New(forged), want: "(refused)"},
	} {
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(admissionv1.AdmissionReview{Request: &admissionv1.AdmissionRequest{
				UID: "1", Namespace: forged, Object: runtime.RawExtension{Raw: pod},
			}})
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			h := &Webhook{
				Log:    log.New(&out, "webhook: ", 0),
				Config: func(context.Context) (*Config, error) { return cfg, c.err },
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mutate", bytes.NewReader(body)))
			got := out.String()
			if !strings.Contains(got, c.want) || !strings.Contains(got, `x\nwebhook: forged entry`) {
				t.Errorf("the log does not say what happened: %q", got)
			}
			if strings.Count(got, "\n") != 1 {
				t.Errorf("the request broke the log line:\n%s", got)
			}
		})
	}
}

// An association with an S3 endpoint of its own (a kind-compose project's
// instance) points its pods there instead of at the cluster's S3.
func TestInjectUsesTheAssociationsS3Endpoint(t *testing.T) {
	cfg := &Config{Region: "us-east-1", S3Endpoint: "http://s3.kind-aws.svc.cluster.local:8333"}
	for _, tc := range []struct {
		a    *Association
		want string
	}{
		{&Association{S3Endpoint: "http://s3.shop.svc.cluster.local:8333"}, "http://s3.shop.svc.cluster.local:8333"},
		{&Association{}, cfg.S3Endpoint},
		{nil, cfg.S3Endpoint},
	} {
		pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}}}
		Inject(pod, cfg, tc.a)
		if got := envOf(pod.Spec.Containers[0])["AWS_ENDPOINT_URL_S3"]; got != tc.want {
			t.Errorf("association %+v: AWS_ENDPOINT_URL_S3 = %q, want %q", tc.a, got, tc.want)
		}
	}
}

// An association with an STS endpoint of its own (a project in a vcluster,
// which cannot resolve the cluster's) points its pods there.
func TestInjectUsesTheAssociationsSTSEndpoint(t *testing.T) {
	cfg := &Config{Region: "us-east-1", STSEndpoint: "http://sts.kind-aws.svc.cluster.local"}
	for _, tc := range []struct {
		a    *Association
		want string
	}{
		{&Association{STSEndpoint: "http://sts.shop.svc.cluster.local"}, "http://sts.shop.svc.cluster.local"},
		{&Association{}, cfg.STSEndpoint},
		{nil, cfg.STSEndpoint},
	} {
		pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}}}
		Inject(pod, cfg, tc.a)
		if got := envOf(pod.Spec.Containers[0])["AWS_ENDPOINT_URL_STS"]; got != tc.want {
			t.Errorf("association %+v: AWS_ENDPOINT_URL_STS = %q, want %q", tc.a, got, tc.want)
		}
	}
}

// A pod the webhook cannot decide on is refused, never admitted unchanged: it
// may have an association, and started without it, it would run with no
// identity (or another credential source) and fail far from the cause. A pod
// it can decide on, with no association, is admitted as it is.
func TestAWebhookErrorRefusesThePod(t *testing.T) {
	pod, err := json.Marshal(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		err     error
		allowed bool
	}{
		"config unreadable": {err: errors.New("secrets \"pod-identity\" is forbidden"), allowed: false},
		"no association":    {allowed: true},
	} {
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(admissionv1.AdmissionReview{Request: &admissionv1.AdmissionRequest{
				UID: "1", Namespace: "team", Object: runtime.RawExtension{Raw: pod},
			}})
			if err != nil {
				t.Fatal(err)
			}
			h := &Webhook{
				Log:    log.New(&bytes.Buffer{}, "", 0),
				Config: func(context.Context) (*Config, error) { return &Config{}, c.err },
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mutate", bytes.NewReader(body)))
			var out admissionv1.AdmissionReview
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("response: %v\n%s", err, w.Body.String())
			}
			if out.Response == nil || out.Response.UID != "1" {
				t.Fatalf("no response for the request: %s", w.Body.String())
			}
			if out.Response.Allowed != c.allowed {
				t.Errorf("allowed = %v, want %v", out.Response.Allowed, c.allowed)
			}
			if !c.allowed && (out.Response.Result == nil || !strings.Contains(out.Response.Result.Message, "forbidden")) {
				t.Errorf("the refusal does not say why: %+v", out.Response.Result)
			}
		})
	}
}
