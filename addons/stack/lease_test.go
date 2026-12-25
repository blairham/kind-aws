// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/kindstack-io/kind-aws/addons/kube"
)

func lease(holder string, renewed time.Time) *coordinationv1.Lease {
	secs := int32(60)
	t := metav1.NewMicroTime(renewed)
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: associationsLease, Namespace: Namespace},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &secs, RenewTime: &t},
	}
}

// heldLease is the cluster's lease, nil when there is none.
func heldLease(ctx context.Context, t *testing.T, cs *fake.Clientset) *coordinationv1.Lease {
	t.Helper()
	l, err := cs.CoordinationV1().Leases(Namespace).Get(ctx, associationsLease, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLeaseExpiry(t *testing.T) {
	now := time.Now()
	if leaseExpired(lease("a", now.Add(-30*time.Second)), now) {
		t.Error("a lease renewed 30s ago for 60s has expired")
	}
	if !leaseExpired(lease("a", now.Add(-61*time.Second)), now) {
		t.Error("a lease renewed 61s ago for 60s has not expired")
	}
}

// The lease is taken when free, taken over when its holder's time ran out,
// and gone once the change is done.
func TestWithLeaseTakesAFreeOrExpiredLease(t *testing.T) {
	for name, cs := range map[string]*fake.Clientset{
		"free":    fake.NewClientset(),
		"expired": fake.NewClientset(lease("dead", time.Now().Add(-time.Hour))),
	} {
		ran, ctx := false, context.Background()
		err := withLease(ctx, io.Discard, &kube.Client{CS: cs}, func(ctx context.Context) error {
			ran = true
			if l := heldLease(ctx, t, cs); l == nil || deref(l.Spec.HolderIdentity) == "dead" || leaseExpired(l, time.Now()) {
				t.Errorf("%s: the lease during the change = %+v", name, l)
			}
			return nil
		})
		if err != nil || !ran {
			t.Fatalf("%s: ran %t, %v", name, ran, err)
		}
		if l := heldLease(ctx, t, cs); l != nil {
			t.Fatalf("%s: the lease is still there after the change: %+v", name, l)
		}
	}
}

// A live holder's lease is waited for, not taken, and giving up says who has
// it and until when.
func TestWithLeaseWaitsForALiveHolder(t *testing.T) {
	alive := lease("alive", time.Now())
	cs := fake.NewClientset(alive)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	err := withLease(ctx, &out, &kube.Client{CS: cs}, func(context.Context) error {
		t.Error("the change ran under another holder's lease")
		return nil
	})
	want := "held by alive, expires " + leaseExpiry(alive).Local().Format(time.RFC3339)
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(out.String(), want) {
		t.Errorf("want %q in the error %v and the output %q", want, err, out.String())
	}
	if l := heldLease(context.Background(), t, cs); l == nil || deref(l.Spec.HolderIdentity) != "alive" {
		t.Fatalf("the holder's lease = %+v", l)
	}
}

// A change that takes many times the lease's duration keeps it throughout.
func TestALongChangeKeepsTheLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cs := fake.NewClientset()
		err := withLease(context.Background(), io.Discard, &kube.Client{CS: cs}, func(ctx context.Context) error {
			for range 600 {
				time.Sleep(time.Second)
				if l := heldLease(ctx, t, cs); l == nil || leaseExpired(l, time.Now()) {
					t.Fatalf("the lease expired during the change: %+v", l)
				}
			}
			return ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

// A change whose lease another process took over is canceled, says so, and
// leaves the new holder's lease alone.
func TestALostLeaseStopsTheChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cs := fake.NewClientset()
		err := withLease(context.Background(), io.Discard, &kube.Client{CS: cs}, func(ctx context.Context) error {
			if _, err := cs.CoordinationV1().Leases(Namespace).Update(ctx, lease("thief", time.Now()),
				metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Minute):
				return errors.New("the change was not canceled")
			}
		})
		if !errors.Is(err, errLeaseLost) || !strings.Contains(err.Error(), "held by thief") {
			t.Errorf("a change that lost its lease: %v", err)
		}
		if l := heldLease(context.Background(), t, cs); l == nil || deref(l.Spec.HolderIdentity) != "thief" {
			t.Errorf("the new holder's lease = %+v", l)
		}
	})
}

// leaseServer is an API server with one thing in it, the associations lease,
// so a separate process can hold it.
type leaseServer struct {
	lease   *coordinationv1.Lease
	version int
	mu      sync.Mutex
}

