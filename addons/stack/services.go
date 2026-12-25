// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// The services layer: the data services alone, installed into any cluster
// (plain kind, k3s, a namespace of a shared EKS cluster) as an Instance in
// a namespace. It never touches nodes, registry mirrors, load balancers or
// Pod Identity; those are a kind-aws cluster's.

const (
	// StateConfigMap records an instance in its namespace.
	StateConfigMap = "kind-aws-services"
	stateCreated   = "namespace-created"
	stateEndpoints = "endpoints"
	// stateRegion and stateBuckets are recorded for an instance with S3.
	stateRegion    = "region"
	stateBuckets   = "s3-buckets"
	componentState = "services"
)

// serviceComponents label the data services' objects, as labels() writes
// them: what uninstall removes and status lists.
var serviceComponents = []string{
	componentRDS, componentElastiCache, componentMSK, componentS3, componentSTS, componentIAM,
}

// The data services' component labels.
const (
	componentRDS         = "rds"
	componentElastiCache = "elasticache"
	componentMSK         = "msk"
	componentS3          = "s3"
	// componentIAM labels a services instance's static keys (IAMKeysSecret).
	componentIAM = "iam"
)

const (
	appsAPI         = "apps/v1"
	kindStatefulSet = "StatefulSet"
	kindPVC         = "PersistentVolumeClaim"
	kindDeployment  = "Deployment"
)

func servicesSelector(components ...string) string {
	return managedByLabel + "=kind-aws," + componentLabel + " in (" +
		strings.Join(components, ",") + ")"
}

// errDefaultInstance refuses to manage a kind-aws cluster's own instance
// through the services commands, which would take its CA and its section.
var errDefaultInstance = errors.New("namespace " + Namespace + " is a kind-aws cluster's own instance: " +
	"kind-aws install manages it")

// InstallServices installs f's data services as the instance in, and waits
// for them to be ready. Re-running it updates the instance. records are
// applied with the instance's state, before the wait: whatever says whose
// the instance is must be there as soon as the state is, or an install that
// fails while waiting leaves an instance that reads as someone else's
// (kind-aws#129).
func InstallServices(
	ctx context.Context, w io.Writer, c *kube.Client, f *config.File, in Instance, records ...runtime.Object,
) error {
	if in.Namespace == Namespace {
		return errDefaultInstance
	}
	if err := f.ValidateSecrets(); err != nil {
		return err
	}
	output.Progress(w, "installing services into namespace %s", in.Namespace)
	eps := dataEndpoints(f)
	// Refuse a name another instance owns before anything is applied.
	if err := checkSection(ctx, c, in.Namespace, rewriteBlock(in, eps)); err != nil {
		return err
	}
	if msg := EKSCoreDNSWarning(ctx, c); msg != "" && in.Corefile == nil {
		output.Progress(w, "%s", msg)
	}
	created, err := ensureNamespace(ctx, w, c, in.Namespace)
	if err != nil {
		return err
	}
	if err := applyServices(ctx, w, c, in, f); err != nil {
		return err
	}
	if err := corednsRewrite(ctx, w, c, in, eps); err != nil {
		return err
	}
	if err := c.Apply(ctx, w, append([]runtime.Object{stateObject(in, f, created, eps)}, records...)...); err != nil {
		return err
	}
	output.Progress(w, "waiting for the services to be ready")
	if err := waitServices(ctx, c, in, f, 5*time.Minute); err != nil {
		return err
	}
	return createBuckets(ctx, w, c, in, f)
}

// applyServices applies the instance's CA, when a stand-in serves TLS, and
// its stand-ins.
func applyServices(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File) error {
	if f.ServicesNeedCA() {
		if err := servicesCA(ctx, w, c, in); err != nil {
			return err
		}
	}
	keys, err := instanceIAMKeys(ctx, w, c, in, f)
	if err != nil {
		return err
	}
	if err := rds(ctx, w, c, in, f, keys, in.SessionKey); err != nil {
		return err
	}
	// The static keys answer STS as the IAM users they stand for; with none
	// left, the stand-in goes.
	if len(keys) == 0 {
		if err := deleteSTS(ctx, w, c, in.Namespace); err != nil {
			return err
		}
	} else if err := applySTS(ctx, w, c, in, instanceSTSPrincipals(in, f, keys), in.SessionKey); err != nil {
		return err
	}
	if err := instanceS3(ctx, w, c, in, f, keys); err != nil {
		return err
	}
	if err := elasticache(ctx, w, c, in, f, keys, in.SessionKey); err != nil {
		return err
	}
	return msk(ctx, w, c, in, f, keys, in.SessionKey)
}

