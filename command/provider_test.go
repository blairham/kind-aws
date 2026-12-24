// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	kcplugin "github.com/blairham/kind-compose/pkg/plugin"
	"github.com/blairham/kind-compose/pkg/plugin/targetv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/kind-aws/internal/addons"
	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
)

// TestMain makes the test binary a provider when kind-compose's handshake
// starts it, as cmd/kind-aws does, so the contract is exercised over
// go-plugin.
func TestMain(m *testing.M) {
	if kcplugin.Launched() {
		kcplugin.Serve(&Provider{})
		return
	}
	os.Exit(m.Run())
}

func TestProviderServesConfigureOverThePlugin(t *testing.T) {
	dir := t.TempDir()
	adopted := filepath.Join(dir, "kind-aws.yml")
	if err := os.WriteFile(
		adopted,
		[]byte("name: dev\ncontext: k3d-dev\nkubeconfig: kube.yaml\ns3:\n  buckets: [b]\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	p, err := kcplugin.Open(context.Background(), os.Args[0], nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	resp, err := p.Configure(context.Background(), &targetv1.ConfigureRequest{Common: &targetv1.Common{Config: adopted}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resp.GetHandles(), []string{"remote"}) || !resp.GetVclusterInstall() ||
		resp.GetOutputPrefix() != "KIND_AWS_" {
		t.Errorf("Configure = %v, want a remote handle, vcluster installs and the KIND_AWS_ prefix", resp)
	}
	_, err = p.Configure(context.Background(), &targetv1.ConfigureRequest{
		Common: &targetv1.Common{Config: filepath.Join(dir, "missing.yml")},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("Configure of a missing file = %v, want InvalidArgument", err)
	}
}

func TestProviderFileResolvesAnAdoptedKubeconfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kind-aws.yml")
	if err := os.WriteFile(
		path,
		[]byte("name: dev\ncontext: k3d-dev\nkubeconfig: kube.yaml\ns3:\n  buckets: [b]\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	f, err := providerFile(&targetv1.Common{Config: path})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "kube.yaml"); f.AdoptKubeconfig != want {
		t.Errorf("kubeconfig = %q, want %q (beside the file)", f.AdoptKubeconfig, want)
	}
	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), "services install -context") {
		t.Errorf("the CLI's Load of an adopting file = %v, want a refusal pointing at services install", err)
	}
	if err := os.WriteFile(path, []byte("name: dev\nkubeconfig: kube.yaml\ns3:\n  buckets: [b]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := providerFile(&targetv1.Common{Config: path}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("kubeconfig: without context: = %v, want InvalidArgument", err)
	}
}

// The kind handle maps every ECR registry to the stand-in's address on this
// machine (kind-compose#121), so kind-compose pushes there under a
// registry: that keeps the ECR name; without ecr: there is no map.
func TestKindHandleRegistryPush(t *testing.T) {
	const a = "123456789012.dkr.ecr.us-east-1.amazonaws.com"
	const b = "210987654321.dkr.ecr.eu-west-1.amazonaws.com"
	for name, c := range map[string]struct {
		want map[string]string
		yml  string
	}{
		"ecr": {
			yml:  "name: t\necr:\n  registries: [" + a + ", " + b + "]\n",
			want: map[string]string{a: "127.0.0.1:5001", b: "127.0.0.1:5001"},
		},
		"ecr on port": {
			yml:  "name: t\necr:\n  registries: [" + a + "]\n  port: 5555\n",
			want: map[string]string{a: "127.0.0.1:5555"},
		},
		"no ecr": {yml: "name: t\n"},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), config.DefaultFile)
			if err := os.WriteFile(p, []byte(c.yml), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := config.Load(p)
			if err != nil {
				t.Fatal(err)
			}
			h := kindHandle(clusterFile(f), "kubeconfig", nil).GetKind()
			if got := h.GetRegistryPush(); !maps.Equal(got, c.want) {
				t.Errorf("registry_push = %v, want %v", got, c.want)
			}
		})
	}
}

