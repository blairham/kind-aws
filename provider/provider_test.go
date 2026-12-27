// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/podidentity"
	"github.com/blairham/kind-aws/addons/stack"
	"github.com/blairham/kind-aws/internal/lifecycle"
)

// fakeBackend is kind and docker in memory: each cluster is a fake API
// server with its kube-system namespace, and an install saves its file as
// the real one does.
type fakeBackend struct {
	t        *testing.T
	clusters map[string]*fake.Clientset
	// owner is the record Create must find already written.
	ownerFile func(name string) string
	owner     string
	calls     []string
	// created is the file each cluster was made from.
	created map[string]*config.File
	mu      sync.Mutex
}

func newFakeBackend(t *testing.T, names ...string) *fakeBackend {
	t.Helper()
	b := &fakeBackend{t: t, clusters: map[string]*fake.Clientset{}}
	for _, n := range names {
		b.add(n)
	}
	return b
}

func (b *fakeBackend) add(name string) {
	cs := fake.NewClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID("uid-" + name)},
	})
	b.clusters[name] = cs
}

func (b *fakeBackend) record(call string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, call)
}

func (b *fakeBackend) List() ([]string, error) {
	names := make([]string, 0, len(b.clusters))
	for n := range b.clusters {
		names = append(names, n)
	}
	return names, nil
}

func (b *fakeBackend) Create(ctx context.Context, f *config.File, kubeconfig, image string) error {
	b.record("create " + f.ClusterName())
	if b.created == nil {
		b.created = map[string]*config.File{}
	}
	b.created[f.ClusterName()] = f
	if b.ownerFile != nil {
		got, err := os.ReadFile(b.ownerFile(f.ClusterName()))
		if err != nil || strings.TrimSpace(string(got)) != b.owner {
			b.t.Errorf("creating %s before its ownership record says %q: %q, %v", f.ClusterName(), b.owner, got, err)
		}
	}
	b.add(f.ClusterName())
	return b.Install(ctx, f, kubeconfig, image)
}

func (b *fakeBackend) Install(ctx context.Context, f *config.File, _, image string) error {
	b.record("install " + f.ClusterName())
	raw, err := json.Marshal(map[string]any{"file": f, "image": image})
	if err != nil {
		return err
	}
	_, err = b.clusters[f.ClusterName()].CoreV1().Secrets(stack.Namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: stack.ClusterConfigSecret, Namespace: stack.Namespace},
		Data:       map[string][]byte{"config.json": raw},
	}, metav1.CreateOptions{})
	return err
}

func (b *fakeBackend) Delete(_ context.Context, f *config.File, _ string) error {
	b.record("delete " + f.ClusterName())
	delete(b.clusters, f.ClusterName())
	return nil
}

func (b *fakeBackend) Kubeconfig(name string) ([]byte, error) { return []byte(name), nil }

func (b *fakeBackend) ListNodes(name string) ([]string, error) {
	return []string{name + "-control-plane", name + "-worker"}, nil
}

func (b *fakeBackend) Client(kubeconfig []byte) (*kube.Client, error) {
	return &kube.Client{CS: b.clusters[string(kubeconfig)]}, nil
}

const owner = "test-owner"

func testProvider(t *testing.T, b *fakeBackend) *provider {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "kubeconfig"))
	p := newProvider(cluster.Settings{Owner: owner, StateDir: t.TempDir()}, nil, "kind-aws:test", b)
	b.ownerFile, b.owner = p.ownerFile, owner
	return p
}

