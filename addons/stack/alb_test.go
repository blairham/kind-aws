// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"slices"
	"strings"
	"testing"

	"github.com/blairham/kind-aws/addons/config"
)

// On kind-aws's own cluster the router's Service is in kind-aws's class and
// the Ingresses' status its host address; on another, the cluster's default
// load balancer publishes it and the status is the address that gives it.
// The listener-to-published-port mapping holds on both.
func TestTheALBIsPublishedByTheClustersLoadBalancer(t *testing.T) {
	f, err := config.Parse([]byte("name: web\nloadBalancer:\n  alb:\n    ports: {\"80\": 8080}\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	args := func(o Options) []string {
		return albDeployment(f, o, map[string]string{}).Spec.Template.Spec.Containers[0].Args
	}
	own := args(Options{})
	for _, want := range []string{"-class=" + config.OwnClass, "-address=" + f.LoadBalancer.Address, "-host-port=80=8080"} {
		if !slices.Contains(own, want) {
			t.Errorf("kind-aws's cluster: args %q lack %q", own, want)
		}
	}
	if slices.Contains(own, "-service-address") {
		t.Errorf("kind-aws's cluster: args %q take the Service's address", own)
	}
	other := args(Options{ClusterLoadBalancer: true})
	if !slices.Contains(other, "-service-address") || !slices.Contains(other, "-host-port=80=8080") {
		t.Errorf("another cluster: args %q, want -service-address and the port mapping", other)
	}
	for _, a := range other {
		if strings.HasPrefix(a, "-class=") || strings.HasPrefix(a, "-address=") {
			t.Errorf("another cluster: args %q name %q", other, a)
		}
	}
}