func TestOutputsAreTheFilesNames(t *testing.T) {
	f := &config.File{
		RDS: []config.RDS{{Endpoint: "orders-db.abc123.us-east-1.rds.amazonaws.com", Port: 3306}},
		ElastiCache: []config.ElastiCache{{
			PrimaryEndpoint: "master.sessions.abc123.use1.cache.amazonaws.com",
			ReaderEndpoint:  "replica.sessions.abc123.use1.cache.amazonaws.com",
		}},
		MSK: []config.MSK{
			{
				ClusterName: "events",
				Brokers:     []string{"b-1.events.x.kafka.us-east-1.amazonaws.com", "b-2.events.x.kafka.us-east-1.amazonaws.com"},
			},
		},
		S3: &config.S3{Buckets: []string{"my.bucket"}},
	}
	got := outputs(f, "")
	want := map[string]string{
		"KIND_AWS_RDS_ORDERS_DB_ENDPOINT":                "orders-db.abc123.us-east-1.rds.amazonaws.com",
		"KIND_AWS_RDS_ORDERS_DB_PORT":                    "3306",
		"KIND_AWS_ELASTICACHE_SESSIONS_PRIMARY_ENDPOINT": "master.sessions.abc123.use1.cache.amazonaws.com",
		"KIND_AWS_ELASTICACHE_SESSIONS_READER_ENDPOINT":  "replica.sessions.abc123.use1.cache.amazonaws.com",
		"KIND_AWS_MSK_EVENTS_BOOTSTRAP":                  "b-1.events.x.kafka.us-east-1.amazonaws.com:9092,b-2.events.x.kafka.us-east-1.amazonaws.com:9092",
		"KIND_AWS_S3_MY_BUCKET_NAME":                     "my.bucket",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("outputs = %v, want exactly %v", got, want)
	}
}

func TestClusterFileHasNoDataServices(t *testing.T) {
	f := &config.File{
		Name:        "t",
		RDS:         []config.RDS{{Endpoint: "a.b.c"}},
		S3:          &config.S3{Port: config.DefaultS3Port},
		PodIdentity: []config.Association{{Namespace: "n"}},
		ECR:         &config.ECR{},

		MSKServerless: []config.MSKServerless{{ClusterName: "events"}},
	}
	c := clusterFile(f)
	if c.RDS != nil || c.S3 != nil || c.PodIdentity != nil || c.ElastiCache != nil || c.MSK != nil ||
		c.MSKServerless != nil {
		t.Errorf("clusterFile kept data services: %+v", c)
	}
	if c.ECR == nil || len(f.RDS) != 1 {
		t.Error("clusterFile must keep the cluster-wide sections and leave the file as it was")
	}
}

func TestUpgrades(t *testing.T) {
	for _, c := range []struct {
		recorded, version string
		install, refused  bool
	}{
		{"", "0.9.0", true, false},
		{"0.9.0", "dev", true, false},
		{"0.9.0", "0.9.0", false, false},
		{"0.9.0", "0.9.1", true, false},
		{"0.9.1", "0.9.0", false, false},
		{"0.9.0", "0.10.0", true, false},
		{"0.9.0", "1.0.0", false, true},
		{"1.2.0", "0.9.0", false, true},
	} {
		install, err := upgrades(c.recorded, c.version)
		if install != c.install || (err != nil) != c.refused {
			t.Errorf(
				"upgrades(%q, %q) = %v, %v; want install %v, refused %v",
				c.recorded,
				c.version,
				install,
				err,
				c.install,
				c.refused,
			)
		}
	}
}

