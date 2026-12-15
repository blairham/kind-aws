// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lb

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// fakeDocker is an engine with no containers whose start answers status.
func fakeDocker(t *testing.T, status *int) *dockerAPI {
	t.Helper()
	// Not t.TempDir(): a unix socket's path must be short.
	dir, err := os.MkdirTemp("", "lb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rerr := os.RemoveAll(dir); rerr != nil {
			t.Error(rerr)
		}
	})
	sock := filepath.Join(dir, "d.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := ""
		switch {
		case strings.HasPrefix(r.URL.Path, "/containers/json"):
			body = "[]"
		case strings.HasSuffix(r.URL.Path, "/create"):
			body = `{"Id":"x"}`
		case strings.HasSuffix(r.URL.Path, "/start"):
			w.WriteHeader(*status)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Error(err)
		}
	}))
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return newDockerAPI(sock)
}

// A Service's status carries the address only while its ports are published.
func TestStatusFollowsPublishing(t *testing.T) {
	class := "c"
	cs := fake.NewClientset(&corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "svc"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeLoadBalancer, LoadBalancerClass: &class,
			Ports: []corev1.ServicePort{{Port: 8081, NodePort: 30001}},
		},
	})
	status := http.StatusNoContent
	c := &Controller{
		CS: cs, Log: log.New(io.Discard, "", 0), docker: fakeDocker(t, &status),
		Cluster: "k", Address: "127.0.0.1", Classes: []string{class},
	}
	for _, step := range []struct {
		want  string
		start int
	}{
		{start: http.StatusInternalServerError, want: ""},
		{start: http.StatusNoContent, want: "127.0.0.1"},
		{start: http.StatusInternalServerError, want: ""},
	} {
		status = step.start
		if err := c.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := cs.CoreV1().Services("ns").Get(t.Context(), "svc", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if ing := s.Status.LoadBalancer.Ingress; len(ing) > 0 {
			got = ing[0].IP
		}
		if got != step.want {
			t.Errorf("docker start answering %d: status %q, want %q", step.start, got, step.want)
		}
	}
	ports, err := c.Ports(t.Context())
	if err != nil || len(ports) != 1 || ports[0] != (Port{Service: "ns/svc", Port: 8081}) {
		t.Errorf("Ports = %v, %v", ports, err)
	}
}
