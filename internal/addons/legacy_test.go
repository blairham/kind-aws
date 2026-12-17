// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestRefuseLegacy(t *testing.T) {
	ns := func(n string) *corev1.Namespace { return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n}} }
	if err := RefuseLegacy(context.Background(), fake.NewClientset(ns(Namespace)), "c"); err != nil {
		t.Errorf("a kind-aws cluster was refused: %v", err)
	}
	if err := RefuseLegacy(context.Background(), fake.NewClientset(), "c"); err != nil {
		t.Errorf("a fresh cluster was refused: %v", err)
	}
	err := RefuseLegacy(context.Background(), fake.NewClientset(ns(LegacyNamespace)), "c")
	if err == nil || !strings.Contains(err.Error(), "recreate it") {
		t.Errorf("a kind-eks cluster: err = %v, want a refusal that says to recreate it", err)
	}
}
