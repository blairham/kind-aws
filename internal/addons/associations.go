// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/output"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// Runtime associations (kind-aws pod-identity create) are stored beside the
// declared ones: their declarations in the pod-identity Secret's config
// (podidentity.Config.Runtime), and their keys and ids in its Associations
// like any other. A change is applied the way install applies kind-aws.yml's,
// from the file install last applied (ClusterConfigSecret) with the runtime
// associations added, so the webhook, the agent, the S3 identities and RDS
// IAM's localiam treat both kinds the same.

// ClusterConfigSecret holds the kind-aws.yml install last applied, and the
// image it ran, so a runtime association change can re-apply the add-ons
// that depend on the associations without the file.
const ClusterConfigSecret = "kind-aws-config"

// associationsLease serializes association changes (and installs): each
// reads the associations, changes them and applies the result.
const associationsLease = "pod-identity-associations"

// How long an association change may hold the lease before another may
// take it over (a process that died holding it), and wait for it.
const (
	leaseSeconds = int32(600)
	leaseWait    = 15 * time.Minute
)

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
// them has rolled to the result, so a pod created once it returns is
// matched. It returns the associations after the change.
func ChangeAssociations(ctx context.Context, w io.Writer, c *kube.Client, change Change) (*podidentity.Config, error) {
	f, o, err := loadClusterConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	release, err := acquire(ctx, w, c)
	if err != nil {
		return nil, err
	}
	defer release()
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
	// wait skips Pod Identity when nothing is declared any more, but it is
	// still installed and rolling to a config without the association.
	const timeout = 5 * time.Minute
	if err := c.WaitDeployment(ctx, Namespace, webhookName, timeout); err != nil {
		return nil, err
	}
	// The STS stand-in too, so a created association's keys are answered and
	// a deleted one's refused once this returns.
	if err := c.WaitDeployment(ctx, Namespace, stsName, timeout); err != nil {
		return nil, err
	}
	return shared, c.WaitDaemonSet(ctx, Namespace, agentName, timeout)
}

// applyAssociations applies every add-on that depends on the associations:
// RDS IAM's localiam, the S3 identities, and Pod Identity itself with the
// STS stand-in.
func applyAssociations(
	ctx context.Context, w io.Writer, c *kube.Client, f *config.File, runtime []config.Association, o Options,
) (*podidentity.Config, error) {
	// Built once: the S3 identities, the pod identity config and the RDS
	// stand-ins' localiam must carry the same keys.
	shared, err := sharedConfig(ctx, c, f, runtime)
	if err != nil {
		return nil, err
	}
	if err := rds(ctx, w, c, DefaultInstance(), f, podIdentityKeys(shared), shared.SessionKey); err != nil {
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

// acquire takes the associations lease, waiting for another holder to
// release it or for its lease to expire. The returned function releases it.
func acquire(ctx context.Context, w io.Writer, c *kube.Client) (func(), error) {
	host, _ := os.Hostname() //nolint:errcheck // only names the holder
	holder := fmt.Sprintf("%s/%d/%s", host, os.Getpid(), randomHex(4))
	leases := c.CS.CoordinationV1().Leases(Namespace)
	secs := leaseSeconds
	waited := false
	var uid types.UID
	err := kube.Poll(ctx, leaseWait, func(ctx context.Context) (bool, error) {
		now := metav1.NewMicroTime(time.Now())
		l, err := leases.Create(ctx, &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: associationsLease, Namespace: Namespace, Labels: labels("pod-identity")},
			Spec: coordinationv1.LeaseSpec{
				HolderIdentity: &holder, LeaseDurationSeconds: &secs, AcquireTime: &now, RenewTime: &now,
			},
		}, metav1.CreateOptions{FieldManager: kube.FieldManager})
		if err == nil {
			uid = l.UID
			return true, nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return false, err
		}
		l, err = leases.Get(ctx, associationsLease, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil // released in between: try again
		}
		if err != nil {
			return false, err
		}
		if !leaseExpired(l, time.Now()) {
			if !waited {
				output.Progress(w, "waiting for another association change (%s)", deref(l.Spec.HolderIdentity))
				waited = true
			}
			return false, nil
		}
		l.Spec.HolderIdentity, l.Spec.AcquireTime, l.Spec.RenewTime, l.Spec.LeaseDurationSeconds = &holder, &now, &now, &secs
		l, err = leases.Update(ctx, l, metav1.UpdateOptions{FieldManager: kube.FieldManager})
		if apierrors.IsConflict(err) {
			return false, nil // another took it over first
		}
		if err != nil {
			return false, err
		}
		uid = l.UID
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("taking the %s/%s lease: %w", Namespace, associationsLease, err)
	}
	// Released without the caller's cancellation: a change that was
	// canceled still lets the next one go, rather than leaving the lease to
	// expire.
	done := context.WithoutCancel(ctx)
	return func() {
		pre := metav1.Preconditions{UID: &uid}
		// A lease left behind only delays the next change until it expires.
		_ = leases.Delete(done, associationsLease, //nolint:errcheck // see above
			metav1.DeleteOptions{Preconditions: &pre})
	}, nil
}

// leaseExpired reports whether l's holder has had it longer than it asked.
func leaseExpired(l *coordinationv1.Lease, now time.Time) bool {
	if l.Spec.RenewTime == nil || l.Spec.LeaseDurationSeconds == nil {
		return true
	}
	return now.After(l.Spec.RenewTime.Add(time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second))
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
