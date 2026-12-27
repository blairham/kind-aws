// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/blairham/kind-compose/pkg/plugin/targetv1"
	"github.com/blairham/kind-compose/pkg/vcluster"
	"golang.org/x/mod/semver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/blairham/kind-aws/addons/config"
	"github.com/blairham/kind-aws/addons/kube"
	"github.com/blairham/kind-aws/addons/stack"
	"github.com/blairham/kind-aws/internal/cluster"
	"github.com/blairham/kind-aws/internal/output"
)

// Provider serves kind-compose's target provider contract
// (kindcompose.target.v1.TargetProvider): the same binary, started by
// kind-compose with go-plugin's cookie in its environment (cmd/kind-aws).
//
// A file that names a context (config.File.Adopted) is services-only: Ensure
// returns a remote handle and creates nothing. Otherwise Ensure creates the
// kind cluster with the home directory mounted and installs its cluster-wide
// components (kind-aws create without the data services), and Install puts
// the data services into the project's namespace (kind-aws services
// install). Who uses a cluster is recorded in it (ownerConfigMap,
// projectConfigMap), so a second machine or a lost state dir sees it too.
type Provider struct {
	targetv1.UnimplementedTargetProviderServer
}

const (
	// ownerConfigMap, in kind-aws's namespace of a cluster Ensure created
	// or took over, records who created it, who uses it, what it mounts and
	// the kind-aws version that installed its cluster-wide components.
	ownerConfigMap = "kind-aws-owner"
	// projectConfigMap, in an instance's namespace, records the project
	// and target that installed it.
	projectConfigMap = "kind-aws-project"
	// associationsKey is the project ConfigMap's list of the runtime
	// associations Install made, by key, so a re-install or Uninstall changes
	// those and never one somebody else made.
	associationsKey = "associations"
	outputPrefix    = "KIND_AWS_"

	ownerCreator = "creator"
	ownerMounts  = "mounts"
	ownerVersion = "version"
	ownerUser    = "user."
	// ownerOrigin says how the cluster came to have a record: originEnsure,
	// or originTakeOwnership for one kind-aws create made (#127).
	ownerOrigin = "origin"

	originEnsure        = "ensure"
	originTakeOwnership = "takeOwnership"
)

// Configure validates the file with no cluster.
func (*Provider) Configure(_ context.Context, req *targetv1.ConfigureRequest) (*targetv1.ConfigureResponse, error) {
	f, err := providerFile(req.GetCommon())
	if err != nil {
		return nil, err
	}
	handle := "kind"
	if f.Adopted() {
		handle = "remote"
	}
	return &targetv1.ConfigureResponse{
		Handles:         []string{handle},
		VclusterInstall: true,
		OutputPrefix:    outputPrefix,
		Outputs:         outputs(f, req.GetCommon().GetNamespace()),
		Provided:        provided(f, req.GetCommon().GetNamespace()),
	}, nil
}

// provided are the services a project's fragments may use in place of a
// fragment (kind-compose's docs/design-fragments.md, *Instances a target
// provides*), named <kind>/<name>. Each MSK cluster provides kafka (Serverless
// ones too, through AllMSK, with their bootstrap name), and each
// RDS instance its engine (postgres or mysql) with the master user's password
// as a secret (kind-compose #92): a reference to the instance's Secret in the
// project's namespace ns, which Install makes, never the value.
func provided(f *config.File, ns string) map[string]*targetv1.ProvidedService {
	out := map[string]*targetv1.ProvidedService{}
	for _, m := range f.AllMSK() {
		out["msk/"+m.ClusterName] = &targetv1.ProvidedService{
			Capabilities: map[string]*targetv1.Capability{"kafka": {Outputs: []string{"bootstrap"}}},
			Outputs:      map[string]string{"bootstrap": m.Bootstrap()},
		}
	}
	for _, d := range f.RDS {
		engine := d.Engine
		if engine == "" {
			engine = config.EngineMySQL
		}
		outputs := map[string]string{
			"host": d.Endpoint, "port": strconv.Itoa(int(d.Port)), "user": d.MasterUsername,
		}
		if d.DBName != "" {
			outputs["database"] = d.DBName
		}
		cred := stack.RDSCredentials(d)
		out["rds/"+d.Identifier()] = &targetv1.ProvidedService{
			Capabilities: map[string]*targetv1.Capability{engine: {
				Outputs: []string{"host", "port", "user"}, Secrets: []string{"password"},
			}},
			Outputs: outputs,
			Secrets: map[string]*targetv1.SecretRef{
				"password": {Namespace: ns, Name: cred.Name, Keys: cred.Keys},
			},
		}
	}
	return out
}