func TestDriver(t *testing.T) {
	d := Driver()
	if d.Name() != "kind-aws" {
		t.Errorf("name = %q", d.Name())
	}
	if _, ok := d.Options().(*Options); !ok {
		t.Errorf("options are %T, want *Options", d.Options())
	}
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		options any
		want    error
		s       cluster.Settings
	}{
		"no owner":      {options: &Options{}, s: cluster.Settings{StateDir: dir}, want: cluster.ErrNoOwner},
		"wrong options": {options: &struct{}{}, s: cluster.Settings{Owner: owner, StateDir: dir}},
		"no state dir":  {options: &Options{}, s: cluster.Settings{Owner: owner}},
		"relative dir":  {options: &Options{}, s: cluster.Settings{Owner: owner, StateDir: "state"}},
		"config is missing": {
			options: &Options{Config: filepath.Join(dir, "none.yml")}, s: cluster.Settings{Owner: owner, StateDir: dir},
		},
	} {
		_, err := d.Open(t.Context(), tc.options, tc.s)
		var oe *cluster.OptionsError
		switch {
		case tc.want != nil && !errors.Is(err, tc.want):
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		case tc.want == nil && !errors.As(err, &oe):
			t.Errorf("%s: %v, want an OptionsError", name, err)
		}
	}
	if _, err := d.Open(t.Context(), &Options{}, cluster.Settings{Owner: owner, StateDir: dir}); err != nil {
		t.Errorf("good options: %v", err)
	}
}

// Lookup is read-only: a missing cluster is a typed not-found and nothing
// is made, not even a record.
func TestLookupOfAMissingClusterCreatesNothing(t *testing.T) {
	b := newFakeBackend(t)
	p := testProvider(t, b)
	_, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"})
	if !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("Lookup = %v, want not found", err)
	}
	if len(b.calls) != 0 {
		t.Errorf("Lookup called %v", b.calls)
	}
	if _, serr := os.Stat(p.dir("web")); !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("Lookup left %s: %v", p.dir("web"), serr)
	}
}

func TestEnsureCreatesOnceAndReportsTheCluster(t *testing.T) {
	b := newFakeBackend(t)
	p := testProvider(t, b)
	ref := cluster.Ref{Name: "web"}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != owner || info.ID != "uid-web" || info.Provider != "kind-aws" {
		t.Errorf("first Ensure = %+v", info)
	}
	if w := info.Capabilities.WorkloadIdentity; w == nil || w.FailMode != cluster.FailClosed ||
		w.Request != cluster.IdentityByAssociation {
		t.Errorf("workload identity = %+v, want associations, failing closed", w)
	}
	again, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if again.Created || again.ID != info.ID {
		t.Errorf("second Ensure = %+v", again)
	}
	if want := []string{"create web", "install web"}; !slices.Equal(b.calls, want) {
		t.Errorf("calls = %v, want %v", b.calls, want)
	}
}

// An owned cluster whose install never finished (Ensure was interrupted
// after kind made it) is installed by the next Ensure, not returned half
// made.
func TestEnsureFinishesAnInterruptedInstall(t *testing.T) {
	b := newFakeBackend(t, "web")
	p := testProvider(t, b)
	if err := p.mark("web"); err != nil {
		t.Fatal(err)
	}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "web"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"install web"}; !slices.Equal(b.calls, want) {
		t.Errorf("calls = %v, want %v", b.calls, want)
	}
	if info.Capabilities.WorkloadIdentity == nil {
		t.Error("the installed cluster reports no workload identity")
	}
}

// A kind cluster this caller did not make (kind-aws create's, or another
// tool's) is neither adopted nor deleted unless asked, and adopting it
// installs nothing over it.
func TestAnUnownedClusterIsLeftAlone(t *testing.T) {
	b := newFakeBackend(t, "theirs")
	p := testProvider(t, b)
	ref := cluster.Ref{Name: "theirs"}
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: ref}); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Ensure = %v, want not owned", err)
	}
	if err := p.Delete(t.Context(), ref); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete = %v, want not owned", err)
	}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref, Adopt: true})
	if err != nil || info.Owner != owner || info.Created {
		t.Errorf("adopting = %+v, %v", info, err)
	}
	if len(b.calls) != 0 {
		t.Errorf("calls = %v, want none", b.calls)
	}
	if _, ok := b.clusters["theirs"]; !ok {
		t.Error("the cluster is gone")
	}
}