// ensureNamespace creates the namespace when it is missing and reports
// whether this instance created it, now or on an earlier install, so
// uninstall removes only a namespace it made. A namespace-scoped role cannot
// read namespaces: the namespace is then taken to exist.
func ensureNamespace(ctx context.Context, w io.Writer, c *kube.Client, ns string) (bool, error) {
	if created, err := createdNamespace(ctx, c, ns); err != nil || created {
		return created, err
	}
	_, err := c.CS.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	switch {
	case err == nil, apierrors.IsForbidden(err):
		return false, nil
	case !apierrors.IsNotFound(err):
		return false, err
	}
	if err := c.Apply(ctx, w, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: ns, Labels: labels(componentState),
	}}); err != nil {
		return false, err
	}
	return true, nil
}

// servicesCA makes the instance's CA, from the cluster's cert-manager when
// it has one, otherwise from the one kind-aws ships.
func servicesCA(ctx context.Context, w io.Writer, c *kube.Client, in Instance) error {
	ok, err := hasCertManager(c)
	if err != nil {
		return err
	}
	if ok {
		output.Progress(w, "  using the cluster's cert-manager")
	} else if err := installCertManager(ctx, w, c); err != nil {
		return err
	}
	return applyIssuers(ctx, w, c, instanceCA(in))
}

// stateObject records the instance: whether it created its namespace, the
// names its CoreDNS section rewrites, and its S3 buckets and region.
func stateObject(in Instance, f *config.File, created bool, eps []endpoint) *corev1.ConfigMap {
	lines := make([]string, 0, len(eps))
	for _, e := range eps {
		lines = append(lines, e.Name+" "+e.Service)
	}
	data := map[string]string{
		stateCreated:   fmt.Sprint(created),
		stateEndpoints: strings.Join(lines, "\n"),
	}
	if f.S3 != nil {
		data[stateRegion], data[stateBuckets] = f.Region, strings.Join(f.S3.Buckets, "\n")
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: StateConfigMap, Namespace: in.Namespace, Labels: labels(componentState)},
		Data:       data,
	}
}

// waitServices waits for the instance's stand-ins, and when one never gets
// ready says why: each of kind-aws's pods there that is not, and each refused
// create (kind-aws#80).
func waitServices(ctx context.Context, c *kube.Client, in Instance, f *config.File, timeout time.Duration) error {
	since := time.Now()
	err := waitStandIns(ctx, c, in, f, timeout)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if why := c.NotReady(ctx, in.Namespace, managedByLabel+"=kind-aws", since); len(why) > 0 {
		return fmt.Errorf("%w; not ready: %s", err, strings.Join(why, "; "))
	}
	return err
}

// waitStandIns waits for each of f's stand-ins in the instance to be ready.
func waitStandIns(ctx context.Context, c *kube.Client, in Instance, f *config.File, timeout time.Duration) error {
	for _, r := range f.RDS {
		if err := c.WaitStatefulSet(ctx, in.Namespace, r.ServiceName(), timeout); err != nil {
			return err
		}
	}
	for _, e := range f.ElastiCache {
		if e.ClusterModeEnabled() {
			if err := c.WaitStatefulSet(ctx, in.Namespace, e.ServiceName(), timeout); err != nil {
				return err
			}
			continue
		}
		if err := c.WaitDeployment(ctx, in.Namespace, e.ServiceName(), timeout); err != nil {
			return err
		}
		if e.Replicas() > 0 {
			if err := c.WaitDeployment(ctx, in.Namespace, e.ReaderServiceName(), timeout); err != nil {
				return err
			}
		}
	}
	for _, m := range f.AllMSK() {
		if err := c.WaitStatefulSet(ctx, in.Namespace, m.Name(), timeout); err != nil {
			return err
		}
	}
	// A kind-aws cluster's S3 and STS stand-ins are Pod Identity's, waited
	// for there.
	if in.Namespace == Namespace {
		return nil
	}
	if f.S3 != nil {
		if err := c.WaitDeployment(ctx, in.Namespace, s3Name, timeout); err != nil {
			return err
		}
	}
	if f.NeedsIAMKeys() {
		return c.WaitDeployment(ctx, in.Namespace, stsName, timeout)
	}
	return nil
}