func TestOtherUsers(t *testing.T) {
	me := &targetv1.Common{Project: "shop", Target: "local"}
	owner := func(data map[string]string) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: ownerConfigMap, Namespace: addons.Namespace}, Data: data}
	}
	state := func(ns string) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: addons.StateConfigMap, Namespace: ns}}
	}
	project := func(ns, p, tgt string) *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: projectConfigMap, Namespace: ns},
			Data:       map[string]string{"project": p, "target": tgt},
		}
	}
	mine := map[string]string{ownerCreator: "shop/local", userKey(me): "shop/local"}
	for _, c := range []struct {
		name string
		rec  *corev1.ConfigMap
		objs []*corev1.ConfigMap
		want []string
	}{
		{"created by me, my instance only", owner(mine), []*corev1.ConfigMap{state("shop"), project("shop", "shop", "local")}, nil},
		{"made by kind-aws create", nil, nil, []string{"whoever made it with kind-aws create"}},
		// The creator is a user by its user key only: once it has left, it no
		// longer holds the cluster (the orphan this replaced).
		{"created by another project, which left", owner(map[string]string{ownerCreator: "blog/local"}), nil, nil},
		{"created by another project", owner(map[string]string{ownerCreator: "blog/local", "user.blog.local": "blog/local"}), nil, []string{"blog/local"}},
		{"another project joined", owner(map[string]string{ownerCreator: "shop/local", "user.blog.local": "blog/local"}), nil, []string{"blog/local"}},
		{"another project's instance", owner(mine), []*corev1.ConfigMap{state("blog"), project("blog", "blog", "local")}, []string{"blog/local"}},
		{"an instance services install made", owner(mine), []*corev1.ConfigMap{state("team")}, []string{"the services in namespace team"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := fake.NewClientset()
			for _, o := range c.objs {
				if _, err := cs.CoreV1().
					ConfigMaps(o.Namespace).
					Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := otherUsers(context.Background(), &kube.Client{CS: cs}, c.rec, me)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("otherUsers = %q, want %q", got, c.want)
			}
		})
	}
}

type sentEvents struct{ lines []string }

func (s *sentEvents) Send(e *targetv1.Event) error {
	s.lines = append(s.lines, e.GetProgress().GetLine())
	return nil
}

func TestEventWriterSendsWholeLines(t *testing.T) {
	var s sentEvents
	w := newEventWriter(&s)
	for _, part := range []string{"creating kind", " cluster t\nins", "talling add-ons\n", "partial"} {
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"creating kind cluster t", "installing add-ons"}; !slices.Equal(s.lines, want) {
		t.Errorf("lines = %q, want %q", s.lines, want)
	}
}

// Each MSK cluster provides kafka, guaranteeing its bootstrap, which is the
// value its compose output has; each RDS instance provides its engine with
// host, port and user, and its master password as a reference to the
// instance's Secret in the project's namespace, never the value (#119).
func TestProvided(t *testing.T) {
	f := &config.File{
		RDS: []config.RDS{
			{
				Endpoint: "orders-db.abc123.us-east-1.rds.amazonaws.com", Port: 5432, Engine: config.EnginePostgres,
				MasterUsername: "app", MasterPassword: "hunter2", DBName: "orders",
			},
			{Endpoint: "legacy.abc123.us-east-1.rds.amazonaws.com", Port: 3306, MasterUsername: "root"},
		},
		MSK: []config.MSK{{
			ClusterName: "events",
			Brokers:     []string{"b-1.events.x.kafka.us-east-1.amazonaws.com", "b-2.events.x.kafka.us-east-1.amazonaws.com"},
		}},
	}
	got := provided(f, "shop")
	if len(got) != 3 {
		t.Fatalf("provided = %v; want msk/events, rds/orders-db and rds/legacy", got)
	}
	s := got["msk/events"]
	if !slices.Equal(s.GetCapabilities()["kafka"].GetOutputs(), []string{"bootstrap"}) ||
		s.GetOutputs()["bootstrap"] != outputs(f, "")["KIND_AWS_MSK_EVENTS_BOOTSTRAP"] {
		t.Fatalf("msk/events = %v", s)
	}
	pg := got["rds/orders-db"]
	c := pg.GetCapabilities()["postgres"]
	o := pg.GetOutputs()
	if !slices.Equal(c.GetOutputs(), []string{"host", "port", "user"}) ||
		!slices.Equal(c.GetSecrets(), []string{"password"}) ||
		o["host"] != outputs(f, "")["KIND_AWS_RDS_ORDERS_DB_ENDPOINT"] ||
		o["port"] != "5432" ||
		o["user"] != "app" ||
		o["database"] != "orders" {
		t.Fatalf("rds/orders-db = %v", pg)
	}
	want := addons.RDSCredentials(f.RDS[0])
	if r := pg.GetSecrets()["password"]; r.GetNamespace() != "shop" || r.GetName() != want.Name ||
		!slices.Equal(r.GetKeys(), []string{"POSTGRES_PASSWORD"}) {
		t.Fatalf("rds/orders-db's password = %v", r)
	}
	for _, v := range o {
		if v == "hunter2" {
			t.Fatal("the master password is an output")
		}
	}
	my := got["rds/legacy"]
	if my.GetCapabilities()["mysql"] == nil ||
		!slices.Equal(my.GetSecrets()["password"].GetKeys(), []string{"MYSQL_ROOT_PASSWORD"}) {
		t.Fatalf("rds/legacy = %v; want mysql, the default engine", my)
	}
	if _, ok := my.GetOutputs()["database"]; ok {
		t.Fatalf("rds/legacy has a database with no dbName: %v", my.GetOutputs())
	}
}

func TestConfigureOfAClusterFileIsAKindHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kind-aws.yml")
	if err := os.WriteFile(path, []byte("name: shop\nnodeGroups:\n  - name: apps\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, err := (&Provider{}).Configure(
		context.Background(),
		&targetv1.ConfigureRequest{Common: &targetv1.Common{Config: path}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resp.GetHandles(), []string{"kind"}) {
		t.Errorf("handles = %q, want kind", resp.GetHandles())
	}
}

func TestDescribeReadiness(t *testing.T) {
	f := &config.File{S3: &config.S3{Buckets: []string{"b"}}}
	ready := &addons.Status{
		S3Endpoint: "http://s3.shop.svc.cluster.local:8333",
		Workloads:  []addons.Workload{{Kind: "StatefulSet", Name: "s3", Ready: 1, Want: 1}},
	}
	got := describeInstance(f, "shop", ready).GetServices()
	if len(got) != 1 || !got[0].GetReady() {
		t.Fatalf("services = %v, want b ready", got)
	}
	if eps := got[0].GetEndpoints(); len(eps) != 1 || eps[0].GetHost() != "s3.shop.svc.cluster.local" ||
		eps[0].GetPort() != 8333 {
		t.Errorf("endpoints = %v, want the instance's S3 endpoint", eps)
	}
	ready.Workloads[0].Ready = 0
	if describeInstance(f, "shop", ready).GetServices()[0].GetReady() {
		t.Error("a stand-in with no ready replica is reported ready")
	}
}

// Credentials are references into the instance's namespace, never values.
func TestDescribeReportsCredentialReferences(t *testing.T) {
	f := &config.File{
		RDS: []config.RDS{{Endpoint: "orders.abc.us-east-1.rds.amazonaws.com", MasterPassword: "s3cret-pw"}},
		ElastiCache: []config.ElastiCache{
			{PrimaryEndpoint: "master.cache.abc.use1.cache.amazonaws.com", AuthToken: "s3cret-token"},
		},
	}
	r := describeInstance(f, "shop", &addons.Status{})
	if ca := r.GetCa(); ca.GetNamespace() != "shop" || ca.GetName() != addons.CASecret {
		t.Errorf("ca = %v, want the instance's %s", ca, addons.CASecret)
	}
	for _, s := range r.GetServices() {
		if len(s.GetCredentials()) != 1 || s.GetCredentials()[0].GetNamespace() != "shop" ||
			s.GetCredentials()[0].GetName() == "" {
			t.Errorf("%s credentials = %v, want one reference in shop", s.GetType(), s.GetCredentials())
		}
	}
	if out := r.String(); strings.Contains(out, "s3cret") {
		t.Errorf("describe carries a credential's value: %s", out)
	}
	f.ElastiCache[0].AuthToken = ""
	if c := describeInstance(f, "shop", &addons.Status{}).GetServices()[1].GetCredentials(); len(c) != 0 {
		t.Errorf("a group with no AUTH token reports credentials %v", c)
	}
}

// A newer kind-aws upgrading a shared cluster installs from what the cluster
// was installed from, not from the joining project's file.
func TestUpgradeUsesTheInstalledFile(t *testing.T) {
	saved, err := json.Marshal(
		map[string]any{"file": &config.File{Name: "shared", ECR: &config.ECR{Port: 5001}}, "image": "i"},
	)
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: addons.ClusterConfigSecret, Namespace: addons.Namespace},
		Data:       map[string][]byte{"config.json": saved},
	}
	joining := &config.File{Name: "shared", ECR: &config.ECR{Port: 5999}, HostMounts: []string{"/home/x"}}
	var w bytes.Buffer
	got := installedOr(context.Background(), &w, &kube.Client{CS: fake.NewClientset(secret)}, joining)
	if got.ECR == nil || got.ECR.Port != 5001 {
		t.Errorf("upgraded from %+v, want the installed file's ECR (port 5001)", got.ECR)
	}
	got = installedOr(context.Background(), &w, &kube.Client{CS: fake.NewClientset()}, joining)
	if got != joining || !strings.Contains(w.String(), "no recorded install") {
		t.Errorf("with nothing recorded: %+v and %q, want this file and a warning", got, w.String())
	}
}

