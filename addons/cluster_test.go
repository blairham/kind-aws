// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/stack"
)

var _ addon.Addon = Cluster(ClusterOptions{})

// capsSession is a session whose cluster has caps and nothing else; the
// tests below never reach its kubeconfig.
type capsSession struct{ caps cluster.Capabilities }

func (capsSession) Cluster() engine.Cluster { return engine.Cluster{Provider: "test", Name: "c"} }

func (capsSession) Kubeconfig(context.Context) ([]byte, error) { return nil, errors.New("not reached") }
func (s capsSession) Capabilities() cluster.Capabilities       { return s.caps }
func (capsSession) Host() (cluster.Session, bool)              { return nil, false }
func (capsSession) Names() cluster.NameMap                     { return nil }
func (capsSession) Close() error                               { return nil }

func parse(t *testing.T, body string) *config.File {
	t.Helper()
	f, err := config.Parse([]byte("name: c\n"+body), nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// What the cluster cannot carry is refused before anything is applied, and
// says what it was.
func TestClusterRefusesWhatTheClusterCannotCarry(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want string
		caps cluster.Capabilities
	}{
		"ecr with no registry": {
			file: "ecr: {registries: [111122223333.dkr.ecr.us-east-1.amazonaws.com]}\n", want: "ecr",
		},
		"alb with no load balancer": {file: "loadBalancer: {alb: {}}\n", want: "loadBalancer.alb"},
		"a node group the cluster lacks": {
			file: "nodeGroups: [{name: gpu, count: 1}]\n",
			caps: cluster.Capabilities{NodeGroups: []cluster.NodeGroup{{Name: "default"}}},
			want: "node group gpu",
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := Cluster(ClusterOptions{File: parse(t, tc.file), Image: "kind-aws:dev"})
			_, err := a.Install(t.Context(), capsSession{tc.caps})
			var ue *cluster.UnsupportedError
			if !errors.As(err, &ue) || !strings.Contains(ue.Op, tc.want) {
				t.Errorf("Install: %v, want an UnsupportedError naming %q", err, tc.want)
			}
		})
	}
}

// The same sections pass where the cluster has what they need.
func TestClusterAcceptsWhatTheClusterCarries(t *testing.T) {
	f := parse(t, "ecr: {registries: [111122223333.dkr.ecr.us-east-1.amazonaws.com]}\n"+
		"loadBalancer: {alb: {}}\nnodeGroups: [{name: gpu, count: 1}]\n")
	caps := cluster.Capabilities{
		Registry:     &cluster.ImageRegistry{Push: "localhost:5001"},
		LoadBalancer: cluster.LoadBalancerProvided,
		NodeGroups:   []cluster.NodeGroup{{Name: "gpu"}},
	}
	if err := unsupported(f, caps); err != nil {
		t.Errorf("unsupported: %v", err)
	}
}

func TestClusterRequiresAFileAndAnImage(t *testing.T) {
	var oe *cluster.OptionsError
	if _, err := Cluster(ClusterOptions{}).Install(t.Context(), capsSession{}); !errors.As(err, &oe) ||
		len(oe.Problems) != 2 {
		t.Errorf("Install: %v, want an OptionsError with two problems", err)
	}
}

// fakeCluster is the cluster add-on against a fake cluster holding objs.
func fakeCluster(t *testing.T, objs ...metav1.Object) (*clusterAddon, *fake.Clientset) {
	t.Helper()
	cs := fake.NewClientset()
	for _, o := range objs {
		var err error
		switch x := o.(type) {
		case *corev1.ConfigMap:
			_, err = cs.CoreV1().ConfigMaps(x.Namespace).Create(t.Context(), x, metav1.CreateOptions{})
		case *corev1.Secret:
			_, err = cs.CoreV1().Secrets(x.Namespace).Create(t.Context(), x, metav1.CreateOptions{})
		case *corev1.Node:
			_, err = cs.CoreV1().Nodes().Create(t.Context(), x, metav1.CreateOptions{})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return &clusterAddon{client: func(context.Context, cluster.Session) (*kube.Client, error) {
		return &kube.Client{CS: cs}, nil
	}}, cs
}

// Uninstalling the cluster's add-ons would take away the cert-manager a
// services instance may use: it refuses while one remains, naming it.
func TestClusterUninstallRefusesWhileInstancesRemain(t *testing.T) {
	a, _ := fakeCluster(t,
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: stack.StateConfigMap, Namespace: "team-a"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: stack.StateConfigMap, Namespace: stack.Namespace}},
	)
	err := a.Uninstall(t.Context(), capsSession{})
	if !errors.Is(err, stack.ErrInstancesRemain) || !strings.Contains(err.Error(), "team-a") ||
		strings.Contains(err.Error(), stack.Namespace+",") {
		t.Errorf("Uninstall: %v, want ErrInstancesRemain naming team-a only", err)
	}
}

func TestClusterStatusIsInstalledOnceAnInstallRecordedItsFile(t *testing.T) {
	a, _ := fakeCluster(t)
	if st, err := a.Status(t.Context(), capsSession{}); err != nil || st.Installed {
		t.Errorf("an empty cluster: %+v, %v; want not installed", st, err)
	}
	a, _ = fakeCluster(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: stack.ClusterConfigSecret, Namespace: stack.Namespace},
	})
	st, err := a.Status(t.Context(), capsSession{})
	if err != nil || !st.Installed || st.Ready {
		t.Errorf("a recorded install with no workloads: %+v, %v; want installed, not ready", st, err)
	}
}

// The GPU capacity install advertised goes; a device plugin's stays.
func TestUninstallWithdrawsOnlyTheGPUsKindAWSAdvertised(t *testing.T) {
	_, cs := fakeCluster(t,
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "ours"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "plugin"}},
	)
	// Each node's GPUs are advertised the way their writer does it: a status
	// patch under its own field manager, which the API server records.
	patch := []byte(`{"status":{"capacity":{"` + stack.GPUResource + `":"1"}}}`)
	for node, manager := range map[string]string{"ours": kube.FieldManager, "plugin": "kubelet"} {
		if _, err := cs.CoreV1().Nodes().Patch(t.Context(), node, types.MergePatchType, patch,
			metav1.PatchOptions{FieldManager: manager}, "status"); err != nil {
			t.Fatal(err)
		}
	}
	if err := stack.WithdrawGPUs(t.Context(), &kube.Client{CS: cs}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"ours": false, "plugin": true} {
		n, err := cs.CoreV1().Nodes().Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, has := n.Status.Capacity[stack.GPUResource]; has != want {
			t.Errorf("node %s has GPUs: %t, want %t", name, has, want)
		}
	}
}