// Ensure creates the cluster when it is missing, or adopts it.
func (*Provider) Ensure(req *targetv1.EnsureRequest, s targetv1.TargetProvider_EnsureServer) error {
	ctx, w := s.Context(), newEventWriter(s)
	common := req.GetCommon()
	output.Progress(w, "warning: %s", pluginDeprecated)
	f, err := providerFile(common)
	if err != nil {
		return err
	}
	var c *targetv1.Cluster
	if f.Adopted() {
		c, err = ensureAdopted(f, common.GetDryRun())
	} else {
		c, err = ensureKind(ctx, w, f, common, req.GetCreate())
	}
	if err != nil {
		return err
	}
	return s.Send(&targetv1.Event{Event: &targetv1.Event_Result{Result: &targetv1.EnsureResult{Cluster: c}}})
}

// pluginDeprecated is what Ensure says on every up: kind-compose runs a
// kind-aws target itself now, as a backend on the kind-aws cluster
// provider, and this plugin is published for two more releases.
const pluginDeprecated = "the kind-aws target provider plugin is deprecated and is published for two more releases: " +
	"kind-compose 0.17 runs a provider: kind-aws target itself, on kind-aws's cluster provider; " +
	"name it in backends.yaml (cluster: {provider: kind-aws, options: {config: kind-aws.yml}}) and drop it from requires.providers"

// Install installs the file's data services into one namespace.
func (*Provider) Install(req *targetv1.InstallRequest, s targetv1.TargetProvider_InstallServer) error {
	ctx, w := s.Context(), newEventWriter(s)
	f, err := providerFile(req.GetCommon())
	if err != nil {
		return err
	}
	kc, ns, err := intoClient(req.GetInto())
	if err != nil {
		return err
	}
	if req.GetCommon().GetDryRun() {
		return nil
	}
	made, err := projectAssociations(ctx, kc, ns)
	if err != nil {
		return err
	}
	vc := vclusterOf(req.GetVcluster(), f)
	pi, err := podIdentityCluster(kc, vc)
	if err != nil {
		return err
	}
	in, keys, err := podIdentityFor(ctx, w, pi, f, ns, made, vc)
	if err != nil {
		return err
	}
	// The project's record goes in with the instance's state, after the
	// install has created the namespace (and recorded that it did) and before
	// it waits: an install that fails while waiting must still leave the
	// namespace the project's, or the next Ensure counts it as another user's
	// and the project's own cluster is never deleted (#129).
	if err := stack.InstallServices(ctx, w, kc, f, in, projectRecord(req.GetCommon(), ns, keys)); err != nil {
		return err
	}
	return stack.EnsureServiceAccounts(ctx, w, kc, ns, serviceAccountsIn(f, ns))
}

// projectRecord is the ConfigMap that makes an instance's namespace the
// project's: otherUsers reads it, and the associations it lists are the ones
// Install made for the project.
func projectRecord(common *targetv1.Common, ns string, keys []string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: projectConfigMap, Namespace: ns},
		Data: map[string]string{
			"project": common.GetProject(), "target": common.GetTarget(),
			associationsKey: strings.Join(keys, ","),
		},
	}
}