func (s *leaseServer) get() *coordinationv1.Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lease.DeepCopy()
}

func (s *leaseServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	gr := schema.GroupResource{Group: "coordination.k8s.io", Resource: "leases"}
	refuse := func(e *apierrors.StatusError) {
		w.WriteHeader(int(e.ErrStatus.Code))
		_ = json.NewEncoder(w).Encode(e.ErrStatus)
	}
	var in coordinationv1.Lease
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			refuse(apierrors.NewBadRequest(err.Error()))
			return
		}
	}
	switch {
	case r.Method == http.MethodPost && s.lease != nil:
		refuse(apierrors.NewAlreadyExists(gr, associationsLease))
		return
	case r.Method != http.MethodPost && s.lease == nil:
		refuse(apierrors.NewNotFound(gr, associationsLease))
		return
	case r.Method == http.MethodPut && in.ResourceVersion != s.lease.ResourceVersion:
		refuse(apierrors.NewConflict(gr, associationsLease, errors.New("changed")))
		return
	case r.Method == http.MethodDelete:
		s.lease = nil
		_ = json.NewEncoder(w).Encode(metav1.Status{Status: metav1.StatusSuccess})
		return
	case r.Method != http.MethodGet:
		s.version++
		in.ResourceVersion = strconv.Itoa(s.version)
		s.lease = &in
	}
	_ = json.NewEncoder(w).Encode(s.lease)
}

// leaseServerClient speaks JSON, the only encoding leaseServer reads.
func leaseServerClient(url string) (*kube.Client, error) {
	return kube.New(&rest.Config{Host: url, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
}

// leaseHolderEnv makes the test binary a process holding the lease of the
// API server it names (TestLeaseHolderProcess).
const leaseHolderEnv = "KIND_AWS_TEST_LEASE_SERVER"

// TestLeaseHolderProcess is not a test but the process the next two kill: a
// change that never ends, printing as it goes.
func TestLeaseHolderProcess(t *testing.T) {
	url := os.Getenv(leaseHolderEnv)
	if url == "" {
		t.Skip("run by the tests that kill it")
	}
	c, err := leaseServerClient(url)
	if err != nil {
		t.Fatal(err)
	}
	err = withLease(context.Background(), os.Stdout, c, func(ctx context.Context) error {
		for ctx.Err() == nil {
			_, _ = os.Stdout.WriteString("holding\n")
			time.Sleep(50 * time.Millisecond)
		}
		return ctx.Err()
	})
	_, _ = os.Stderr.WriteString("the holder: " + err.Error() + "\n")
}

// startHolder runs a process that holds s's lease, returning it and what it
// prints, once it holds it.
func startHolder(t *testing.T, url string) (*exec.Cmd, io.ReadCloser) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLeaseHolderProcess$")
	cmd.Env = append(os.Environ(), leaseHolderEnv+"="+url)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	cmd.Stdout, cmd.Stderr = w, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		if lines.Text() == "holding" {
			return cmd, r
		}
	}
	t.Fatalf("the holder never held the lease: %v", cmd.Wait())
	return nil, nil
}

// A holder killed outright (SIGKILL releases nothing) blocks the next change
// for the lease's short duration and no longer (kind-aws#68).
func TestAKilledHolderBlocksTheNextChangeBriefly(t *testing.T) {
	s := &leaseServer{}
	srv := httptest.NewServer(s)
	defer srv.Close()
	cmd, _ := startHolder(t, srv.URL)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if s.get() == nil {
		t.Fatal("the killed holder released its lease: this test would prove nothing")
	}
	c, err := leaseServerClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	killed := time.Now()
	if err := withLease(ctx, io.Discard, c, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("a change %s after the holder was killed: %v", time.Since(killed).Round(time.Second), err)
	}
}

// A holder told to stop, or whose output nobody reads any more, releases the
// lease before it ends.
func TestAStoppedHolderReleasesTheLease(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE} {
		t.Run(sig.String(), func(t *testing.T) {
			s := &leaseServer{}
			srv := httptest.NewServer(s)
			defer srv.Close()
			cmd, out := startHolder(t, srv.URL)
			if sig == syscall.SIGPIPE {
				_ = out.Close() // its next line raises it
			} else {
				go func() { _, _ = io.Copy(io.Discard, out) }()
				if err := cmd.Process.Signal(sig); err != nil {
					t.Fatal(err)
				}
			}
			_ = cmd.Wait()
			if l := s.get(); l != nil {
				t.Errorf("the lease is left behind: %s", describeLease(l))
			}
		})
	}
}
