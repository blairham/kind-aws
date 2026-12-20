// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// SessionKey is a kind-aws cluster's Pod Identity session key, "" for a
// cluster without kind-aws's Pod Identity. A services instance given it
// (Instance.SessionKey) accepts the cluster's per-pod sessions.
func SessionKey(ctx context.Context, c *kube.Client) (string, error) {
	cfg, err := previousConfig(ctx, c)
	if err != nil {
		return "", err
	}
	return cfg.SessionKey, nil
}

// InstanceS3Endpoint is the in-cluster URL of the S3 stand-in a services
// instance in ns runs for f, "" when f has none.
func InstanceS3Endpoint(f *config.File, ns string) string {
	if f.S3 == nil {
		return ""
	}
	return s3Endpoint(Instance{Namespace: ns}, f.S3.Port)
}

// ReplaceRuntime is the change that replaces the runtime associations an
// owner made earlier (made, by key) with want. A service account another
// association already holds, declared or made by someone else, is refused,
// as Create refuses it: a project never takes another's association over.
func ReplaceRuntime(made []string, want []config.Association) Change {
	return func(now *podidentity.Config, runtime []config.Association) ([]config.Association, error) {
		// One identical to what is wanted is the owner's too: an install that
		// failed after making it never recorded it.
		runtime = slices.DeleteFunc(runtime, func(r config.Association) bool {
			return slices.Contains(made, r.Key()) ||
				slices.ContainsFunc(want, func(a config.Association) bool { return reflect.DeepEqual(a, r) })
		})
		for _, a := range want {
			if slices.ContainsFunc(runtime, func(r config.Association) bool { return r.Key() == a.Key() }) {
				old, _ := now.Find(a.Namespace, a.ServiceAccount)
				return nil, fmt.Errorf("%s already has an association another owner made (%s); delete it first", a.Key(), old.ID)
			}
			if old, ok := now.Find(a.Namespace, a.ServiceAccount); ok && !old.Runtime {
				return nil, fmt.Errorf("%s already has an association the cluster's kind-aws.yml declares (%s)", a.Key(), old.ID)
			}
		}
		return append(runtime, want...), nil
	}
}

// componentServiceAccount labels a ServiceAccount EnsureServiceAccounts made.
const componentServiceAccount = "service-account"

// EnsureServiceAccounts makes each named ServiceAccount in ns that does not
// exist yet: a podIdentity entry names the one its pods run as, and a
// compose project has no way to declare one. One that exists is left as it
// is; the ones made here go with the services (UninstallServices).
func EnsureServiceAccounts(ctx context.Context, w io.Writer, c *kube.Client, ns string, names []string) error {
	for _, n := range names {
		_, err := c.CS.CoreV1().ServiceAccounts(ns).Create(ctx, &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: ns, Labels: labels(componentServiceAccount)},
		}, metav1.CreateOptions{})
		switch {
		case apierrors.IsAlreadyExists(err):
		case err != nil:
			return fmt.Errorf("service account %s/%s: %w", ns, n, err)
		default:
			output.Progress(w, "  created ServiceAccount %s/%s", ns, n)
		}
	}
	return nil
}