func TestDeleteRemovesTheClusterAndItsRecord(t *testing.T) {
	b := newFakeBackend(t)
	p := testProvider(t, b)
	ref := cluster.Ref{Name: "web"}
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.dir("web")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the record is left: %v", err)
	}
	if err := p.Delete(t.Context(), ref); err != nil {
		t.Errorf("deleting a missing cluster: %v", err)
	}
	// A record whose cluster went away some other way is removed too.
	if err := p.mark("gone"); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "gone"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.dir("gone")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a leftover record is kept: %v", err)
	}
}

// The ref names the cluster, whatever the provider's file calls it, and a
// name kind-aws cannot use is a typed options error.
func TestTheRefNamesTheCluster(t *testing.T) {
	b := newFakeBackend(t)
	p := testProvider(t, b)
	p.base = &config.File{Name: "from-file", Region: "eu-west-1"}
	f, err := p.file(cluster.Ref{Name: "web"})
	if err != nil || f.ClusterName() != "web" || f.Region != "eu-west-1" || p.base.Name != "from-file" {
		t.Errorf("file = %+v, %v; base %q", f, err, p.base.Name)
	}
	for _, name := range []string{"", "Not_A_Label", "a/b"} {
		var oe *cluster.OptionsError
		if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: name}}); !errors.As(err, &oe) {
			t.Errorf("Ensure(%q) = %v, want an OptionsError", name, err)
		}
	}
}