// UninstallServices removes the instance in ns: its CoreDNS section first,
// so its names stop resolving, then every object of its data services and
// its CA, its volumes, its state, and its namespace when it created it. Any
// other instance, anything else in the namespace, and cert-manager are left
// alone.
func UninstallServices(ctx context.Context, w io.Writer, c *kube.Client, ns string, store CorefileStore) error {
	if ns == Namespace {
		return errDefaultInstance
	}
	output.Progress(w, "uninstalling the services in namespace %s", ns)
	if err := corednsRewrite(ctx, w, c, Instance{Namespace: ns, Corefile: store}, nil); err != nil {
		return err
	}
	created, err := createdNamespace(ctx, c, ns)
	if err != nil {
		return err
	}
	if derr := deleteOwned(ctx, w, c, ns); derr != nil {
		return derr
	}
	err = c.CS.CoreV1().ConfigMaps(ns).Delete(ctx, StateConfigMap, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if !created {
		return nil
	}
	if err = c.CS.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	output.Progress(w, "  deleted namespace %s", ns)
	return nil
}

// createdNamespace reports whether the instance's state says it created ns.
func createdNamespace(ctx context.Context, c *kube.Client, ns string) (bool, error) {
	st, err := c.CS.CoreV1().ConfigMaps(ns).Get(ctx, StateConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return st.Data[stateCreated] == fmt.Sprint(true), nil
}

// deleteOwned deletes the data services' and the instance CA's objects, by
// label.
func deleteOwned(ctx context.Context, w io.Writer, c *kube.Client, ns string) error {
	sel := servicesSelector(append(slices.Clone(serviceComponents), componentCA)...)
	// cert-manager leaves a Certificate's Secret behind, without kind-aws's
	// labels: note the names before the Certificates go.
	certs, err := c.List(ctx, certManagerAPI, kindCertificate, ns, sel)
	if err != nil {
		return err
	}
	for _, d := range []struct {
		apiVersion, kind, selector string
		// mayBeForbidden: only a kind-compose project's install makes these, so
		// an identity bound to docs/rbac.yaml cannot list them and made none.
		mayBeForbidden bool
	}{
		{appsAPI, kindStatefulSet, sel, false},
		{appsAPI, kindDeployment, sel, false},
		{"v1", "Service", sel, false},
		{"v1", "ConfigMap", sel, false},
		{"v1", "Secret", sel, false},
		{"v1", subjectSA, servicesSelector(componentServiceAccount), true},
		{certManagerAPI, kindCertificate, sel, false},
		{certManagerAPI, kindIssuer, sel, false},
		// A StatefulSet's claims carry its selector's labels.
		{"v1", kindPVC, rdsInstance, false},
		{"v1", kindPVC, mskCluster, false},
		{"v1", kindPVC, servicesSelector(componentS3), false},
	} {
		names, derr := c.DeleteAll(ctx, d.apiVersion, d.kind, ns, d.selector)
		if d.mayBeForbidden && apierrors.IsForbidden(derr) {
			output.Progress(
				w,
				"  skipped %ss: this identity may not list them (only a kind-compose project's install makes any)",
				d.kind,
			)
			continue
		}
		if derr != nil {
			return derr
		}
		for _, n := range names {
			output.Progress(w, "  deleted %s %s/%s", d.kind, ns, n)
		}
	}
	for _, crt := range certs {
		n, ok, nerr := unstructured.NestedString(crt.Object, "spec", specSecretName)
		if nerr != nil || !ok {
			continue
		}
		derr := c.CS.CoreV1().Secrets(ns).Delete(ctx, n, metav1.DeleteOptions{})
		if derr != nil && !apierrors.IsNotFound(derr) {
			return derr
		}
	}
	return nil
}

// Workload is one stand-in's workload, for status.
type Workload struct {
	Kind, Name, Component string
	Ready, Want           int32
}

// Status is an instance as the cluster has it.
type Status struct {
	EKSWarning string
	// S3Endpoint is the S3 stand-in's in-cluster URL, when it has one.
	S3Endpoint string
	S3Buckets  []string
	Section    []string
	Recorded   []string
	Workloads  []Workload
	Forwards   []string
	// Endpoints are the stand-ins' Services, by name.
	Endpoints []Endpoint
	Installed bool
}

// Endpoint is one of an instance's Services, by its first port.
type Endpoint struct {
	// Component is the stand-in it belongs to: rds, elasticache, msk, s3, ...
	Component, Namespace, Service string
	Port                          int32
}

// ErrNoInstance is what ServicesStatus's error is, with errors.Is, when the
// namespace has no instance at all.
var ErrNoInstance = errors.New("no services instance")

// noInstanceError is ErrNoInstance for one namespace.
type noInstanceError string

func (e noInstanceError) Error() string      { return "no services instance in namespace " + string(e) }
func (noInstanceError) Is(target error) bool { return target == ErrNoInstance }

// ServicesStatus reads the instance in ns.
func ServicesStatus(ctx context.Context, c *kube.Client, ns string) (*Status, error) {
	s := &Status{EKSWarning: EKSCoreDNSWarning(ctx, c)}
	cfg, err := readCoreDNS(ctx, c.CS)
	if err != nil {
		return nil, err
	}
	s.Section = rewrittenNames(cfg.sections()[ns])
	st, err := c.CS.CoreV1().ConfigMaps(ns).Get(ctx, StateConfigMap, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	if err == nil {
		for l := range strings.SplitSeq(st.Data[stateEndpoints], "\n") {
			if n, _, ok := strings.Cut(l, " "); ok {
				s.Recorded = append(s.Recorded, n)
			}
		}
	}
	if s.S3Endpoint, err = instanceS3Endpoint(ctx, c, ns); err != nil {
		return nil, err
	}
	s.S3Buckets = strings.Fields(st.Data[stateBuckets])
	if s.Workloads, err = workloads(ctx, c, ns); err != nil {
		return nil, err
	}
	if s.Forwards, s.Endpoints, err = forwards(ctx, c, ns); err != nil {
		return nil, err
	}
	if len(s.Recorded)+len(s.Workloads)+len(s.Section) == 0 {
		return nil, noInstanceError(ns)
	}
	return s, nil
}

// workloads are the stand-ins' StatefulSets and Deployments in ns, by name.
func workloads(ctx context.Context, c *kube.Client, ns string) ([]Workload, error) {
	sel := metav1.ListOptions{LabelSelector: servicesSelector(serviceComponents...)}
	sts, err := c.CS.AppsV1().StatefulSets(ns).List(ctx, sel)
	if err != nil {
		return nil, err
	}
	deps, err := c.CS.AppsV1().Deployments(ns).List(ctx, sel)
	if err != nil {
		return nil, err
	}
	out := make([]Workload, 0, len(sts.Items)+len(deps.Items))
	for _, x := range sts.Items {
		out = append(out, Workload{
			Kind: kindStatefulSet, Name: x.Name, Component: x.Labels[componentLabel],
			Ready: x.Status.ReadyReplicas, Want: replicas(x.Spec.Replicas),
		})
	}
	for _, x := range deps.Items {
		out = append(out, Workload{
			Kind: kindDeployment, Name: x.Name, Component: x.Labels[componentLabel],
			Ready: x.Status.ReadyReplicas, Want: replicas(x.Spec.Replicas),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// forwards are the kubectl port-forwards that reach the stand-ins in ns.
// They are also its endpoints, each Service by its first port.
func forwards(ctx context.Context, c *kube.Client, ns string) ([]string, []Endpoint, error) {
	svcs, err := c.CS.CoreV1().Services(ns).List(ctx,
		metav1.ListOptions{LabelSelector: servicesSelector(serviceComponents...)})
	if err != nil {
		return nil, nil, err
	}
	var out []string
	var eps []Endpoint
	for _, x := range svcs.Items {
		if x.Spec.ClusterIP == corev1.ClusterIPNone || len(x.Spec.Ports) == 0 {
			continue
		}
		out = append(out, fmt.Sprintf("port-forward -n %s svc/%s %d", ns, x.Name, x.Spec.Ports[0].Port))
		eps = append(eps, Endpoint{
			Component: x.Labels[componentLabel], Namespace: ns, Service: x.Name, Port: x.Spec.Ports[0].Port,
		})
	}
	sort.Strings(out)
	sort.Slice(eps, func(i, j int) bool { return eps[i].Service < eps[j].Service })
	return out, eps, nil
}

func replicas(p *int32) int32 {
	if p == nil {
		return 1
	}
	return *p
}

// eksFieldManager is the field manager EKS's managed add-ons apply with:
// https://docs.aws.amazon.com/eks/latest/userguide/kubernetes-field-management.html
const eksFieldManager = "eks"

// eksManaged reports whether EKS's managed add-on owns any of objs: the
// add-on can then overwrite kind-aws's section on its next update.
func eksManaged(objs ...metav1.Object) bool {
	for _, o := range objs {
		for _, mf := range o.GetManagedFields() {
			if mf.Manager == eksFieldManager {
				return true
			}
		}
	}
	return false
}

// EKSCoreDNSWarning is a warning, with the fix, when the cluster's CoreDNS
// is EKS's managed add-on, and "" otherwise (or when it cannot be read).
func EKSCoreDNSWarning(ctx context.Context, c *kube.Client) string {
	var objs []metav1.Object
	if cm, err := c.CS.CoreV1().ConfigMaps(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{}); err == nil {
		objs = append(objs, cm)
	}
	if d, err := c.CS.AppsV1().Deployments(kubeSystem).Get(ctx, coreDNS, metav1.GetOptions{}); err == nil {
		objs = append(objs, d)
	}
	if !eksManaged(objs...) {
		return ""
	}
	return "Warning: kube-system/coredns is EKS's managed CoreDNS add-on. An add-on update that resolves " +
		"conflicts with OVERWRITE replaces the Corefile, and with it every kind-aws section. Update the add-on " +
		"with --resolve-conflicts PRESERVE (aws eks update-addon --cluster-name <cluster> --addon-name coredns " +
		"--resolve-conflicts PRESERVE), and after any add-on update run services install again; services " +
		"status shows whether each instance's section is still there."
}
