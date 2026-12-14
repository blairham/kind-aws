// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestMetricsServerObjects(t *testing.T) {
	objs, err := MetricsServerObjects()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	var args []string
	for _, o := range objs {
		u, ok := o.(*unstructured.Unstructured)
		if !ok {
			t.Fatalf("%T is not unstructured", o)
		}
		kinds[u.GetKind()] = true
		if u.GetKind() == "Deployment" {
			cs, _, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
			c, ok := cs[0].(map[string]any)
			if !ok {
				t.Fatalf("container is %T", cs[0])
			}
			args, _, _ = unstructured.NestedStringSlice(c, "args")
		}
	}
	for _, k := range []string{"ServiceAccount", "ClusterRole", "Deployment", "Service", "APIService"} {
		if !kinds[k] {
			t.Errorf("no %s in the manifest", k)
		}
	}
	if !slices.Contains(args, kubeletInsecureTLS) {
		t.Errorf("Deployment args %v lack %s", args, kubeletInsecureTLS)
	}
	if n := len(slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a != kubeletInsecureTLS })); n != 1 {
		t.Errorf("%s appears %d times", kubeletInsecureTLS, n)
	}
}
