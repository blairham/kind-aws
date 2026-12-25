// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"context"
	"fmt"
	"io"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/kindstack-io/kind-aws/addons/internal/output"
)

// Delete deletes objs by kind, namespace and name, in reverse order (so a
// list Apply took in dependency order is torn down the other way). An
// object that is already gone, or whose kind the cluster no longer serves,
// is skipped.
func (c *Client) Delete(ctx context.Context, w io.Writer, objs ...runtime.Object) error {
	policy := metav1.DeletePropagationBackground
	for _, o := range slices.Backward(objs) {
		u, err := toUnstructured(o)
		if err != nil {
			return err
		}
		r, ok, err := c.resource(u.GetAPIVersion(), u.GetKind(), u.GetNamespace())
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		err = r.Delete(ctx, u.GetName(), metav1.DeleteOptions{PropagationPolicy: &policy})
		switch {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return fmt.Errorf("deleting %s %s: %w", u.GetKind(), name(u), err)
		}
		if w != nil {
			output.Progress(w, "  deleted %s %s", u.GetKind(), name(u))
		}
	}
	return nil
}
