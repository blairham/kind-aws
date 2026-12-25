// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"slices"
	"testing"

	admissionregv1 "k8s.io/api/admissionregistration/v1"
)

// The webhook fails closed: a pod created while no webhook answers is refused
// rather than started without its identity, and the webhook's own namespace
// and kube-system stay out of its reach, so it can always start.
func TestPodIdentityWebhookFailsClosed(t *testing.T) {
	cfg := mutatingWebhook([]byte("ca"))
	if len(cfg.Webhooks) == 0 {
		t.Fatal("no webhooks")
	}
	for _, wh := range cfg.Webhooks {
		if wh.FailurePolicy == nil || *wh.FailurePolicy != admissionregv1.Fail {
			t.Errorf("%s: failurePolicy is not Fail", wh.Name)
		}
		var excluded []string
		for _, r := range wh.NamespaceSelector.MatchExpressions {
			excluded = append(excluded, r.Values...)
		}
		for _, ns := range []string{Namespace, "kube-system"} {
			if !slices.Contains(excluded, ns) {
				t.Errorf("%s: namespace %s is not excluded: the webhook could refuse its own pods", wh.Name, ns)
			}
		}
	}
}
