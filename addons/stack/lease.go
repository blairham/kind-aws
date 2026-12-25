// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordinationclient "k8s.io/client-go/kubernetes/typed/coordination/v1"

	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// associationsLease serializes association changes (and installs): each
// reads the associations, changes them and applies the result.
const associationsLease = "pod-identity-associations"

// The lease is short and renewed while its holder works, so a holder that
// died without releasing it (SIGKILL) blocks the next change for at most
// leaseSeconds (kind-aws#68), however long changes themselves take.
const (
	leaseSeconds = int32(15)
	leaseRenew   = 3 * time.Second
	// leaseRequest bounds one request about the lease, so a hung one leaves
	// time for another before the lease expires.
	leaseRequest = 4 * time.Second
	// leaseWait is how long to wait for holders that are alive.
	leaseWait = 15 * time.Minute
)

// errLeaseLost cancels a change whose lease is no longer its own.
var errLeaseLost = errors.New("another process may be changing the associations now, so this one stopped")

// associationsLock is one process's hold on the lease.
type associationsLock struct {
	leases coordinationclient.LeaseInterface
	holder string
}

// withLease runs change holding the associations lease, waiting for another
// holder to release it or for its lease to expire. change's context ends
// when the lease is lost or the process is told to stop (SIGINT, SIGTERM,
// SIGHUP, or SIGPIPE when nothing reads its output any more); the lease is
// released either way.
func withLease(ctx context.Context, w io.Writer, c *kube.Client, change func(context.Context) error) error {
	host, _ := os.Hostname() //nolint:errcheck // only names the holder
	l := &associationsLock{
		leases: c.CS.CoordinationV1().Leases(Namespace),
		holder: fmt.Sprintf("%s/%d/%s", host, os.Getpid(), randomHex(4)),
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer cancelOnSignal(cancel)()
	// Also after a failed acquire: a canceled request may have taken it.
	defer l.release(context.WithoutCancel(ctx))
	err := l.acquire(ctx, w)
	if err == nil {
		stop := l.keep(ctx, cancel)
		err = change(ctx)
		stop()
	}
	if cause := context.Cause(ctx); err != nil && cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

// cancelOnSignal cancels on the first signal that would end the process,
// until the returned function is called. A second one ends it at once,
// except SIGPIPE: the next line of output would raise it again before the
// lease is released.
func cancelOnSignal(cancel context.CancelCauseFunc) func() {
	got := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(got, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
	go func() {
		select {
		case s := <-got:
			cancel(fmt.Errorf("stopped by a signal (%s)", s))
			signal.Reset(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(got)
		close(done)
	}
}

// acquire takes the lease.
func (l *associationsLock) acquire(ctx context.Context, w io.Writer) error {
	var other *coordinationv1.Lease // the live lease last waited for
	err := kube.Poll(ctx, leaseWait, func(ctx context.Context) (bool, error) {
		took, busy, err := l.tryAcquire(ctx)
		if busy != nil {
			if other == nil || deref(other.Spec.HolderIdentity) != deref(busy.Spec.HolderIdentity) {
				output.Progress(w, "waiting for another association change (%s)", describeLease(busy))
			}
			other = busy
		}
		return took, err
	})
	switch {
	case err == nil:
		return nil
	case other != nil:
		return fmt.Errorf("the %s/%s lease is %s: %w", Namespace, associationsLease, describeLease(other), err)
	}
	return fmt.Errorf("taking the %s/%s lease: %w", Namespace, associationsLease, err)
}

// tryAcquire takes the lease if it is free or expired, and otherwise returns
// the live lease in the way. It returns neither when another process took or
// released the lease in between: try again.
func (l *associationsLock) tryAcquire(ctx context.Context) (took bool, busy *coordinationv1.Lease, err error) {
	_, err = l.leases.Create(ctx, &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: associationsLease, Namespace: Namespace, Labels: labels("pod-identity")},
		Spec:       l.spec(),
	}, metav1.CreateOptions{FieldManager: kube.FieldManager})
	if !apierrors.IsAlreadyExists(err) {
		return err == nil, nil, err
	}
	have, err := l.leases.Get(ctx, associationsLease, metav1.GetOptions{})
	if err == nil {
		if !leaseExpired(have, time.Now()) {
			return false, have, nil
		}
		have.Spec = l.spec()
		_, err = l.leases.Update(ctx, have, metav1.UpdateOptions{FieldManager: kube.FieldManager})
	}
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return false, nil, nil
	}
	return err == nil, nil, err
}

// spec is a lease l takes now.
func (l *associationsLock) spec() coordinationv1.LeaseSpec {
	now, secs := metav1.NewMicroTime(time.Now()), leaseSeconds
	return coordinationv1.LeaseSpec{
		HolderIdentity: &l.holder, LeaseDurationSeconds: &secs, AcquireTime: &now, RenewTime: &now,
	}
}

// keep renews the lease until the returned function is called, and calls
// lost when it can no longer be l's.
func (l *associationsLock) keep(ctx context.Context, lost context.CancelCauseFunc) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(leaseRenew)
		defer t.Stop()
		renewed := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			at := time.Now()
			err := l.renew(ctx)
			switch {
			case err == nil:
				renewed = at
			case ctx.Err() != nil:
				return
			case errors.Is(err, errLeaseLost), time.Since(renewed) > time.Duration(leaseSeconds)*time.Second:
				lost(fmt.Errorf("lost the %s/%s lease: %w", Namespace, associationsLease, err))
				return
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// renew extends l's lease, or returns errLeaseLost when it is not l's.
func (l *associationsLock) renew(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, leaseRequest)
	defer cancel()
	have, err := l.leases.Get(ctx, associationsLease, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w (the lease was deleted)", errLeaseLost)
	}
	if err != nil {
		return err
	}
	if deref(have.Spec.HolderIdentity) != l.holder {
		return fmt.Errorf("%w (the lease is %s)", errLeaseLost, describeLease(have))
	}
	now := metav1.NewMicroTime(time.Now())
	have.Spec.RenewTime = &now
	_, err = l.leases.Update(ctx, have, metav1.UpdateOptions{FieldManager: kube.FieldManager})
	return err
}

// release deletes the lease if it is l's. ctx must outlive the change's own
// cancellation. A lease left behind only delays the next change until it
// expires, so a failure is not reported.
func (l *associationsLock) release(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, leaseRequest)
	defer cancel()
	have, err := l.leases.Get(ctx, associationsLease, metav1.GetOptions{})
	if err != nil || deref(have.Spec.HolderIdentity) != l.holder {
		return
	}
	// The version too: a takeover keeps the UID.
	pre := metav1.Preconditions{UID: &have.UID, ResourceVersion: &have.ResourceVersion}
	_ = l.leases.Delete(ctx, associationsLease, metav1.DeleteOptions{Preconditions: &pre}) //nolint:errcheck // see above
}

// leaseExpiry is when l expires unless its holder renews it. The zero time
// is a lease that does not say, which counts as expired.
func leaseExpiry(l *coordinationv1.Lease) time.Time {
	if l.Spec.RenewTime == nil || l.Spec.LeaseDurationSeconds == nil {
		return time.Time{}
	}
	return l.Spec.RenewTime.Add(time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second)
}

// leaseExpired reports whether l's holder has had it longer than it asked.
func leaseExpired(l *coordinationv1.Lease, now time.Time) bool { return now.After(leaseExpiry(l)) }

// describeLease names a lease's holder and expiry.
func describeLease(l *coordinationv1.Lease) string {
	return fmt.Sprintf("held by %s, expires %s unless renewed",
		deref(l.Spec.HolderIdentity), leaseExpiry(l).Local().Format(time.RFC3339))
}