// Uninstall removes one namespace's data services. The project stays one of
// the cluster's users until Delete, which removes it and decides, in one
// update of the owner record, whether it was the last.
func (*Provider) Uninstall(req *targetv1.UninstallRequest, s targetv1.TargetProvider_UninstallServer) error {
	ctx, w := s.Context(), newEventWriter(s)
	common := req.GetCommon()
	kc, ns, err := intoClient(req.GetInto())
	if err != nil {
		return err
	}
	if common.GetDryRun() {
		return nil
	}
	made, err := projectAssociations(ctx, kc, ns)
	if err != nil {
		return err
	}
	if len(made) > 0 {
		vc := req.GetVcluster()
		if f, ferr := providerFile(common); ferr == nil {
			vc = vclusterOf(vc, f)
		}
		pi, perr := podIdentityCluster(kc, vc)
		if perr != nil {
			return perr
		}
		if _, cerr := stack.ChangeAssociations(ctx, w, pi, stack.ReplaceRuntime(made, nil)); cerr != nil {
			return cerr
		}
	}
	if uerr := stack.UninstallServices(ctx, w, kc, ns, nil); uerr != nil {
		return uerr
	}
	err = kc.CS.CoreV1().ConfigMaps(ns).Delete(ctx, projectConfigMap, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// Delete takes the project off the cluster's users, and deletes the cluster
// when it was the last one out of a cluster kind-aws made or took over for
// projects (its owner record says so). It is decided from that record, never
// from the handle: a cluster with no record (kind-aws create made it) and
// one the file adopts are refused, and while another project or services
// instance still uses the cluster it is left running and Delete succeeds, so
// the creator's down -v no longer fails, nor leaves the cluster orphaned for
// whoever leaves after it (see leaveCluster).
func (*Provider) Delete(req *targetv1.DeleteRequest, s targetv1.TargetProvider_DeleteServer) error {
	ctx, w := s.Context(), newEventWriter(s)
	common := req.GetCommon()
	f, err := providerFile(common)
	if err != nil {
		return err
	}
	if f.Adopted() || req.GetCluster().GetKind() == nil {
		return status.Error(codes.FailedPrecondition, "kind-aws never deletes a cluster its file adopts")
	}
	host, err := clusterClient(req.GetCluster())
	if err != nil {
		return err
	}
	others, found, err := leaveCluster(ctx, host, common, common.GetDryRun())
	switch {
	case err != nil:
		return err
	case !found:
		return status.Errorf(codes.FailedPrecondition,
			"kind cluster %s has no %s record: kind-aws create made it, and kind-aws deletes only a cluster it "+
				"made or took over for projects (takeOwnership: true)", f.ClusterName(), ownerConfigMap)
	case len(others) > 0:
		output.Progress(w, "kind cluster %s is left running: %s still use it", f.ClusterName(), strings.Join(others, ", "))
		return nil
	case common.GetDryRun():
		output.Progress(w, "kind cluster %s would be deleted: nobody else uses it", f.ClusterName())
		return nil
	}
	base := clusterFile(f)
	return deleteCluster(ctx, w, func(m string) { output.Progress(w, "warning: %s", m) }, base,
		cluster.New(base, req.GetCluster().GetKubeconfig()))
}

// Describe reports what Install made in one namespace.
func (*Provider) Describe(ctx context.Context, req *targetv1.DescribeRequest) (*targetv1.DescribeResponse, error) {
	f, err := providerFile(req.GetCommon())
	if err != nil {
		return nil, err
	}
	kc, ns, err := intoClient(req.GetInto())
	if err != nil {
		return nil, err
	}
	st, err := stack.ServicesStatus(ctx, kc, ns)
	if err != nil {
		return nil, err
	}
	return describeInstance(f, ns, st), nil
}

func describeInstance(f *config.File, ns string, st *stack.Status) *targetv1.DescribeResponse {
	// Ready once every stand-in reports its replicas (ServicesStatus errs
	// when the namespace has no instance at all).
	ready := len(st.Workloads) > 0
	for _, wl := range st.Workloads {
		ready = ready && wl.Ready >= wl.Want
	}
	r := &targetv1.DescribeResponse{Attributes: map[string]string{"namespace": ns}}
	add := func(typ, name string, eps ...*targetv1.Endpoint) {
		r.Services = append(r.Services, &targetv1.Service{Type: typ, Name: name, Ready: ready, Endpoints: eps})
	}
	// credential attaches a reference (never the value) to the service just added.
	credential := func(s stack.SecretRef) {
		last := r.Services[len(r.Services)-1]
		last.Credentials = append(last.Credentials, &targetv1.SecretRef{Namespace: ns, Name: s.Name, Keys: s.Keys})
	}
	ca := stack.InstanceCA()
	r.Ca = &targetv1.SecretRef{Namespace: ns, Name: ca.Name, Keys: ca.Keys}
	for _, d := range f.RDS {
		add("rds", d.Identifier(), &targetv1.Endpoint{Role: "primary", Host: d.Endpoint, Port: port(d.Port)})
		credential(stack.RDSCredentials(d))
	}
	for _, e := range f.ElastiCache {
		add("elasticache", e.ReplicationGroupID(), elastiCacheEndpoints(e)...)
		if s, ok := stack.ElastiCacheCredentials(e); ok {
			credential(s)
		}
	}
	for _, m := range f.AllMSK() {
		add("msk", m.ClusterName, mskEndpoints(m)...)
		if s, ok := stack.MSKCredentials(m); ok {
			credential(s)
		}
	}
	if f.S3 != nil {
		for _, b := range f.S3.Buckets {
			var eps []*targetv1.Endpoint
			if host, p, ok := s3HostPort(st.S3Endpoint); ok {
				eps = append(eps, &targetv1.Endpoint{Role: "endpoint", Host: host, Port: p})
			}
			add("s3", b, eps...)
		}
	}
	for _, a := range f.PodIdentity {
		r.Associations = append(r.Associations, &targetv1.Association{
			Namespace: a.Namespace, ServiceAccount: a.ServiceAccount, RoleArn: a.RoleARN,
		})
	}
	return r
}

func port(p int32) uint32 { return uint32(max(p, 0)) }

// providerFile loads the target's kind-aws.yml: a services-only file when it
// names a context, otherwise the whole file, checked as create checks it.
func providerFile(common *targetv1.Common) (*config.File, error) {
	path := common.GetConfig()
	if path == "" {
		return nil, status.Error(codes.InvalidArgument, "the target names no kind-aws.yml (config:)")
	}
	// Which loader applies depends on the file, so look before loading:
	// LoadServices refuses a file with no data services, Load an adopting one.
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	var peek config.File
	if err = yaml.Unmarshal(b, &peek); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%s: %v", path, err)
	}
	if !peek.Adopted() {
		full, lerr := config.Load(path)
		if lerr != nil {
			return nil, status.Error(codes.InvalidArgument, lerr.Error())
		}
		return full, nil
	}
	f, err := config.LoadServices(path)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if f.AdoptContext == "" {
		return nil, status.Errorf(codes.InvalidArgument, "%s: kubeconfig: needs context:", path)
	}
	if p := f.AdoptKubeconfig; p != "" && !filepath.IsAbs(p) {
		f.AdoptKubeconfig = filepath.Join(f.Dir, p)
	}
	return f, nil
}

// clusterFile is the file Ensure creates and installs the cluster from: the
// cluster-wide sections only. The data services are Install's, per namespace,
// so the cluster's own instance stays empty.
func clusterFile(f *config.File) *config.File {
	c := *f
	c.RDS, c.ElastiCache, c.MSK, c.MSKServerless, c.S3, c.PodIdentity = nil, nil, nil, nil, nil, nil
	c.TakeOwnership = false
	return &c
}

// createMounts are the host paths a cluster Ensure creates mounts on every
// node: the home directory only when the file asks (mountHome:), since a
// mount exposes every file under it to the cluster.
func createMounts(f *config.File, home func() (string, error)) ([]string, error) {
	if !f.MountHome {
		return nil, nil
	}
	h, err := home()
	if err != nil {
		return nil, err
	}
	return []string{h}, nil
}

func ensureAdopted(f *config.File, dryRun bool) (*targetv1.Cluster, error) {
	cfg, err := kube.ConfigForContext(f.AdoptKubeconfig, f.AdoptContext)
	if err != nil {
		return nil, err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return nil, err
	}
	if _, err := kc.CS.Discovery().ServerVersion(); err != nil {
		if dryRun {
			return nil, status.Errorf(codes.NotFound, "context %s: %v", f.AdoptContext, err)
		}
		return nil, fmt.Errorf("context %s: %w", f.AdoptContext, err)
	}
	return &targetv1.Cluster{
		Id:         "context/" + f.AdoptContext,
		Kubeconfig: f.AdoptKubeconfig,
		Context:    f.AdoptContext,
		Ownership:  targetv1.Ownership_OWNERSHIP_SHARED,
		Handle:     &targetv1.Cluster_Remote{Remote: &targetv1.RemoteHandle{}},
	}, nil
}

func ensureKind(ctx context.Context, w *eventWriter, f *config.File, common *targetv1.Common,
	create targetv1.Create,
) (*targetv1.Cluster, error) {
	base := clusterFile(f)
	kubeconfig := cluster.DefaultKubeconfig(base.Name)
	exists, err := cluster.New(base, kubeconfig).Exists()
	if err != nil {
		return nil, err
	}
	if !exists {
		if common.GetDryRun() || create == targetv1.Create_CREATE_NEVER {
			return nil, status.Errorf(codes.NotFound, "kind cluster %s does not exist", base.Name)
		}
		mounts, merr := createMounts(base, os.UserHomeDir)
		if merr != nil {
			return nil, merr
		}
		base.HostMounts = mounts
	}
	cl := cluster.New(base, kubeconfig)
	if cerr := cl.Create(w); cerr != nil {
		return nil, cerr
	}
	if eerr := cl.EnsureContext(ctx, w, false); eerr != nil {
		return nil, eerr
	}
	host, err := clientFor(kubeconfig, base.Context())
	if err != nil {
		return nil, err
	}
	rec, _, err := readOwner(ctx, host)
	if err != nil {
		return nil, err
	}
	switch {
	case !exists:
		rec = ownerRecord(member(common), originEnsure, base.HostMounts, "")
	case rec == nil && f.TakeOwnership:
		// A cluster kind-aws create made has no record, and is used as it is
		// unless the file takes it over (#127).
		if rec, err = takeOwnership(ctx, w, host, base, common); err != nil {
			return nil, err
		}
	}
	if exists {
		warnClusterDrift(ctx, w, host, base, rec)
	}
	if rec != nil && !common.GetDryRun() {
		if jerr := joinCluster(ctx, w, host, rec, common, base, cl, !exists); jerr != nil {
			return nil, jerr
		}
	}
	return kindHandle(base, kubeconfig, rec), nil
}

// kindHandle is the handle of a kind cluster: OWNED when kind-aws made or
// took it over for projects (it has a record), so every project's down -v
// calls Delete and the last one out deletes it; SHARED for one kind-aws
// create made. It mounts what its record says Ensure mounted.
func kindHandle(base *config.File, kubeconfig string, rec *corev1.ConfigMap) *targetv1.Cluster {
	ownership := targetv1.Ownership_OWNERSHIP_SHARED
	if rec != nil {
		ownership = targetv1.Ownership_OWNERSHIP_OWNED
	}
	var mounts []string
	if rec != nil && rec.Data[ownerMounts] != "" {
		mounts = strings.Split(rec.Data[ownerMounts], "\n")
	}
	return &targetv1.Cluster{
		Id:         "kind/" + base.Name,
		Kubeconfig: kubeconfig,
		Context:    base.Context(),
		Ownership:  ownership,
		Handle: &targetv1.Cluster_Kind{Kind: &targetv1.KindHandle{
			Name: base.Name, Mounts: mounts, RegistryPush: registryPush(base),
		}},
	}
}

// registryPush maps each ECR registry the nodes pull from the stand-in to
// the stand-in's address on this machine (kind-compose#121), so a project
// whose registry: is its EKS value pushes local builds to the stand-in, not
// to real ECR, while its pods keep the ECR name the node mirror resolves.
// Without ecr: there is no stand-in and no map.
func registryPush(f *config.File) map[string]string {
	if f.ECR == nil || len(f.ECR.Registries) == 0 {
		return nil
	}
	push := make(map[string]string, len(f.ECR.Registries))
	for _, r := range f.ECR.Registries {
		push[r] = f.RegistryHost()
	}
	return push
}

// joinCluster records the project as a user of a cluster kind-aws made or
// took over for projects, and installs or upgrades its cluster-wide
// components: always on a cluster this Ensure just created (fresh), from this
// file, and otherwise from the installed file when this kind-aws is a newer
// minor or patch than the one that last did (or the record names no
// release). A different major is refused; an older version uses them as
// they are.
func joinCluster(ctx context.Context, w *eventWriter, host *kube.Client, rec *corev1.ConfigMap,
	common *targetv1.Common, base *config.File, cl *cluster.Cluster, fresh bool,
) error {
	reinstall, err := upgrades(rec.Data[ownerVersion], Version)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "kind cluster %s: %v (created by %s)",
			base.Name, err, rec.Data[ownerCreator])
	}
	rec.Data[userKey(common)] = member(common)
	if rec.ResourceVersion == "" {
		if aerr := host.Apply(ctx, w, &corev1.Namespace{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
			ObjectMeta: metav1.ObjectMeta{Name: stack.Namespace},
		}); aerr != nil {
			return aerr
		}
		// Recorded before the install, so a failed one is still torn down by
		// down -v.
		if _, err = host.CS.CoreV1().ConfigMaps(stack.Namespace).Create(ctx, rec, metav1.CreateOptions{}); err != nil {
			return err
		}
	} else if _, _, err = updateOwner(ctx, host, func(r *corev1.ConfigMap) bool {
		r.Data[userKey(common)] = member(common)
		return true
	}); err != nil {
		return err
	}
	if !reinstall && !fresh {
		return nil
	}
	from := base
	if !fresh {
		from = installedOr(ctx, w, host, base)
	}
	if ierr := install(ctx, w, from, cl, InstallOptions{}); ierr != nil {
		return ierr
	}
	_, _, err = updateOwner(ctx, host, func(r *corev1.ConfigMap) bool {
		r.Data[ownerVersion] = Version
		return true
	})
	return err
}

