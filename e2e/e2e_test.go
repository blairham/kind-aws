// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package e2e runs the built kind-aws binary against real kind clusters. It
// skips unless KIND_AWS_E2E=1: it needs docker, takes minutes, and makes and
// deletes clusters. CI runs it in e2e.yml (TestKindAWSCluster on every pull
// request; the services grid, KIND_AWS_E2E_GRID=1, nightly).
//
// Every command runs with HOME, KUBECONFIG and XDG_STATE_HOME in a temporary
// directory, so nothing here reads or writes the user's own files.
package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kpcluster "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/kind-aws/addons"
	"github.com/blairham/kind-aws/addons/config"
)

// env is one test's isolated environment and the binary under test.
type env struct {
	bin  string
	dir  string
	vars []string
}

func setup(t *testing.T) *env {
	t.Helper()
	if os.Getenv("KIND_AWS_E2E") != "1" {
		t.Skip("set KIND_AWS_E2E=1 to run against real kind clusters")
	}
	bin := os.Getenv("KIND_AWS")
	if bin == "" {
		bin = filepath.Join("..", "build", "kind-aws")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("the binary under test: %v (run make build, or set KIND_AWS)", err)
	}
	dir := t.TempDir()
	vars := os.Environ()
	// docker finds its context under DOCKER_CONFIG, else ~/.docker: keep
	// pointing it at the real one, read-only, when HOME moves.
	if os.Getenv("DOCKER_CONFIG") == "" {
		if home, herr := os.UserHomeDir(); herr == nil {
			vars = append(vars, "DOCKER_CONFIG="+filepath.Join(home, ".docker"))
		}
	}
	vars = append(vars,
		"HOME="+dir,
		"KUBECONFIG="+filepath.Join(dir, "kubeconfig"),
		"XDG_STATE_HOME="+filepath.Join(dir, "state"),
		"NO_COLOR=1",
	)
	return &env{bin: bin, dir: dir, vars: vars}
}

// write puts a file in the test's directory.
func (e *env) write(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(e.dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// run runs a program in the environment, returning its stdout and exit code.
func (e *env) run(t *testing.T, timeout time.Duration, name string, args ...string) (string, int) {
	t.Helper()
	// Not t.Context(): cleanups run commands too, after it is canceled.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = e.vars
	cmd.Dir = e.dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	t.Logf("$ %s %s\n%s%s", filepath.Base(name), strings.Join(args, " "), out.String(), errOut.String())
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0
	case errors.As(err, &exit):
		return out.String(), exit.ExitCode()
	}
	t.Fatalf("%s: %v", name, err)
	return "", -1
}

// kindAWS runs the binary under test and requires it to succeed.
func (e *env) kindAWS(t *testing.T, timeout time.Duration, args ...string) string {
	t.Helper()
	out, code := e.run(t, timeout, e.bin, args...)
	if code != 0 {
		t.Fatalf("kind-aws %s: exit %d", strings.Join(args, " "), code)
	}
	return out
}

func client(t *testing.T, kubeconfig, kubeContext string) *kubernetes.Clientset {
	t.Helper()
	rules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		rules, &clientcmd.ConfigOverrides{CurrentContext: kubeContext},
	).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

// dumpOnFailure logs every pod that is not ready, with its containers'
// states and the end of their logs, and the cluster's warnings, so a failed
// run says why.
func dumpOnFailure(t *testing.T, cs *kubernetes.Clientset) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		pods, err := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Logf("listing pods: %v", err)
			return
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.Status.Phase == corev1.PodSucceeded || podReady(p) {
				continue
			}
			t.Logf("pod %s/%s: %s %s", p.Namespace, p.Name, p.Status.Phase, p.Status.Message)
			for _, c := range p.Status.ContainerStatuses {
				t.Logf("  container %s: ready=%t restarts=%d state=%+v last=%+v",
					c.Name, c.Ready, c.RestartCount, c.State, c.LastTerminationState)
				for _, previous := range []bool{false, true} {
					tail := int64(20)
					b, lerr := cs.CoreV1().Pods(p.Namespace).GetLogs(p.Name, &corev1.PodLogOptions{
						Container: c.Name, Previous: previous, TailLines: &tail,
					}).DoRaw(ctx)
					if lerr == nil && len(b) > 0 {
						t.Logf("  %s's log (previous=%t):\n%s", c.Name, previous, b)
					}
				}
			}
		}
		events, err := cs.CoreV1().Events("").List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"})
		if err != nil {
			t.Logf("listing events: %v", err)
			return
		}
		for _, ev := range events.Items {
			t.Logf("warning %s/%s %s: %s", ev.InvolvedObject.Namespace, ev.InvolvedObject.Name, ev.Reason, ev.Message)
		}
	})
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// envOf is a pod's first container's environment.
func envOf(p *corev1.Pod) map[string]string {
	out := map[string]string{}
	for _, v := range p.Spec.Containers[0].Env {
		out[v.Name] = v.Value
	}
	return out
}

