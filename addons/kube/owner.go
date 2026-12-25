// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kube

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// AppliedByKindAWS reports whether kind-aws's server-side apply (field
// manager FieldManager) owns any of obj's fields: what tells a component
// kind-aws installed from the same component installed by someone else,
// since both carry the upstream release's names and labels.
func AppliedByKindAWS(obj metav1.Object) bool {
	for _, m := range obj.GetManagedFields() {
		if m.Manager == FieldManager && m.Operation == metav1.ManagedFieldsOperationApply {
			return true
		}
	}
	return false
}
