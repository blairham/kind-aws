// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

func TestReplaceRuntimeTakesOnlyTheOwnersAssociations(t *testing.T) {
	mine := config.Association{Namespace: "shop", ServiceAccount: "api", RoleARN: "arn:aws:iam::1:role/old"}
	theirs := config.Association{Namespace: "shop", ServiceAccount: "worker", RoleARN: "arn:aws:iam::1:role/w"}
	now := &podidentity.Config{Associations: []podidentity.Association{
		{ID: "a-1", Namespace: "shop", ServiceAccount: "api", Runtime: true},
		{ID: "a-2", Namespace: "shop", ServiceAccount: "worker", Runtime: true},
		{ID: "a-3", Namespace: "shop", ServiceAccount: "declared"},
	}}
	runtime := []config.Association{mine, theirs}

	updated := mine
	updated.RoleARN = "arn:aws:iam::1:role/new"
	got, err := ReplaceRuntime([]string{mine.Key()}, []config.Association{updated})(now, slices.Clone(runtime))
	if err != nil || len(got) != 2 || got[0] != theirs || got[1] != updated {
		t.Errorf("replacing the owner's: %v, %v; want theirs kept and the new one", got, err)
	}
	if got, _ := ReplaceRuntime([]string{mine.Key()}, nil)(now, slices.Clone(runtime)); len(got) != 1 || got[0] != theirs {
		t.Errorf("removing the owner's: %v, want only theirs left", got)
	}
	// Unrecorded but identical: an install that failed after making it.
	if _, err := ReplaceRuntime(nil, []config.Association{mine})(now, slices.Clone(runtime)); err != nil {
		t.Errorf("an identical unrecorded association was refused: %v", err)
	}
	taken := theirs
	taken.RoleARN = "arn:aws:iam::1:role/mine-now"
	if _, err := ReplaceRuntime(
		nil,
		[]config.Association{taken},
	)(
		now,
		runtime,
	); err == nil ||
		!strings.Contains(err.Error(), "a-2") {
		t.Errorf("taking another owner's association over: %v, want a refusal naming a-2", err)
	}
	declared := config.Association{Namespace: "shop", ServiceAccount: "declared", RoleARN: "arn:aws:iam::1:role/d"}
	if _, err := ReplaceRuntime(nil, []config.Association{declared})(now, slices.Clone(runtime)); err == nil {
		t.Error("a declared association was taken over")
	}
}

// A cluster with no session key gets one the first time an S3 project needs
// it, and keeps it: the next call, and Pod Identity after it, read the same
// key back (#124).
func TestEnsureSessionKeyMakesOneOnce(t *testing.T) {
	ctx := context.Background()
	c := &kube.Client{CS: fake.NewClientset()}
	if key, err := SessionKey(ctx, c); err != nil || key != "" {
		t.Fatalf("before: %q, %v", key, err)
	}
	key, err := EnsureSessionKey(ctx, io.Discard, c)
	if err != nil || key == "" {
		t.Fatalf("EnsureSessionKey = %q, %v", key, err)
	}
	if got, gerr := SessionKey(ctx, c); gerr != nil || got != key {
		t.Errorf("read back %q, %v; want %q", got, gerr, key)
	}
	if again, aerr := EnsureSessionKey(ctx, io.Discard, c); aerr != nil || again != key {
		t.Errorf("a second call made %q, %v; want %q kept", again, aerr, key)
	}
	shared, err := sharedConfig(ctx, c, twoRDS(), nil)
	if err != nil || shared.SessionKey != key {
		t.Errorf("Pod Identity would use %q, %v; want %q", shared.SessionKey, err, key)
	}
}

// A key Pod Identity already made is the one returned, and nothing else in
// its config is touched.
func TestEnsureSessionKeyKeepsAnExistingConfig(t *testing.T) {
	ctx := context.Background()
	existing := podidentity.Config{SessionKey: "the-key", ClusterName: "c", Associations: []podidentity.Association{{
		Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::111122223333:role/api", ID: "a-1",
	}}}
	b, err := json.Marshal(existing)
	if err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: PodIdentitySecret, Namespace: Namespace},
		Data:       map[string][]byte{"config.json": b},
	})
	key, err := EnsureSessionKey(ctx, io.Discard, &kube.Client{CS: cs})
	if err != nil || key != "the-key" {
		t.Fatalf("EnsureSessionKey = %q, %v", key, err)
	}
	s, err := cs.CoreV1().Secrets(Namespace).Get(ctx, PodIdentitySecret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(s.Data["config.json"]) != string(b) {
		t.Errorf("the config was rewritten:\n%s", s.Data["config.json"])
	}
}
