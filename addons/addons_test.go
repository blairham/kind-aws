// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"errors"
	"testing"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/stack"
)

var _ addon.Addon = Services(ServicesOptions{})

// fakeServices is the services add-on against a fake cluster that has
// CoreDNS and nothing of kind-aws's.
func fakeServices(t *testing.T, o ServicesOptions) *services {
	t.Helper()
	cs := fake.NewClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: "kube-system"},
		Data:       map[string]string{"Corefile": ".:53 {\n    forward . /etc/resolv.conf\n}\n"},
	})
	return &services{opts: o, client: func(context.Context, cluster.Session) (*kube.Client, error) {
		return &kube.Client{CS: cs}, nil
	}}
}

func TestServicesRefusesOptionsItCannotActOn(t *testing.T) {
	f, err := config.ParseServices([]byte("s3: {buckets: [data]}\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]ServicesOptions{
		"no file":      {Namespace: "team-a"},
		"no namespace": {File: f},
		"kind-aws's":   {File: f, Namespace: stack.Namespace},
	} {
		t.Run(name, func(t *testing.T) {
			a := fakeServices(t, o)
			var oe *cluster.OptionsError
			if _, err := a.Install(t.Context(), nil); !errors.As(err, &oe) {
				t.Errorf("Install: %v, want an OptionsError", err)
			}
			if name == "no file" {
				return
			}
			if err := a.Uninstall(t.Context(), nil); !errors.As(err, &oe) {
				t.Errorf("Uninstall: %v, want an OptionsError", err)
			}
		})
	}
}

// A namespace with no instance is not installed, not an error.
func TestServicesStatusOfNothingIsNotInstalled(t *testing.T) {
	st, err := fakeServices(t, ServicesOptions{Namespace: "team-a"}).Status(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.Installed || st.Ready || len(st.Endpoints) > 0 {
		t.Errorf("status = %+v, want nothing installed", st)
	}
}

func TestServicesStatusIsReadyOnlyWithEveryReplica(t *testing.T) {
	st := &stack.Status{
		Workloads: []stack.Workload{{Name: "orders", Ready: 1, Want: 1}, {Name: "s3", Ready: 0, Want: 1}},
		Endpoints: []stack.Endpoint{{Component: "s3", Namespace: "team-a", Service: "s3", Port: 443}},
	}
	got := servicesStatus(st)
	if !got.Installed || got.Ready {
		t.Errorf("installed %t ready %t, want installed and not ready", got.Installed, got.Ready)
	}
	want := addon.Endpoint{Name: "s3/s3", Namespace: "team-a", Service: "s3", Port: 443}
	if len(got.Endpoints) != 1 || got.Endpoints[0] != want {
		t.Errorf("endpoints = %+v, want [%+v]", got.Endpoints, want)
	}
	st.Workloads[1].Ready = 1
	if !servicesStatus(st).Ready {
		t.Error("not ready with every replica")
	}
	if servicesStatus(&stack.Status{}).Ready {
		t.Error("ready with no workloads at all")
	}
}

// ParseServices reads only what it is given: a variable expands from getenv,
// never from the process's environment.
func TestParseServicesReadsNoEnvironment(t *testing.T) {
	t.Setenv("KIND_AWS_TEST_PASSWORD", "from-the-environment")
	const file = "rds:\n  - endpoint: orders.abc123.us-east-1.rds.amazonaws.com\n" +
		"    version: \"8.4\"\n    masterUsername: admin\n    masterPassword: ${KIND_AWS_TEST_PASSWORD}\n"
	f, err := config.ParseServices([]byte(file), func(string) string { return "from-getenv" })
	if err != nil {
		t.Fatal(err)
	}
	if got := f.RDS[0].MasterPassword; got != "from-getenv" {
		t.Errorf("password = %q, want from-getenv", got)
	}
}