// upgrades says whether kind-aws at version should (re)install components a
// kind-aws at recorded installed. Anything that is not a release (dev
// builds, or nothing recorded) installs.
func upgrades(recorded, version string) (bool, error) {
	r, v := "v"+recorded, "v"+version
	if !semver.IsValid(r) || !semver.IsValid(v) {
		return true, nil
	}
	if semver.Major(r) != semver.Major(v) {
		return false, fmt.Errorf("its components are kind-aws %s, and this is kind-aws %s: a different major version",
			recorded, version)
	}
	return semver.Compare(v, r) > 0, nil
}

// otherUsers are the projects and targets other than common's that use a
// cluster: its record's users, and the instances in its namespaces (one with
// no project recorded was made by kind-aws services install). The creator is
// a user like any other, by its user key, and stops being one when it leaves.
// A cluster with no record was not made by Ensure, and is always shared.
func otherUsers(
	ctx context.Context,
	host *kube.Client,
	rec *corev1.ConfigMap,
	common *targetv1.Common,
) ([]string, error) {
	me := member(common)
	if rec == nil {
		return []string{"whoever made it with kind-aws create"}, nil
	}
	var others []string
	for k, v := range rec.Data {
		if strings.HasPrefix(k, ownerUser) && v != me {
			others = append(others, v)
		}
	}
	states, err := host.CS.CoreV1().ConfigMaps(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: "metadata.name=" + stack.StateConfigMap,
	})
	if err != nil {
		return nil, err
	}
	for _, st := range states.Items {
		if st.Name != stack.StateConfigMap { // a field selector is a filter some servers ignore
			continue
		}
		p, err := host.CS.CoreV1().ConfigMaps(st.Namespace).Get(ctx, projectConfigMap, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			others = append(others, "the services in namespace "+st.Namespace)
		case err != nil:
			return nil, err
		case p.Data["project"]+"/"+p.Data["target"] != me:
			others = append(others, p.Data["project"]+"/"+p.Data["target"])
		}
	}
	slices.Sort(others)
	return slices.Compact(others), nil
}