// With the namespace kind-compose installs into, the project's in-cluster S3
// endpoint is an output too.
func TestOutputsNameTheProjectsS3Endpoint(t *testing.T) {
	f := &config.File{S3: &config.S3{Buckets: []string{"b"}, Port: 8333}}
	if got := outputs(f, "shop")["KIND_AWS_S3_ENDPOINT"]; got != "http://s3.shop.svc.cluster.local:8333" {
		t.Errorf("KIND_AWS_S3_ENDPOINT = %q", got)
	}
	if _, ok := outputs(f, "")["KIND_AWS_S3_ENDPOINT"]; ok {
		t.Error("an S3 endpoint with no namespace")
	}
	if _, ok := outputs(&config.File{}, "shop")["KIND_AWS_S3_ENDPOINT"]; ok {
		t.Error("an S3 endpoint with no s3:")
	}
}

// Under a vcluster an association names the ServiceAccount's host copy, in
// the vcluster's host namespace; anywhere else it is as the file says.
func TestAssociationsUnderAVClusterNameTheHostCopy(t *testing.T) {
	a := config.Association{Namespace: "shop", ServiceAccount: "api", RoleARN: "arn:aws:iam::000000000000:role/api"}
	if got := onHost(a, nil); got.Key() != "shop/api" {
		t.Errorf("no vcluster: %s", got.Key())
	}
	vc := &targetv1.VCluster{Host: &targetv1.Kube{Context: "kind-shared", Namespace: "shop-host"}, Name: "vc"}
	got := onHost(a, vc)
	if got.Key() != "shop-host/api-x-shop-x-vc" || got.RoleARN != a.RoleARN {
		t.Errorf("under a vcluster: %s (%s)", got.Key(), got.RoleARN)
	}
	if _, err := podIdentityCluster(
		nil,
		&targetv1.VCluster{Host: &targetv1.Kube{}, Name: "vc"},
	); status.Code(
		err,
	) != codes.InvalidArgument {
		t.Errorf("a vcluster with no host namespace: %v", err)
	}
}