const clusterFile = `name: kae2e
loadBalancer:
  alb: {}
nodeGroups:
  - name: default
    count: 2
s3:
  buckets: [data]
podIdentity:
  - namespace: default
    serviceAccount: app
    roleArn: arn:aws:iam::000000000000:role/app
    s3: { read: [data] }
`

// A kind-aws cluster from nothing back to nothing: create installs every
// add-on and waits for them, the node groups' nodes carry their group,
// zone, region and instance type,
// Pod Identity gives an associated service account's pod EKS's environment
// and a default one's nothing, status finds every published port, a pod
// is refused while no webhook answers (fail closed), and delete leaves no
// cluster.
func TestKindAWSCluster(t *testing.T) {
	e := setup(t)
	file := e.write(t, "kind-aws.yml", clusterFile)
	t.Cleanup(func() {
		if _, code := e.run(t, 5*time.Minute, e.bin, "delete", "-c", file); code != 0 {
			t.Errorf("delete: exit %d", code)
		}
		out, _ := e.run(t, time.Minute, "kind", "get", "clusters")
		if strings.Contains(out, "kae2e") {
			t.Errorf("the cluster is still there after delete: %q", out)
		}
	})
	e.kindAWS(t, 20*time.Minute, "create", "-c", file)
	kubeconfig := strings.TrimSpace(e.kindAWS(t, time.Minute, "kubeconfig", "-c", file))
	cs := client(t, kubeconfig, "kind-kae2e")
	dumpOnFailure(t, cs)
	ctx := t.Context()

	nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: "eks.amazonaws.com/nodegroup=default"})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes.Items) != 2 {
		t.Errorf("%d nodes in node group default, want 2", len(nodes.Items))
	}
	// EKS's placement labels: the group's two nodes go round the region's
	// default zones, a then b, as the default instance type.
	zones := map[string]bool{}
	for _, n := range nodes.Items {
		zones[n.Labels[corev1.LabelTopologyZone]] = true
		if got := n.Labels[corev1.LabelInstanceTypeStable]; got != "t3.medium" {
			t.Errorf("node %s: instance type %q, want t3.medium", n.Name, got)
		}
		if got := n.Labels[corev1.LabelTopologyRegion]; got != "us-east-1" {
			t.Errorf("node %s: region %q, want us-east-1", n.Name, got)
		}
	}
	if !zones["us-east-1a"] || !zones["us-east-1b"] {
		t.Errorf("node group default's zones are %v, want us-east-1a and us-east-1b", zones)
	}

	if _, serr := cs.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "app"},
	}, metav1.CreateOptions{}); serr != nil {
		t.Fatal(serr)
	}
	pod := func(name, sa string) *corev1.Pod {
		p, perr := cs.CoreV1().Pods("default").Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: corev1.PodSpec{
				ServiceAccountName: sa,
				// The pause image is on every kind node: nothing is pulled.
				Containers: []corev1.Container{{
					Name: "app", Image: "registry.k8s.io/pause:3.10", ImagePullPolicy: corev1.PullIfNotPresent,
				}},
			},
		}, metav1.CreateOptions{})
		if perr != nil {
			t.Fatalf("pod %s: %v", name, perr)
		}
		return p
	}
	got := envOf(pod("associated", "app"))
	for _, k := range []string{"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", "AWS_ENDPOINT_URL_S3", "AWS_ENDPOINT_URL_STS"} {
		if got[k] == "" {
			t.Errorf("an associated pod has no %s: %v", k, got)
		}
	}
	if got := envOf(pod("plain", "default")); got["AWS_CONTAINER_CREDENTIALS_FULL_URI"] != "" {
		t.Errorf("a pod with no association has Pod Identity's environment: %v", got)
	}

	e.kindAWS(t, 2*time.Minute, "status", "-c", file)

	// A second install knows cert-manager and metrics-server are kind-aws's
	// own (its field manager applied them) and upgrades them, rather than
	// mistaking them for the cluster's and leaving them alone.
	reinstall := e.kindAWS(t, 15*time.Minute, "install", "-c", file)
	if !strings.Contains(reinstall, "applying cert-manager") || strings.Contains(reinstall, "using the cluster's") {
		t.Errorf("a re-install did not re-apply kind-aws's own cert-manager and metrics-server:\n%s", reinstall)
	}

	// Pod Identity fails closed: with no webhook answering, a new pod is
	// refused rather than started without its identity.
	scale, err := cs.AppsV1().Deployments("kind-aws").GetScale(ctx, "pod-identity-webhook", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	scale.Spec.Replicas = 0
	if _, err := cs.AppsV1().
		Deployments("kind-aws").
		UpdateScale(ctx, "pod-identity-webhook", scale, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	var refused error
	for i := 0; refused == nil && i < 60; i++ {
		// Terminating webhooks keep answering for their drain: retry.
		_, refused = cs.CoreV1().Pods("default").Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "while-down-"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "app", Image: "registry.k8s.io/pause:3.10", ImagePullPolicy: corev1.PullIfNotPresent,
			}}},
		}, metav1.CreateOptions{})
		if refused == nil {
			time.Sleep(2 * time.Second)
		}
	}
	if refused == nil || !strings.Contains(refused.Error(), "pod-identity.kind-aws.blairham.github.io") {
		t.Errorf("with the webhook down, a pod was admitted or refused for another reason: %v", refused)
	}
}