func member(common *targetv1.Common) string { return common.GetProject() + "/" + common.GetTarget() }

var keyUnsafe = regexp.MustCompile(`[^-._a-zA-Z0-9]`)

func userKey(common *targetv1.Common) string {
	return ownerUser + keyUnsafe.ReplaceAllString(common.GetProject()+"."+common.GetTarget(), "_")
}

func clientFor(kubeconfig, kubeContext string) (*kube.Client, error) {
	cfg, err := kube.ConfigForContext(kubeconfig, kubeContext)
	if err != nil {
		return nil, err
	}
	return kube.New(cfg)
}

func clusterClient(c *targetv1.Cluster) (*kube.Client, error) {
	return clientFor(c.GetKubeconfig(), c.GetContext())
}

func intoClient(into *targetv1.Kube) (*kube.Client, string, error) {
	if into.GetNamespace() == "" {
		return nil, "", status.Error(codes.InvalidArgument, "no namespace to install into")
	}
	kc, err := clientFor(into.GetKubeconfig(), into.GetContext())
	return kc, into.GetNamespace(), err
}

// outputs are the values a project's compose files may interpolate: every
// one is a name kind-aws.yml states, or the namespace kind-compose installs
// into (ns, from Common), so they are known with no cluster. A kind-compose
// that sends no namespace gets no S3 endpoint.
func outputs(f *config.File, ns string) map[string]string {
	out := map[string]string{}
	set := func(v string, name ...string) {
		out[outputPrefix+envName(strings.Join(name, "_"))] = v
	}
	for _, d := range f.RDS {
		set(d.Endpoint, "RDS", d.Identifier(), "ENDPOINT")
		set(strconv.Itoa(int(d.Port)), "RDS", d.Identifier(), "PORT")
	}
	for _, e := range f.ElastiCache {
		if e.ClusterModeEnabled() {
			set(e.ConfigurationEndpoint, "ELASTICACHE", e.ReplicationGroupID(), "CONFIGURATION_ENDPOINT")
			continue
		}
		set(e.PrimaryEndpoint, "ELASTICACHE", e.ReplicationGroupID(), "PRIMARY_ENDPOINT")
		if e.ReaderEndpoint != "" {
			set(e.ReaderEndpoint, "ELASTICACHE", e.ReplicationGroupID(), "READER_ENDPOINT")
		}
	}
	for _, m := range f.AllMSK() {
		set(m.Bootstrap(), "MSK", m.ClusterName, "BOOTSTRAP")
	}
	if f.S3 != nil {
		for _, b := range f.S3.Buckets {
			set(b, "S3", b, "NAME")
		}
		if ns != "" {
			set(stack.InstanceS3Endpoint(f, ns), "S3", "ENDPOINT")
		}
	}
	return out
}