// Install makes the ServiceAccounts the podIdentity entries name in its
// namespace, once each, and none elsewhere.
func TestServiceAccountsInTheNamespace(t *testing.T) {
	f := &config.File{PodIdentity: []config.Association{
		{Namespace: "shop", ServiceAccount: "api"},
		{Namespace: "other", ServiceAccount: "batch"},
		{Namespace: "shop", ServiceAccount: "api"},
		{Namespace: "shop", ServiceAccount: "reader"},
	}}
	if got := serviceAccountsIn(f, "shop"); !slices.Equal(got, []string{"api", "reader"}) {
		t.Errorf("serviceAccountsIn = %v", got)
	}
}

// A file whose context is a vcluster says so, and kind-aws treats it as the
// vcluster kind-compose would have named; kind-compose's own wins.
func TestAFilesAdoptedVCluster(t *testing.T) {
	f := &config.File{AdoptContext: "vcluster-run-1", AdoptVCluster: &config.AdoptedVCluster{
		Name: "run-1", HostContext: "kind-shared", HostKubeconfig: "/h", HostNamespace: "run-1",
	}}
	vc := vclusterOf(nil, f)
	if vc.GetName() != "run-1" || vc.GetHost().GetContext() != "kind-shared" ||
		vc.GetHost().GetKubeconfig() != "/h" || vc.GetHost().GetNamespace() != "run-1" {
		t.Errorf("vcluster = %v", vc)
	}
	mine := &targetv1.VCluster{Name: "vc", Host: &targetv1.Kube{Namespace: "shop"}}
	if vclusterOf(mine, f) != mine {
		t.Error("the file's vcluster beat kind-compose's")
	}
	if vclusterOf(nil, &config.File{}) != nil {
		t.Error("a vcluster with none named")
	}
	for _, bad := range []*config.File{
		{Name: "x", AdoptVCluster: &config.AdoptedVCluster{Name: "r", HostContext: "h", HostNamespace: "r"}},
		{Name: "x", AdoptContext: "c", AdoptVCluster: &config.AdoptedVCluster{Name: "r", HostContext: "h"}},
	} {
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "vcluster:") {
			t.Errorf("%+v: %v, want a vcluster: error", bad.AdoptVCluster, err)
		}
	}
}

// A cluster-mode group is given by its configuration endpoint.
func TestOutputsNameACachesConfigurationEndpoint(t *testing.T) {
	f := &config.File{ElastiCache: []config.ElastiCache{{
		ConfigurationEndpoint: "clustercfg.sessions.abc123.use1.cache.amazonaws.com",
		ClusterMode:           config.ClusterModeEnabled,
	}}}
	got := outputs(f, "")
	want := map[string]string{
		"KIND_AWS_ELASTICACHE_SESSIONS_CONFIGURATION_ENDPOINT": "clustercfg.sessions.abc123.use1.cache.amazonaws.com",
	}
	if len(got) != 1 ||
		got["KIND_AWS_ELASTICACHE_SESSIONS_CONFIGURATION_ENDPOINT"] != want["KIND_AWS_ELASTICACHE_SESSIONS_CONFIGURATION_ENDPOINT"] {
		t.Errorf("outputs = %v, want %v", got, want)
	}
}

// A Serverless cluster's output and endpoint are its one bootstrap name, on
// IAM's port, over TLS.
func TestServerlessMSKIsItsBootstrap(t *testing.T) {
	const boot = "boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com"
	s := config.MSKServerless{ClusterName: "stream", Bootstrap: boot}
	f := &config.File{Region: "us-east-1", MSKServerless: []config.MSKServerless{s}}
	if got := outputs(f, "")["KIND_AWS_MSK_STREAM_BOOTSTRAP"]; got != boot+":9098" {
		t.Errorf("output %q", got)
	}
	r := describeInstance(f, "app", &addons.Status{})
	if len(r.Services) != 1 || r.Services[0].Type != "msk" || r.Services[0].Name != "stream" ||
		len(r.Services[0].Endpoints) != 1 || r.Services[0].Endpoints[0].Host != boot ||
		r.Services[0].Endpoints[0].Port != 9098 || !r.Services[0].Endpoints[0].Tls {
		t.Errorf("services %v", r.Services)
	}
}

