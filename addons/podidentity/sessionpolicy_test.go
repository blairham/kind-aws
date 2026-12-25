// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"slices"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
)

type statement struct {
	Effect   string
	Action   []string
	Resource []string
}

func sessionPolicyOf(t *testing.T, g *config.S3Access) []statement {
	t.Helper()
	s, err := SessionPolicy(g)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Statement []statement }
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Statement
}

// A session's S3 grants are its session policy: read gets and lists its
// buckets only, write also puts and deletes, and no grant denies everything
// (BasePolicy alone allows every action).
func TestSessionPolicyIsTheAssociationsGrants(t *testing.T) {
	read := sessionPolicyOf(t, &config.S3Access{Read: []string{"logs"}})
	if len(read) != 1 || read[0].Effect != "Allow" || slices.Contains(read[0].Action, "s3:PutObject*") ||
		!slices.Equal(read[0].Resource, []string{"arn:aws:s3:::logs", "arn:aws:s3:::logs/*"}) {
		t.Errorf("read: %+v", read)
	}
	write := sessionPolicyOf(t, &config.S3Access{Write: []string{"data"}})
	if len(write) != 2 || !slices.Contains(write[1].Action, "s3:PutObject*") ||
		!slices.Equal(write[1].Resource, []string{"arn:aws:s3:::data/*"}) {
		t.Errorf("write: %+v", write)
	}
	for _, g := range []*config.S3Access{nil, {}} {
		none := sessionPolicyOf(t, g)
		if len(none) != 1 || none[0].Effect != "Deny" || !slices.Equal(none[0].Action, []string{"s3:*"}) {
			t.Errorf("no grants (%v): %+v", g, none)
		}
	}
}

// The session carries its association's grants.
func TestSessionCarriesItsGrants(t *testing.T) {
	cfg := sessionConfig()
	a := &cfg.Associations[0]
	a.S3 = &config.S3Access{Read: []string{"logs"}}
	c, err := cfg.Session(a, "web-1", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	want, err := SessionPolicy(a.S3)
	if err != nil {
		t.Fatal(err)
	}
	if got := claimsOf(t, cfg, c.Token)["spol"]; got != want {
		t.Errorf("spol = %v, want %s", got, want)
	}
}

// The webhook reads the Secret per request: an association written to it is
// matched by the next pod, with no restart and no volume sync in between
// (kind-aws#61, #64).
func TestWebhookMatchesAnAssociationOnTheNextRequest(t *testing.T) {
	cfg := &Config{Region: "us-east-1"}
	secret := func() *corev1.Secret {
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "pod-identity", Namespace: "kind-aws"},
			Data:       map[string][]byte{ConfigKey: b},
		}
	}
	cs := fake.NewClientset(secret())
	h := &Webhook{Log: log.New(io.Discard, "", 0), Config: SecretConfig(cs, "kind-aws", "pod-identity")}
	pod, err := json.Marshal(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "app"},
		Spec:       corev1.PodSpec{ServiceAccountName: "api", Containers: []corev1.Container{{Name: "c"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := &admissionv1.AdmissionRequest{Namespace: "app", Object: runtime.RawExtension{Raw: pod}}
	ctx := context.Background()
	if patch, err := h.mutate(ctx, req); err != nil || patch != nil {
		t.Fatalf("before the association: patch %s, %v", patch, err)
	}
	cfg.Associations = []Association{{Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::1:role/api"}}
	if _, err := cs.CoreV1().Secrets("kind-aws").Update(ctx, secret(), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if patch, err := h.mutate(ctx, req); err != nil || patch == nil {
		t.Errorf("after the association: patch %s, %v; want the pod mutated", patch, err)
	}
}
