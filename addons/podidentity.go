// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/blairham/cluster-providers/cluster"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/stack"
)

// The instance's record: which runtime associations Install made for it,
// so a later Install replaces those and Uninstall removes them, never one
// somebody else made. It is the ConfigMap kind-aws's target provider for
// kind-compose has always written, so the two agree on an instance.
const (
	recordConfigMap = "kind-aws-project"
	associationsKey = "associations"
)

// identity is where the instance's Pod Identity is served: the session's
// own cluster, or for a layered one (a vcluster) its host, where the pods
// run and the webhook and agent are.
type identity struct {
	client *kube.Client
	names  cluster.NameMap
	// layered is true when client is the host's.
	layered bool
}

func (a *services) identity(ctx context.Context, s cluster.Session, inner *kube.Client) (*identity, error) {
	host, ok := s.Host()
	if !ok {
		return &identity{client: inner}, nil
	}
	if s.Names() == nil {
		return nil, errors.New(ServicesName + ": a layered session with no name map to place associations on its host")
	}
	c, err := a.client(ctx, host)
	if err != nil {
		return nil, err
	}
	return &identity{client: c, names: s.Names(), layered: true}, nil
}

// onHost is association x for a pod of a layered cluster: its pods run on
// the host as the host copy of their ServiceAccount, in the host namespace,
// so that is the one associated, as an association on EKS names a host
// ServiceAccount. On a cluster that is not layered, x is unchanged.
func (id *identity) onHost(x config.Association) (config.Association, error) {
	if !id.layered {
		return x, nil
	}
	o, ok := id.names.HostObject(
		cluster.Object{Resource: "serviceaccounts", Namespace: x.Namespace, Name: x.ServiceAccount},
	)
	if !ok {
		return x, errors.New(ServicesName + ": ServiceAccount " + x.Namespace + "/" + x.ServiceAccount +
			" has no host copy to associate")
	}
	x.Namespace, x.ServiceAccount = o.Namespace, o.Name
	return x, nil
}

// podIdentity is the instance to install and the associations it leaves the
// instance holding. On a cluster with kind-aws's Pod Identity, the file's
// podIdentity entries become runtime associations whose pods are given the
// instance's S3, and the instance accepts the sessions the agent issues, as
// an EKS cluster's pods reach AWS. Anywhere else the instance's static keys
// stand in, and no association is made.
func (a *services) podIdentity(
	ctx context.Context, w io.Writer, id *identity, made []string,
) (stack.Instance, []string, error) {
	in := a.instance()
	if _, err := stack.InstalledConfig(ctx, id.client); errors.Is(err, stack.ErrNoPodIdentity) {
		return in, nil, nil
	} else if err != nil {
		return in, nil, err
	}
	f, ns := a.opts.File, a.opts.Namespace
	want := make([]config.Association, 0, len(f.PodIdentity))
	keys := make([]string, 0, len(f.PodIdentity))
	for _, x := range f.PodIdentity {
		if x.S3Endpoint == "" {
			x.S3Endpoint = stack.InstanceS3Endpoint(f, ns)
		}
		// rds-db:connect is the instance's localiam's, which reads this
		// file: a cluster's own RDS instances are not the instance's.
		x.RDS = nil
		host, err := id.onHost(x)
		if err != nil {
			return in, nil, err
		}
		if id.layered {
			// The host's STS is not resolvable in a layered cluster; the
			// instance's is, and accepts the same sessions, which name the
			// host copy.
			host.STSEndpoint = stack.STSEndpoint(ns)
			if in.SessionServices == nil {
				in.SessionServices = map[string]string{}
			}
			in.SessionServices[x.Key()] = stack.SessionService(host)
		}
		want = append(want, host)
		keys = append(keys, host.Key())
	}
	// Made first: a cluster with no association yet has no Pod Identity,
	// and gets its session key with the first one.
	if len(want) > 0 || len(made) > 0 {
		if _, err := stack.ChangeAssociations(ctx, w, id.client, stack.ReplaceRuntime(made, want)); err != nil {
			return in, nil, err
		}
	}
	key, err := stack.SessionKey(ctx, id.client)
	if err == nil && key == "" && f.S3 != nil {
		// The instance runs S3 before any association brought Pod
		// Identity: it must verify the sessions later ones bring.
		key, err = stack.EnsureSessionKey(ctx, w, id.client)
	}
	in.SessionKey = key
	return in, keys, err
}

// made are the runtime associations an earlier Install recorded in ns.
func made(ctx context.Context, c *kube.Client, ns string) ([]string, error) {
	cm, err := c.CS.CoreV1().ConfigMaps(ns).Get(ctx, recordConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if v := cm.Data[associationsKey]; v != "" {
		return strings.Split(v, ","), nil
	}
	return nil, nil
}

// record is the ConfigMap that lists the associations Install made.
func (a *services) record(keys []string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: recordConfigMap, Namespace: a.opts.Namespace},
		Data:       map[string]string{associationsKey: strings.Join(keys, ",")},
	}
}

// serviceAccounts are the ServiceAccounts the file's podIdentity entries
// name in the instance's namespace.
func (a *services) serviceAccounts() []string {
	var out []string
	for _, x := range a.opts.File.PodIdentity {
		if x.Namespace == a.opts.Namespace && !slices.Contains(out, x.ServiceAccount) {
			out = append(out, x.ServiceAccount)
		}
	}
	return out
}