func envName(s string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(s))
}

// eventWriter turns what kind-aws prints into Progress events, a line each.
// Writes come from more than one goroutine (image loads, port forwards).
type eventWriter struct {
	send func(*targetv1.Event) error
	buf  []byte
	mu   sync.Mutex
}

type eventSender interface{ Send(*targetv1.Event) error }

func newEventWriter(s eventSender) *eventWriter { return &eventWriter{send: s.Send} }

func (e *eventWriter) Write(b []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.buf = append(e.buf, b...)
	for {
		i := bytes.IndexByte(e.buf, '\n')
		if i < 0 {
			return len(b), nil
		}
		line := string(e.buf[:i])
		e.buf = e.buf[i+1:]
		if err := e.send(
			&targetv1.Event{Event: &targetv1.Event_Progress{Progress: &targetv1.Progress{Line: line}}},
		); err != nil {
			return 0, errors.Join(errors.New("sending progress"), err)
		}
	}
}

// s3HostPort splits the instance's S3 endpoint URL (http://host:port).
func s3HostPort(u string) (string, uint32, bool) {
	hp, ok := strings.CutPrefix(u, "http://")
	if !ok {
		return "", 0, false
	}
	host, p, ok := strings.Cut(hp, ":")
	n, err := strconv.ParseUint(p, 10, 32)
	if !ok || err != nil {
		return "", 0, false
	}
	return host, uint32(n), true
}

