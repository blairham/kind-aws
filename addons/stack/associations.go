// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

// Runtime associations (kind-aws pod-identity create) are stored beside the
// declared ones: their declarations in the pod-identity Secret's config
// (podidentity.Config.Runtime), and their ids in its Associations like any
// other. A change is applied the way install applies kind-aws.yml's,
// from the file install last applied (ClusterConfigSecret) with the runtime
// associations added, so the webhook, the agent, the S3 identities and RDS
// IAM's localiam treat both kinds the same.

// ClusterConfigSecret holds the kind-aws.yml install last applied, and the
// image it ran, so a runtime association change can re-apply the add-ons
// that depend on the associations without the file.
const ClusterConfigSecret = "kind-aws-config"

// ErrNoPodIdentity is a cluster association commands cannot change.
var ErrNoPodIdentity = errors.New("no kind-aws Pod Identity")

// storedConfig is ClusterConfigSecret's content.
type storedConfig struct {
	File    *config.File `json:"file"`
	Image   string       `json:"image"`
	ImageID string       `json:"imageId,omitempty"`
}

// saveClusterConfig records the file and options an install applied.
func saveClusterConfig(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, o Options) error {
	b, err := json.Marshal(storedConfig{File: f, Image: o.Image, ImageID: o.ImageID})
	if err != nil {
		return err
	}
	return c.Apply(ctx, w, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: ClusterConfigSecret, Namespace: Namespace, Labels: labels("config")},
		Data:       map[string][]byte{"config.json": b},
	})
}

// loadClusterConfig reads what saveClusterConfig recorded. A cluster
// without it is refused, saying what it is instead.
func loadClusterConfig(ctx context.Context, c *kube.Client) (*config.File, Options, error) {
	data, err := existingSecret(ctx, c, ClusterConfigSecret)
	if err != nil {
		return nil, Options{}, err
	}
	b, ok := data["config.json"]
	if !ok {
		return nil, Options{}, notKindAWS(ctx, c)
	}
	var s storedConfig
	if err := json.Unmarshal(b, &s); err != nil || s.File == nil {
		return nil, Options{}, fmt.Errorf(
			"the %s/%s Secret is unreadable: run kind-aws install",
			Namespace,
			ClusterConfigSecret,
		)
	}
	return s.File, Options{Image: s.Image, ImageID: s.ImageID}, nil
}

// notKindAWS says why a cluster has no record of an install.
func notKindAWS(ctx context.Context, c *kube.Client) error {
	_, err := c.CS.CoreV1().Secrets(Namespace).Get(ctx, PodIdentitySecret, metav1.GetOptions{})
	switch {
	case err == nil:
		return fmt.Errorf("%w here yet: it was installed by an older kind-aws; run kind-aws install once with this one",
			ErrNoPodIdentity)
	case !apierrors.IsNotFound(err):
		return err
	}
	return fmt.Errorf("%w: this is not a cluster kind-aws create made, and Pod Identity runs only there. "+
		"A services instance (kind-aws services install) has static keys instead: declare podIdentity: "+
		"in its file", ErrNoPodIdentity)
}

// withRuntime is f with the runtime associations added after its own.
func withRuntime(f *config.File, runtime []config.Association) *config.File {
	m := *f
	m.PodIdentity = append(slices.Clone(f.PodIdentity), runtime...)
	return &m
}

// Associations returns the cluster's associations, declared and runtime. A
// cluster that never had one returns an empty config; one kind-aws did not
// make is refused.
func Associations(ctx context.Context, c *kube.Client) (*podidentity.Config, error) {
	if _, _, err := loadClusterConfig(ctx, c); err != nil {
		return nil, err
	}
	return previousConfig(ctx, c)
}

// Change is a change to the runtime associations: given the cluster's
// associations now and the runtime declarations, it returns the new runtime
// declarations.
type Change func(now *podidentity.Config, runtime []config.Association) ([]config.Association, error)

// ChangeAssociations applies a change to the runtime associations as
// install applies kind-aws.yml's, and waits until every add-on that reads
// them holds the result, so a pod created once it returns is matched and its
// credentials are accepted everywhere. It restarts nothing (kind-aws#61). It returns the associations after the change.
func ChangeAssociations(ctx context.Context, w io.Writer, c *kube.Client, change Change) (*podidentity.Config, error) {
	if _, _, err := loadClusterConfig(ctx, c); err != nil {
		return nil, err
	}
	var shared *podidentity.Config
	err := withLease(ctx, w, c, func(ctx context.Context) (err error) {
		shared, err = changeAssociations(ctx, w, c, change)
		return err
	})
	if err != nil {
		return nil, err
	}
	return shared, nil
}

