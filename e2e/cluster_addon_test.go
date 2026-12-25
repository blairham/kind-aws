// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	kpcluster "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/k3s"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/kind-aws/addons"
	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/podidentity"
	"github.com/blairham/kind-aws/addons/stack"
)

// The cluster add-on on a cluster kind-aws did not make: a plain kind
// cluster, reached through cluster-providers' existing provider, refuses the
// ECR stand-in (it has no registry its nodes pull from), installs Pod
// Identity and the rest, gives an associated pod its environment, and
// uninstalls back to a cluster whose pods are admitted untouched, with
// nothing of kind-aws's left. Part of the nightly grid.
func TestClusterAddonOnPlainKind(t *testing.T) {
	e := setup(t)
	if os.Getenv("KIND_AWS_E2E_GRID") != "1" {
		t.Skip("set KIND_AWS_E2E_GRID=1 for the nightly grid")
	}
	const name, kubeContext = "kae2e-addon", "kind-kae2e-addon"
	kubeconfig := filepath.Join(e.dir, "addon-kubeconfig")
	t.Cleanup(func() {
		e.run(t, 5*time.Minute, "kind", "delete", "cluster", "--name", name, "--kubeconfig", kubeconfig)
	})
	if _, code := e.run(t, 10*time.Minute, "kind", "create", "cluster", "--name", name,
		"--kubeconfig", kubeconfig, "--wait", "3m"); code != 0 {
		t.Fatalf("kind create cluster: exit %d", code)
	}
	// What a provider does for its own cluster; anywhere else the nodes
	// pull a released image.
	if _, code := e.run(t, 5*time.Minute, "kind", "load", "docker-image", "kind-aws:dev", "--name", name); code != 0 {
		t.Fatalf("kind load docker-image: exit %d", code)
	}
	cs := client(t, kubeconfig, kubeContext)
	dumpOnFailure(t, cs)

	p, err := existing.New(existing.Options{Kubeconfig: kubeconfig, Context: kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	s, err := p.Open(ctx, kpcluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	roundTrip(ctx, t, s, cs, name, "", nil)
}

// The cluster add-on on a k3s cluster made by cluster-providers' k3s
// provider: the same round trip as on plain kind, beside what k3s ships
// (its own metrics-server, which the add-on uses and leaves, and CoreDNS's
// coredns-custom extension point). Part of the nightly grid.
func TestClusterAddonOnK3s(t *testing.T) {
	e := setup(t)
	if os.Getenv("KIND_AWS_E2E_GRID") != "1" {
		t.Skip("set KIND_AWS_E2E_GRID=1 for the nightly grid")
	}
	const name = "kae2e-k3s"
	p, err := k3s.New(
		k3s.Options{},
		kpcluster.Settings{Owner: "kind-aws-e2e", StateDir: filepath.Join(e.dir, "k3s-state")},
	)
	if err != nil {
		t.Fatal(err)
	}
	ref := kpcluster.Ref{Name: name}
	t.Cleanup(func() {
		if derr := p.Delete(context.Background(), ref); derr != nil {
			t.Errorf("deleting the k3s cluster: %v", derr)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	if _, err = p.Ensure(ctx, kpcluster.Request{Ref: ref}); err != nil {
		t.Fatalf("making the k3s cluster: %v", err)
	}
	// What a provider does for its own cluster; anywhere else the node
	// pulls a released image.
	if _, code := e.run(t, 5*time.Minute, "sh", "-c",
		"docker save kind-aws:dev | docker exec -i k3s-"+name+" ctr -n k8s.io images import -"); code != 0 {
		t.Fatalf("loading the image into k3s: exit %d", code)
	}
	s, err := p.Open(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	cfg, err := kpcluster.RESTConfig(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dumpOnFailure(t, cs)

	// k3s deploys its packaged components just after its node is ready;
	// the add-on is installed beside them, as on any running cluster.
	var ms *appsv1.Deployment
	for ms == nil {
		if ms, err = cs.AppsV1().Deployments("kube-system").Get(ctx, "metrics-server", metav1.GetOptions{}); err != nil {
			if !apierrors.IsNotFound(err) || ctx.Err() != nil {
				t.Fatalf("waiting for k3s's metrics-server: %v", err)
			}
			ms = nil
			time.Sleep(2 * time.Second)
		}
	}

	// The ALB on 8081: k3s's Traefik holds 80 and 443 through the same
	// ServiceLB.
	roundTrip(ctx, t, s, cs, name, "loadBalancer: {alb: {}}\n", func() { albServes(ctx, t, cs, 8081) })

	d, err := cs.AppsV1().Deployments("kube-system").Get(ctx, "metrics-server", metav1.GetOptions{})
	if err != nil || kube.AppliedByKindAWS(d) || d.UID != ms.UID {
		t.Errorf("k3s's metrics-server after the round trip: %v (kind-aws's: %t); want k3s's own, untouched",
			err, err == nil && kube.AppliedByKindAWS(d))
	}
}

// roundTrip installs the cluster add-on on a cluster kind-aws did not make,
// with extra appended to its file and check run once it is installed,
// checks what it gives a pod, and uninstalls it back to nothing of
// kind-aws's.
func roundTrip(ctx context.Context, t *testing.T, s kpcluster.Session, cs kubernetes.Interface, name, extra string,
	check func(),
) {
	t.Helper()
	withECR := parseCluster(t, name+"\necr: {registries: [111122223333.dkr.ecr.us-east-1.amazonaws.com]}\n")
	var unsupported *kpcluster.UnsupportedError
	if _, refused := addons.Cluster(addons.ClusterOptions{File: withECR, Image: "kind-aws:dev"}).
		Install(ctx, s); !errors.As(refused, &unsupported) {
		t.Fatalf("install with ecr on plain kind: %v, want an UnsupportedError", refused)
	}
	if _, nsErr := cs.CoreV1().Namespaces().Get(ctx, stack.Namespace, metav1.GetOptions{}); !apierrors.IsNotFound(nsErr) {
		t.Fatalf("a refused install left namespace %s (%v)", stack.Namespace, nsErr)
	}

	a := addons.Cluster(addons.ClusterOptions{File: parseCluster(t, name+`
podIdentity:
  - namespace: default
    serviceAccount: app
    roleArn: arn:aws:iam::000000000000:role/app
`+extra), Image: "kind-aws:dev"})
	st, err := a.Install(ctx, s)
	if err != nil {
		t.Fatalf("cluster add-on install: %v", err)
	}
	if !st.Installed || !st.Ready {
		t.Errorf("install's status = %+v, want installed and ready", st)
	}
	if check != nil {
		check()
	}
	if _, saErr := cs.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "app"},
	}, metav1.CreateOptions{}); saErr != nil {
		t.Fatal(saErr)
	}
	if env := admittedEnv(ctx, t, cs, "app"); env["AWS_CONTAINER_CREDENTIALS_FULL_URI"] != podidentity.CredentialsURI ||
		env["AWS_ENDPOINT_URL_STS"] == "" {
		t.Errorf("an associated pod's Pod Identity environment: %v, want the agent at %s", env, podidentity.CredentialsURI)
	}

	if uerr := a.Uninstall(ctx, s); uerr != nil {
		t.Fatalf("cluster add-on uninstall: %v", uerr)
	}
	if st, err = a.Status(ctx, s); err != nil || st.Installed {
		t.Errorf("after uninstall: status %+v, %v; want not installed", st, err)
	}
	if env := admittedEnv(ctx, t, cs, "app"); env["AWS_CONTAINER_CREDENTIALS_FULL_URI"] != "" {
		t.Errorf("after uninstall a pod still gets Pod Identity's environment: %v", env)
	}
	leftovers(ctx, t, cs)
}

func parseCluster(t *testing.T, body string) *config.File {
	t.Helper()
	f, err := config.Parse([]byte("name: "+body), nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// admittedEnv creates a pod under service account sa and returns its
// container's environment as admission left it.
func admittedEnv(ctx context.Context, t *testing.T, cs kubernetes.Interface, sa string) map[string]string {
	t.Helper()
	p, err := cs.CoreV1().Pods("default").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "admitted-"},
		Spec: corev1.PodSpec{ServiceAccountName: sa, Containers: []corev1.Container{{
			Name: "app", Image: "registry.k8s.io/pause:3.10", ImagePullPolicy: corev1.PullIfNotPresent,
		}}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating a pod: %v", err)
	}
	out := map[string]string{}
	for _, v := range p.Spec.Containers[0].Env {
		out[v.Name] = v.Value
	}
	return out
}

// leftovers fails for anything of kind-aws's still in the cluster.
func leftovers(ctx context.Context, t *testing.T, cs kubernetes.Interface) {
	t.Helper()
	for _, ns := range []string{stack.Namespace, stack.CertManagerNamespace} {
		if _, err := cs.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("namespace %s is left (%v)", ns, err)
		}
	}
	sel := metav1.ListOptions{LabelSelector: "app.kubernetes.io/managed-by=kind-aws"}
	if l, err := cs.AdmissionregistrationV1().MutatingWebhookConfigurations().List(ctx, sel); err != nil ||
		len(l.Items) > 0 {
		t.Errorf("mutating webhooks are left: %d (%v)", len(l.Items), err)
	}
	if l, err := cs.RbacV1().ClusterRoles().List(ctx, sel); err != nil || len(l.Items) > 0 {
		t.Errorf("cluster roles are left: %d (%v)", len(l.Items), err)
	}
	if l, err := cs.StorageV1().StorageClasses().List(ctx, sel); err != nil || len(l.Items) > 0 {
		t.Errorf("storage classes are left: %d (%v)", len(l.Items), err)
	}
	if l, err := cs.NetworkingV1().IngressClasses().List(ctx, sel); err != nil || len(l.Items) > 0 {
		t.Errorf("ingress classes are left: %d (%v)", len(l.Items), err)
	}
	// A cluster's own metrics-server (k3s ships one) is not a leftover.
	d, err := cs.AppsV1().Deployments("kube-system").Get(ctx, "metrics-server", metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		t.Errorf("looking for metrics-server: %v", err)
	case kube.AppliedByKindAWS(d):
		t.Error("kind-aws's metrics-server is left")
	}
}

// albServes routes an Ingress of class alb on port to a backend, waits for
// the address the cluster's load balancer gives the ALB stand-in to appear
// in the Ingress's status, and reaches the backend there from outside the
// cluster.
func albServes(ctx context.Context, t *testing.T, cs kubernetes.Interface, port int32) {
	t.Helper()
	lbl := map[string]string{"app": "echo"}
	one := int32(1)
	if _, err := cs.AppsV1().Deployments("default").Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "echo"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one, Selector: &metav1.LabelSelector{MatchLabels: lbl},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "echo", Image: "registry.k8s.io/e2e-test-images/agnhost:2.53",
					Args: []string{"netexec", "--http-port=8080"},
				}}},
			},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Services("default").Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "echo"},
		Spec: corev1.ServiceSpec{
			Selector: lbl,
			Ports:    []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(8080)}},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	class, prefix := "alb", networkingv1.PathTypePrefix
	if _, err := cs.NetworkingV1().Ingresses("default").Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "echo", Annotations: map[string]string{
			"alb.ingress.kubernetes.io/listen-ports": fmt.Sprintf(`[{"HTTP": %d}]`, port),
		}},
		Spec: networkingv1.IngressSpec{IngressClassName: &class, Rules: []networkingv1.IngressRule{{
			IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{
				Paths: []networkingv1.HTTPIngressPath{{Path: "/", PathType: &prefix, Backend: networkingv1.IngressBackend{
					Service: &networkingv1.IngressServiceBackend{Name: "echo", Port: networkingv1.ServiceBackendPort{Number: 80}},
				}}},
			}},
		}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Minute)
	var addr, last string
	for time.Now().Before(deadline) {
		if addr == "" {
			ing, err := cs.NetworkingV1().Ingresses("default").Get(ctx, "echo", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if lb := ing.Status.LoadBalancer.Ingress; len(lb) > 0 {
				addr = lb[0].IP + lb[0].Hostname
			}
		}
		if addr != "" {
			body, err := httpGet(ctx, fmt.Sprintf("http://%s/hostname", net.JoinHostPort(addr, strconv.Itoa(int(port)))))
			if err == nil && strings.HasPrefix(body, "echo-") {
				t.Logf("the ALB at %s:%d reached %s", addr, port, body)
				return
			}
			last = fmt.Sprintf("%q, %v", body, err)
		}
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("the ALB never served the Ingress: status address %q, last answer %s", addr, last)
}

func httpGet(ctx context.Context, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return string(b), fmt.Errorf("status %s", res.Status)
	}
	return string(b), err
}