// installedOr is the file to upgrade a shared cluster's components from: the
// one its last install applied, which its creator's project chose, never the
// file of whichever project ensures it next. A cluster with none recorded (its
// first install failed early) takes base. The installed file is taken whole:
// a cluster taken over from kind-aws create (#127) keeps the data services of
// its own instance, which re-installing without them would empty. A cluster
// Ensure made was only ever installed from its cluster sections.
func installedOr(ctx context.Context, w io.Writer, host *kube.Client, base *config.File) *config.File {
	saved, err := stack.InstalledConfig(ctx, host)
	if err != nil {
		output.Progress(
			w,
			"warning: kind cluster %s has no recorded install (%v); upgrading it from this file",
			base.Name,
			err,
		)
		return base
	}
	f := *saved
	f.HostMounts = base.HostMounts
	return &f
}

// projectAssociations are the runtime associations an earlier Install made
// for the project in ns.
func projectAssociations(ctx context.Context, kc *kube.Client, ns string) ([]string, error) {
	cm, err := kc.CS.CoreV1().ConfigMaps(ns).Get(ctx, projectConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if v := cm.Data[associationsKey]; v != "" {
		return strings.Split(v, ","), nil
	}
	return nil, nil
}

// serviceAccountsIn are the ServiceAccounts the file's podIdentity entries
// name in ns.
func serviceAccountsIn(f *config.File, ns string) []string {
	var out []string
	for _, a := range f.PodIdentity {
		if a.Namespace == ns && !slices.Contains(out, a.ServiceAccount) {
			out = append(out, a.ServiceAccount)
		}
	}
	return out
}

// vclusterOf is the vcluster the services go into: the one kind-compose
// made (isolation: vcluster), else the one the file says its context is
// (vcluster:), else none.
func vclusterOf(fromKindCompose *targetv1.VCluster, f *config.File) *targetv1.VCluster {
	if fromKindCompose != nil || f.AdoptVCluster == nil {
		return fromKindCompose
	}
	v := f.AdoptVCluster
	return &targetv1.VCluster{
		Host: &targetv1.Kube{Kubeconfig: v.HostKubeconfig, Context: v.HostContext, Namespace: v.HostNamespace},
		Name: v.Name,
	}
}

// podIdentityCluster is the cluster whose webhook and agent serve the
// project's pods: the one the services go into, or under isolation: vcluster
// the vcluster's host, where its pods run.
func podIdentityCluster(into *kube.Client, vc *targetv1.VCluster) (*kube.Client, error) {
	if vc == nil {
		return into, nil
	}
	if vc.GetHost().GetNamespace() == "" || vc.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "a vcluster with no host namespace or name")
	}
	return clientFor(vc.GetHost().GetKubeconfig(), vc.GetHost().GetContext())
}

// onHost is a, for a pod in vc: the vcluster syncs its ServiceAccount to the
// host namespace under the name vcluster.HostName gives, and its pods run as
// that one there, so that is the one associated, as an association on EKS
// names a host ServiceAccount. With no vcluster, a is unchanged.
func onHost(a config.Association, vc *targetv1.VCluster) config.Association {
	if vc == nil {
		return a
	}
	a.ServiceAccount = vcluster.HostName(a.ServiceAccount, a.Namespace, vc.GetName())
	a.Namespace = vc.GetHost().GetNamespace()
	return a
}