// changeAssociations is ChangeAssociations once it holds the lease.
func changeAssociations(
	ctx context.Context, w io.Writer, c *kube.Client, change Change,
) (*podidentity.Config, error) {
	// Read under the lease: an install this one waited for has written it.
	f, o, err := loadClusterConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	now, err := previousConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	runtime, err := change(now, slices.Clone(now.Runtime))
	if err != nil {
		return nil, err
	}
	merged := withRuntime(f, runtime)
	if verr := merged.Validate(); verr != nil {
		return nil, verr
	}
	shared, err := applyAssociations(ctx, w, c, merged, runtime, o)
	if err != nil {
		return nil, err
	}
	if err := wait(ctx, w, c, merged); err != nil {
		return nil, err
	}
	// Nothing rolls for an association: the webhook and the agent read it per
	// request from the Secret applyAssociations wrote, SeaweedFS holds none
	// (sessions carry their grants), and localiam reloads its files. What is
	// left to wait for is localiam taking the change up.
	if err := waitLocalIAM(ctx, w, c, merged, 3*time.Minute); err != nil {
		return nil, err
	}
	return shared, nil
}

// applyAssociations applies every add-on that depends on the associations:
// RDS IAM's localiam, the S3 identities, and Pod Identity itself with the
// STS stand-in.
func applyAssociations(
	ctx context.Context, w io.Writer, c *kube.Client, f *config.File, runtime []config.Association, o Options,
) (*podidentity.Config, error) {
	// Built once: SeaweedFS, the agent and every localiam must hold the same
	// session key.
	shared, err := sharedConfig(ctx, c, f, runtime)
	if err != nil {
		return nil, err
	}
	if err := rds(ctx, w, c, DefaultInstance(), f, nil, shared.SessionKey); err != nil {
		return nil, err
	}
	// After cert-manager, as RDS: transit encryption's certificates come
	// from its CA. Here, so that IAM users' grants follow the associations.
	if err := elasticache(ctx, w, c, DefaultInstance(), f, nil, shared.SessionKey); err != nil {
		return nil, err
	}
	// Here for the same reason: IAM access control's grants follow the
	// associations.
	if err := msk(ctx, w, c, DefaultInstance(), f, nil, shared.SessionKey); err != nil {
		return nil, err
	}
	if err := s3(ctx, w, c, f, shared); err != nil {
		return nil, err
	}
	return shared, podIdentity(ctx, w, c, f, shared, o)
}

// runtimeFor returns the runtime declarations a cluster has, and refuses
// one that a declared association now duplicates: install would otherwise
// have to choose between them.
func runtimeFor(ctx context.Context, c *kube.Client, f *config.File) ([]config.Association, error) {
	prev, err := previousConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, r := range prev.Runtime {
		for _, a := range f.PodIdentity {
			if a.Key() == r.Key() {
				id := ""
				if as, ok := prev.Find(r.Namespace, r.ServiceAccount); ok {
					id = as.ID
				}
				errs = append(errs, fmt.Errorf(
					"podIdentity %s: kind-aws.yml declares it and kind-aws pod-identity create made it (%s); "+
						"delete that one first (kind-aws pod-identity delete -association-id %s)", a.Key(), id, id,
				))
			}
		}
	}
	return prev.Runtime, errors.Join(errs...)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Create is the change that adds an association, refused, as EKS refuses
// it, when the service account already has one.
func Create(a config.Association) Change {
	return func(now *podidentity.Config, runtime []config.Association) ([]config.Association, error) {
		if old, ok := now.Find(a.Namespace, a.ServiceAccount); ok {
			return nil, fmt.Errorf("%s already has an association (%s, %s); delete it first", a.Key(), old.ID, old.RoleARN)
		}
		return append(runtime, a), nil
	}
}

// Delete is the change that removes the association with an id. One that
// kind-aws.yml declares is refused: the next install would bring it back.
func Delete(id string) Change {
	return func(now *podidentity.Config, runtime []config.Association) ([]config.Association, error) {
		a, ok := now.FindID(id)
		if !ok {
			return nil, fmt.Errorf("no association %s", id)
		}
		if !a.Runtime {
			return nil, fmt.Errorf(
				"association %s (%s/%s) is declared in kind-aws.yml: remove it there and run kind-aws install",
				id,
				a.Namespace,
				a.ServiceAccount,
			)
		}
		return slices.DeleteFunc(runtime, func(r config.Association) bool {
			return r.Namespace == a.Namespace && r.ServiceAccount == a.ServiceAccount
		}), nil
	}
}

// InstalledConfig is the file the cluster's last install applied (kind-aws.yml
// as declared, without runtime associations).
func InstalledConfig(ctx context.Context, c *kube.Client) (*config.File, error) {
	f, _, err := loadClusterConfig(ctx, c)
	return f, err
}

// InstalledImage is the kind-aws image the cluster's last install ran its
// components from.
func InstalledImage(ctx context.Context, c *kube.Client) (string, error) {
	_, o, err := loadClusterConfig(ctx, c)
	return o.Image, err
}
