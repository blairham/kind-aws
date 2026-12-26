// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"strings"
	"testing"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
)

// fakeSession is a session that is layered on host when host is set.
type fakeSession struct {
	host  cluster.Session
	names cluster.NameMap
}

func (fakeSession) Cluster() engine.Cluster                    { return engine.Cluster{Provider: "fake", Name: "c"} }
func (fakeSession) Kubeconfig(context.Context) ([]byte, error) { return nil, nil }
func (fakeSession) Capabilities() cluster.Capabilities         { return cluster.Capabilities{} }
func (s fakeSession) Host() (cluster.Session, bool)            { return s.host, s.host != nil }
func (s fakeSession) Names() cluster.NameMap                   { return s.names }
func (fakeSession) Close() error                               { return nil }

// vclusterNames maps a synced ServiceAccount as a vcluster does: into the
// host namespace, under a name that says where it came from.
type vclusterNames struct{}

func (vclusterNames) HostObject(o cluster.Object) (cluster.Object, bool) {
	if o.Resource != "serviceaccounts" {
		return cluster.Object{}, false
	}
	return cluster.Object{Resource: o.Resource, Namespace: "vc-host", Name: o.Name + "-x-" + o.Namespace + "-x-vc"}, true
}

type noNames struct{}

func (noNames) HostObject(cluster.Object) (cluster.Object, bool) { return cluster.Object{}, false }

func identityFor(t *testing.T, s cluster.Session) (*identity, error) {
	t.Helper()
	a := &services{client: func(context.Context, cluster.Session) (*kube.Client, error) { return &kube.Client{}, nil }}
	return a.identity(t.Context(), s, &kube.Client{})
}

// In a layered cluster an association names the host copy of the
// ServiceAccount, in the host namespace, as the session's name map gives
// it, which is where the pods run; elsewhere it is unchanged.
func TestAssociationsNameTheHostCopy(t *testing.T) {
	x := config.Association{Namespace: "shop", ServiceAccount: "api"}

	flat, err := identityFor(t, fakeSession{})
	if err != nil {
		t.Fatal(err)
	}
	if got, herr := flat.onHost(x); herr != nil || got.Namespace != "shop" || got.ServiceAccount != "api" {
		t.Errorf("not layered: %+v, %v; want it unchanged", got, herr)
	}

	layered, err := identityFor(t, fakeSession{host: fakeSession{}, names: vclusterNames{}})
	if err != nil {
		t.Fatal(err)
	}
	if !layered.layered {
		t.Fatal("a session with a host is not layered")
	}
	got, err := layered.onHost(x)
	if err != nil || got.Namespace != "vc-host" || got.ServiceAccount != "api-x-shop-x-vc" {
		t.Errorf("layered: %+v, %v; want vc-host/api-x-shop-x-vc", got, err)
	}

	unsynced, err := identityFor(t, fakeSession{host: fakeSession{}, names: noNames{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, herr := unsynced.onHost(x); herr == nil || !strings.Contains(herr.Error(), "no host copy") {
		t.Errorf("a ServiceAccount with no host copy = %v, want an error", herr)
	}
}

// A layered session that cannot say where its objects are on the host is
// refused, rather than associating a ServiceAccount no pod runs as.
func TestALayeredSessionNeedsANameMap(t *testing.T) {
	if _, err := identityFor(t, fakeSession{host: fakeSession{}}); err == nil {
		t.Error("a layered session with no name map was accepted")
	}
}