// The services layer on a cluster kind-aws did not make: a plain kind
// cluster gets an instance with RDS in a namespace, services status finds it
// ready, and uninstall takes it away. Part of the nightly grid.
func TestServicesOnPlainKind(t *testing.T) {
	e := setup(t)
	if os.Getenv("KIND_AWS_E2E_GRID") != "1" {
		t.Skip("set KIND_AWS_E2E_GRID=1 for the nightly grid")
	}
	kubeconfig := filepath.Join(e.dir, "plain-kubeconfig")
	t.Cleanup(func() {
		e.run(t, 5*time.Minute, "kind", "delete", "cluster", "--name", "kae2e-plain", "--kubeconfig", kubeconfig)
	})
	if _, code := e.run(t, 10*time.Minute, "kind", "create", "cluster", "--name", "kae2e-plain",
		"--kubeconfig", kubeconfig, "--wait", "3m"); code != 0 {
		t.Fatalf("kind create cluster: exit %d", code)
	}
	dumpOnFailure(t, client(t, kubeconfig, "kind-kae2e-plain"))
	file := e.write(t, "services.yml", `rds:
  - endpoint: orders.abc123.us-east-1.rds.amazonaws.com
    version: "8.4"
    masterUsername: admin
    masterPassword: e2e-password
s3:
  buckets: [orders]
`)
	target := []string{"-context", "kind-kae2e-plain", "-kubeconfig", kubeconfig, "-namespace", "team-a"}
	e.kindAWS(t, 15*time.Minute, append([]string{"services", "install", "-f", file}, target...)...)
	e.kindAWS(t, 2*time.Minute, append([]string{"services", "status"}, target...)...)
	// The bucket install made takes an upload, and one nobody made refuses it.
	seed := filepath.Join(e.dir, "seed")
	if err := os.MkdirAll(seed, 0o700); err != nil {
		t.Fatal(err)
	}
	e.write(t, filepath.Join("seed", "a.txt"), "a")
	e.kindAWS(t, 2*time.Minute, append([]string{"s3", "sync"}, append(target, seed, "s3://orders/seed")...)...)
	if _, code := e.run(
		t,
		2*time.Minute,
		e.bin,
		append([]string{"s3", "sync"}, append(target, seed, "s3://nobody-made-this/seed")...)...,
	); code == 0 {
		t.Error("s3 sync into a bucket install never made succeeded")
	}
	bundleBesideTheCLI(t, e, kubeconfig)
	e.kindAWS(t, 5*time.Minute, append([]string{"services", "uninstall"}, target...)...)
}

// bundleBesideTheCLI installs a second instance through the add-on bundle,
// on a session from cluster-providers' existing provider, beside the CLI's
// team-a: the CLI reads it as an instance like its own, and uninstalling it
// leaves team-a's.
func bundleBesideTheCLI(t *testing.T, e *env, kubeconfig string) {
	t.Helper()
	f, err := config.ParseServices([]byte(`rds:
  - endpoint: invoices.abc123.us-east-1.rds.amazonaws.com
    version: "8.4"
    masterUsername: admin
    masterPassword: e2e-password
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := existing.New(existing.Options{Kubeconfig: kubeconfig, Context: "kind-kae2e-plain"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	s, err := p.Open(ctx, kpcluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	a := addons.Services(addons.ServicesOptions{File: f, Namespace: "team-b"})
	st, err := a.Install(ctx, s)
	if err != nil {
		t.Fatalf("bundle install: %v", err)
	}
	if !st.Installed || !st.Ready || len(st.Endpoints) == 0 {
		t.Errorf("bundle install's status = %+v, want installed, ready, with endpoints", st)
	}
	teamB := []string{"-context", "kind-kae2e-plain", "-kubeconfig", kubeconfig, "-namespace", "team-b"}
	if out := e.kindAWS(t, 2*time.Minute, append([]string{"services", "status"}, teamB...)...); !strings.Contains(
		out, "invoices.abc123.us-east-1.rds.amazonaws.com",
	) {
		t.Errorf("services status of the bundle's instance does not name its endpoint:\n%s", out)
	}
	if uerr := a.Uninstall(ctx, s); uerr != nil {
		t.Fatalf("bundle uninstall: %v", uerr)
	}
	if st, err = a.Status(ctx, s); err != nil || st.Installed {
		t.Errorf("after uninstall: status %+v, %v; want not installed", st, err)
	}
	e.kindAWS(t, 2*time.Minute, "services", "status", "-context", "kind-kae2e-plain",
		"-kubeconfig", kubeconfig, "-namespace", "team-a")
}
