// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// LegacyNamespace is the namespace kind-aws's workloads lived in when it was
// called kind-eks. A cluster that has it was installed by kind-eks.
const LegacyNamespace = "kind-eks"

// RefuseLegacy fails for a cluster installed by kind-eks. Every object it
// made (namespace, labels, field manager, CoreDNS blocks, ClusterIssuer, load
// balancer class) carries the old name, so installing kind-aws over it would
// leave two of everything; the cluster is disposable, so it is recreated
// instead of migrated.
func RefuseLegacy(ctx context.Context, cs kubernetes.Interface, cluster string) error {
	_, err := cs.CoreV1().Namespaces().Get(ctx, LegacyNamespace, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("checking for a kind-eks install: %w", err)
	}
	return fmt.Errorf("kind cluster %s was installed by kind-eks, before the rename to kind-aws, and kind-aws "+
		"does not migrate it: recreate it with kind-aws delete, then kind-aws create", cluster)
}