// podIdentityFor is the instance to install into ns and the associations it
// leaves the project holding, made on kc (podIdentityCluster), for the
// ServiceAccounts' host copies under a vcluster (onHost). On a cluster kind-aws made, the file's
// podIdentity entries become runtime associations whose pods are given the
// instance's S3, and the instance accepts the sessions the cluster's agent
// issues, as an EKS cluster's pods reach AWS. Anywhere else the instance's
// static keys stand in, and no association is made.
func podIdentityFor(
	ctx context.Context, w io.Writer, kc *kube.Client, f *config.File, ns string, made []string,
	vc *targetv1.VCluster,
) (stack.Instance, []string, error) {
	in := stack.Instance{Namespace: ns}
	if _, err := stack.InstalledConfig(ctx, kc); errors.Is(err, stack.ErrNoPodIdentity) {
		return in, nil, nil
	} else if err != nil {
		return in, nil, err
	}
	want := make([]config.Association, 0, len(f.PodIdentity))
	keys := make([]string, 0, len(f.PodIdentity))
	for _, a := range f.PodIdentity {
		a.S3Endpoint = projectS3Endpoint(a, f, ns)
		// rds-db:connect is the instance's localiam's, which reads this file:
		// the cluster's own RDS instances are not the project's.
		a.RDS = nil
		if vc != nil {
			// The cluster's STS is not resolvable in a vcluster; the
			// instance's is, and accepts the same sessions, which name the
			// host copy.
			a.STSEndpoint = stack.STSEndpoint(ns)
			if in.SessionServices == nil {
				in.SessionServices = map[string]string{}
			}
			in.SessionServices[a.Key()] = stack.SessionService(onHost(a, vc))
		}
		a = onHost(a, vc)
		want = append(want, a)
		keys = append(keys, a.Key())
	}
	// Made first: a cluster with no association yet has no Pod Identity, and
	// gets its session key with the first one.
	if len(want) > 0 || len(made) > 0 {
		if _, err := stack.ChangeAssociations(ctx, w, kc, stack.ReplaceRuntime(made, want)); err != nil {
			return in, nil, err
		}
	}
	key, err := stack.SessionKey(ctx, kc)
	if err == nil && key == "" && f.S3 != nil {
		// The project runs S3 before any association brought Pod Identity:
		// its instance must verify the sessions later ones bring (#124).
		key, err = stack.EnsureSessionKey(ctx, w, kc)
	}
	in.SessionKey = key
	return in, keys, err
}

// projectS3Endpoint is the S3 stand-in an association's pods are given on a
// provider target: the one the association names itself, another project's
// instance whose buckets it is granted (#124), else the project's own
// instance's ("" when the project runs none).
func projectS3Endpoint(a config.Association, f *config.File, ns string) string {
	if a.S3Endpoint != "" {
		return a.S3Endpoint
	}
	return stack.InstanceS3Endpoint(f, ns)
}

// elastiCacheEndpoints are a replication group's endpoints: its primary (or,
// with cluster mode, its configuration endpoint) and its reader.
func elastiCacheEndpoints(e config.ElastiCache) []*targetv1.Endpoint {
	role := "primary"
	if e.ClusterModeEnabled() {
		role = "configuration"
	}
	eps := []*targetv1.Endpoint{
		{Role: role, Host: e.Endpoint(), Port: port(e.Port), Tls: e.TransitEncryptionEnabled},
	}
	if e.ReaderEndpoint != "" {
		eps = append(
			eps,
			&targetv1.Endpoint{Role: "reader", Host: e.ReaderEndpoint, Port: port(e.Port), Tls: e.TransitEncryptionEnabled},
		)
	}
	return eps
}

// mskEndpoints are an MSK cluster's brokers, from its bootstrap string.
func mskEndpoints(m config.MSK) []*targetv1.Endpoint {
	var eps []*targetv1.Endpoint
	for _, b := range strings.Split(m.Bootstrap(), ",") {
		host, p, _ := strings.Cut(b, ":")
		n, perr := strconv.ParseUint(p, 10, 32)
		if perr != nil {
			continue
		}
		eps = append(eps, &targetv1.Endpoint{Role: "broker", Host: host, Port: uint32(n), Tls: !m.PlaintextListener()})
	}
	return eps
}