// ${VAR} in the file's passwords comes from Settings.Env, never the
// process environment.
func TestPasswordsExpandFromTheSettingsEnvironment(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "kind-aws.yml")
	if err := os.WriteFile(file, []byte(`name: web
rds:
  - endpoint: orders.abc123.us-east-1.rds.amazonaws.com
    version: "8.4"
    masterUsername: admin
    masterPassword: ${DB_PASSWORD}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DB_PASSWORD", "from-the-process")
	p, err := New(Options{Config: file}, cluster.Settings{
		Owner: owner, StateDir: dir, Env: []string{"DB_PASSWORD=first", "DB_PASSWORD=from-settings"},
	})
	if err != nil {
		t.Fatal(err)
	}
	kp, ok := p.(*provider)
	if !ok {
		t.Fatalf("New returned %T", p)
	}
	if got := kp.base.RDS[0].MasterPassword; got != "from-settings" {
		t.Errorf("password = %q, want the Settings.Env value", got)
	}
}

func TestCapabilities(t *testing.T) {
	if got := capabilities(nil); !reflect.DeepEqual(got, cluster.Capabilities{}) {
		t.Errorf("an uninstalled cluster offers %+v", got)
	}
	f, err := config.ForCluster("web")
	if err != nil {
		t.Fatal(err)
	}
	f.LoadBalancer.Default = true
	f.LoadBalancer.ALB = &config.ALB{Default: true}
	f.ECR = &config.ECR{Port: 5000}
	f.NodeGroups = []config.NodeGroup{
		{Name: "general", Count: 1},
		{Name: "gpu", Count: 1, Taints: []config.Taint{
			{Key: "nvidia.com/gpu", Effect: "NoSchedule"},
			{Key: "dedicated", Value: "gpu", Effect: "NoExecute"},
		}},
	}
	c := capabilities(f)
	if verr := c.Validate(); verr != nil {
		t.Fatal(verr)
	}
	want := cluster.Capabilities{
		Registry:         &cluster.ImageRegistry{Push: "127.0.0.1:5000"},
		WorkloadIdentity: &cluster.WorkloadIdentity{Request: cluster.IdentityByAssociation, FailMode: cluster.FailClosed},
		LoadBalancer:     cluster.LoadBalancerProvided,
		IngressClass:     "alb",
		DefaultIngress:   true,
		NodeGroups: []cluster.NodeGroup{
			{Name: "general", Labels: map[string]string{"eks.amazonaws.com/nodegroup": "general"}},
			{
				Name: "gpu", Labels: map[string]string{"eks.amazonaws.com/nodegroup": "gpu"},
				Taints: []string{"nvidia.com/gpu:NoSchedule", "dedicated=gpu:NoExecute"},
			},
		},
	}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("capabilities =\n%+v\nwant\n%+v", c, want)
	}
	// Without the file asking, a Service with no class gets no address and
	// there is no ingress class.
	plain, err := config.ForCluster("web")
	if err != nil {
		t.Fatal(err)
	}
	if c := capabilities(plain); c.LoadBalancer != cluster.LoadBalancerNone || c.IngressClass != "" || c.Registry != nil {
		t.Errorf("a default cluster offers %+v", c)
	}
}

func TestImageForTheBuild(t *testing.T) {
	release := lifecycle.ReleaseImage + ":0.19.0"
	for name, tc := range map[string]struct {
		bi   *debug.BuildInfo
		want string
	}{
		"no build info":             {nil, lifecycle.DevImage},
		"kind-aws itself, released": {&debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "v0.19.0"}}, release},
		"kind-aws itself, devel":    {&debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "(devel)"}}, lifecycle.DevImage},
		"a dependency": {&debug.BuildInfo{
			Main: debug.Module{Path: "example.dev/tool"},
			Deps: []*debug.Module{{Path: modulePath, Version: "v0.19.0"}},
		}, release},
		"a pseudo-version": {&debug.BuildInfo{
			Main: debug.Module{Path: "example.dev/tool"},
			Deps: []*debug.Module{{Path: modulePath, Version: "v0.19.1-0.20261224140941-1e52552ca027"}},
		}, lifecycle.DevImage},
		"a replaced dependency": {&debug.BuildInfo{
			Main: debug.Module{Path: "example.dev/tool"},
			Deps: []*debug.Module{{Path: modulePath, Version: "v0.18.0", Replace: &debug.Module{Path: "../kind-aws"}}},
		}, lifecycle.DevImage},
	} {
		if got := imageFor(tc.bi); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Granting is idempotent: the same role again changes nothing, another
// role for the same ServiceAccount is refused, as EKS refuses it.
func TestGrantChange(t *testing.T) {
	g := cluster.Grant{Namespace: "web", ServiceAccount: "api", Role: "arn:aws:iam::000000000000:role/api"}
	now := &podidentity.Config{}
	got, err := grant(g)(now, nil)
	if err != nil || len(got) != 1 || got[0].RoleARN != g.Role || got[0].Namespace != "web" ||
		got[0].ServiceAccount != "api" {
		t.Fatalf("first grant = %+v, %v", got, err)
	}
	now.Associations = []podidentity.Association{
		{ID: "a-1", Namespace: "web", ServiceAccount: "api", RoleARN: g.Role, Runtime: true},
	}
	if again, err := grant(g)(now, got); err != nil || !slices.Equal(again, got) {
		t.Errorf("granting again = %+v, %v; want no change", again, err)
	}
	other := g
	other.Role = "arn:aws:iam::000000000000:role/other"
	if _, err := grant(other)(now, got); err == nil {
		t.Error("a second role for the same ServiceAccount was granted")
	}
}

// A kind-aws session names its node containers (cluster.NodeAccess), from
// the backend, under the ref's name.
func TestSessionNamesItsNodes(t *testing.T) {
	b := &fakeBackend{}
	s := &session{cl: engine.Cluster{Provider: Name(), Name: "dev"}, nodes: b.ListNodes}
	var na cluster.NodeAccess = s
	n, err := na.Nodes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n.Runtime != "docker" || n.Network != "kind" ||
		!slices.Equal(n.Names, []string{"dev-control-plane", "dev-worker"}) {
		t.Errorf("Nodes = %+v", n)
	}
}