// An association that names another project's S3 instance keeps it (#124):
// a project granted a platform project's buckets is pointed there, not at
// its own instance or at none. Without one, the project's own instance's
// endpoint is filled in, "" when it runs no S3.
func TestProjectS3EndpointKeepsAnotherInstances(t *testing.T) {
	platform := addons.InstanceS3Endpoint(&config.File{S3: &config.S3{Port: config.DefaultS3Port}}, "platform")
	if platform == "" {
		t.Fatal("the platform instance has no S3 endpoint to name")
	}
	withS3, noS3 := &config.File{S3: &config.S3{Port: config.DefaultS3Port}}, &config.File{}
	for _, c := range []struct {
		name string
		a    config.Association
		f    *config.File
		want string
	}{
		{"another instance's, project without S3", config.Association{S3Endpoint: platform}, noS3, platform},
		{"another instance's, project with S3", config.Association{S3Endpoint: platform}, withS3, platform},
		{"none named, project with S3", config.Association{}, withS3, addons.InstanceS3Endpoint(withS3, "login")},
		{"none named, project without S3", config.Association{}, noS3, ""},
	} {
		if got := projectS3Endpoint(c.a, c.f, "login"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if own := addons.InstanceS3Endpoint(withS3, "login"); own == platform || !strings.Contains(own, "login") {
		t.Errorf("the project's own endpoint %q does not tell the two apart", own)
	}
}

// An MSK Serverless cluster provides kafka as a provisioned one does, with
// its bootstrap name on IAM's port: everything that offers MSK reads AllMSK,
// never MSK alone, or a Serverless cluster is installed but never offered.
func TestProvidedOffersMSKServerless(t *testing.T) {
	const boot = "boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com"
	f := &config.File{
		Region: "us-east-1",
		MSKServerless: []config.MSKServerless{{
			ClusterName: "events",
			Bootstrap:   boot,
			VPCConfigs:  []config.MSKVPCConfig{{SubnetIDs: []string{"a", "b"}}},
		}},
	}
	s, ok := provided(f, "shop")["msk/events"]
	if !ok {
		t.Fatalf("msk/events is not provided: %v", provided(f, "shop"))
	}
	if !slices.Equal(s.GetCapabilities()["kafka"].GetOutputs(), []string{"bootstrap"}) {
		t.Errorf("msk/events capabilities = %v", s.GetCapabilities())
	}
	want := fmt.Sprintf("%s:%d", boot, config.MSKPortIAM)
	if got := s.GetOutputs()["bootstrap"]; got != want || got != outputs(f, "")["KIND_AWS_MSK_EVENTS_BOOTSTRAP"] {
		t.Errorf("bootstrap = %q, want %q (and the compose output's value)", got, want)
	}
}

// A cluster Ensure creates mounts nothing from this machine unless the file
// asks with mountHome:, since a mount exposes every file under it to the
// cluster's nodes; with it, the home directory, read from the given source.
func TestEnsureMountsTheHomeDirectoryOnlyWhenAsked(t *testing.T) {
	home := func() (string, error) { return "/home/someone", nil }
	got, err := createMounts(&config.File{Name: "c"}, home)
	if err != nil || len(got) != 0 {
		t.Errorf("without mountHome: mounts %v (%v), want none", got, err)
	}
	got, err = createMounts(&config.File{Name: "c", MountHome: true}, home)
	if err != nil || !slices.Equal(got, []string{"/home/someone"}) {
		t.Errorf("with mountHome: mounts %v (%v), want the home directory", got, err)
	}
	if _, err = createMounts(
		&config.File{MountHome: true},
		func() (string, error) { return "", os.ErrNotExist },
	); err == nil {
		t.Error("an unknown home directory was not an error")
	}
}
