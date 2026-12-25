// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/blairham/kind-compose/pkg/plugin/targetv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/stack"
)

// Every project of a cluster with a record gets an OWNED handle, so each
// one's down -v reaches Delete; one kind-aws create made stays SHARED.
func TestKindHandleOwnershipFollowsTheRecord(t *testing.T) {
	base := &config.File{Name: "t"}
	if got := kindHandle(base, "k", nil).GetOwnership(); got != targetv1.Ownership_OWNERSHIP_SHARED {
		t.Errorf("no record: %v, want SHARED", got)
	}
	rec := ownerRecord("blog/local", originEnsure, nil, "")
	if got := kindHandle(base, "k", rec).GetOwnership(); got != targetv1.Ownership_OWNERSHIP_OWNED {
		t.Errorf("a record naming another creator: %v, want OWNED", got)
	}
}

// The creator leaving first leaves the cluster to the other project, and
// the other project, leaving last, is told nobody is left: the orphan this
// fixes, where the creator was refused and the other never deleted it.
func TestLastOneOutIsTold(t *testing.T) {
	ctx := context.Background()
	shop := &targetv1.Common{Project: "shop", Target: "local"}
	blog := &targetv1.Common{Project: "blog", Target: "local"}
	rec := ownerRecord(member(shop), originEnsure, nil, "")
	rec.Data[userKey(shop)] = member(shop)
	rec.Data[userKey(blog)] = member(blog)
	host := &kube.Client{CS: fake.NewClientset(rec)}

	others, found, err := leaveCluster(ctx, host, shop, true)
	if err != nil || !found || !slices.Equal(others, []string{"blog/local"}) {
		t.Fatalf("dry run, creator: %q %v %v", others, found, err)
	}
	if r, _, _ := readOwner(ctx, host); r.Data[userKey(shop)] == "" {
		t.Fatal("a dry run took the creator off the users")
	}
	others, found, err = leaveCluster(ctx, host, shop, false)
	if err != nil || !found || !slices.Equal(others, []string{"blog/local"}) {
		t.Fatalf("creator leaving first: %q %v %v, want blog/local left", others, found, err)
	}
	others, found, err = leaveCluster(ctx, host, blog, false)
	if err != nil || !found || len(others) != 0 {
		t.Fatalf("the other leaving last: %q %v %v, want nobody left", others, found, err)
	}
	if r, _, _ := readOwner(ctx, host); r.Data[userKey(shop)] != "" || r.Data[userKey(blog)] != "" {
		t.Errorf("users left in the record: %v", r.Data)
	}
}

// A services instance nobody's project made keeps the cluster after the last
// project leaves; a cluster with no record is not found.
func TestLeavingRespectsOtherUsers(t *testing.T) {
	ctx := context.Background()
	shop := &targetv1.Common{Project: "shop", Target: "local"}
	rec := ownerRecord(member(shop), originEnsure, nil, "")
	rec.Data[userKey(shop)] = member(shop)
	state := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: stack.StateConfigMap, Namespace: "team"}}
	others, _, err := leaveCluster(ctx, &kube.Client{CS: fake.NewClientset(rec, state)}, shop, false)
	if err != nil || !slices.Equal(others, []string{"the services in namespace team"}) {
		t.Errorf("with a services instance: %q %v", others, err)
	}
	_, found, err := leaveCluster(ctx, &kube.Client{CS: fake.NewClientset()}, shop, false)
	if err != nil || found {
		t.Errorf("no record: found %v, %v", found, err)
	}
}

func TestClusterSectionsDiffer(t *testing.T) {
	a := &config.File{
		Name: "t", Region: "us-east-1", NodeGroups: []config.NodeGroup{{Name: "a", Count: 1}},
		RDS: []config.RDS{{Endpoint: "db.example"}}, TakeOwnership: true,
	}
	b := &config.File{Name: "t", Region: "us-east-1", NodeGroups: []config.NodeGroup{{Name: "a", Count: 1}}}
	if d, err := clusterSectionsDiffer(a, b); err != nil || len(d) != 0 {
		t.Errorf("data services and takeOwnership counted: %q", d)
	}
	b.NodeGroups = append(b.NodeGroups, config.NodeGroup{Name: "gpu", Count: 1})
	b.ECR = &config.ECR{Port: 5001}
	if d, err := clusterSectionsDiffer(a, b); err != nil || !slices.Equal(d, []string{"ecr", "nodeGroups"}) {
		t.Errorf("differ = %q, want ecr, nodeGroups", d)
	}
}

func TestReleaseOf(t *testing.T) {
	for image, want := range map[string]string{
		ReleaseImage + ":0.18.0":           "0.18.0",
		"ghcr.io/blairham/kind-aws:0.19.0": "0.19.0",
		DevImage:                           "",
		ReleaseImage + ":0.18.0-rc.1":      "",
		"other:1.2.3":                      "",
	} {
		if got := releaseOf(image); got != want {
			t.Errorf("releaseOf(%q) = %q, want %q", image, got, want)
		}
	}
}

// Taking over a cluster kind-aws create made is refused when the file's
// cluster sections differ from what is installed, and otherwise records the
// project as creator with the installed release.
func TestTakeOwnership(t *testing.T) {
	ctx := context.Background()
	shop := &targetv1.Common{Project: "shop", Target: "local"}
	installed := &config.File{Name: "t", ECR: &config.ECR{Port: 5001}, RDS: []config.RDS{{Endpoint: "db.example"}}}
	saved, err := json.Marshal(map[string]any{"file": installed, "image": ReleaseImage + ":0.18.0"})
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: stack.ClusterConfigSecret, Namespace: stack.Namespace},
		Data:       map[string][]byte{"config.json": saved},
	}
	var w bytes.Buffer
	host := &kube.Client{CS: fake.NewClientset(secret)}

	_, err = takeOwnership(ctx, &w, host, &config.File{Name: "t", ECR: &config.ECR{Port: 5999}}, shop)
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "ecr") {
		t.Errorf("a different ecr: %v, want FailedPrecondition naming ecr", err)
	}
	rec, err := takeOwnership(ctx, &w, host, &config.File{Name: "t", ECR: &config.ECR{Port: 5001}}, shop)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Data[ownerCreator] != "shop/local" || rec.Data[ownerOrigin] != originTakeOwnership ||
		rec.Data[ownerVersion] != "0.18.0" || rec.Data[ownerMounts] != "" {
		t.Errorf("record = %v", rec.Data)
	}
	_, err = takeOwnership(ctx, &w, &kube.Client{CS: fake.NewClientset()}, &config.File{Name: "t"}, shop)
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("no recorded install: %v, want FailedPrecondition", err)
	}
}

// An upgrade re-installs the installed file whole, so a cluster taken over
// from kind-aws create keeps its own instance's data services.
func TestUpgradeKeepsTheClustersOwnInstance(t *testing.T) {
	installed := &config.File{Name: "t", RDS: []config.RDS{{Endpoint: "db.example"}}}
	saved, err := json.Marshal(map[string]any{"file": installed, "image": "i"})
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: stack.ClusterConfigSecret, Namespace: stack.Namespace},
		Data:       map[string][]byte{"config.json": saved},
	}
	var w bytes.Buffer
	got := installedOr(context.Background(), &w, &kube.Client{CS: fake.NewClientset(secret)}, &config.File{Name: "t"})
	if len(got.RDS) != 1 {
		t.Errorf("upgraded from %+v, want the installed RDS kept", got)
	}
}

// A joining file whose cluster sections differ from the installed ones is
// told which, and whose config the cluster runs; a matching one is not (#128).
func TestWarnClusterDrift(t *testing.T) {
	installed := &config.File{Name: "t", ECR: &config.ECR{Port: 5001}}
	saved, err := json.Marshal(map[string]any{"file": installed, "image": "i"})
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: stack.ClusterConfigSecret, Namespace: stack.Namespace},
		Data:       map[string][]byte{"config.json": saved},
	}
	host := &kube.Client{CS: fake.NewClientset(secret)}
	rec := ownerRecord("shop/local", originEnsure, nil, "")
	for name, c := range map[string]struct {
		file *config.File
		rec  *corev1.ConfigMap
		want string
	}{
		"same":                 {file: &config.File{Name: "t", ECR: &config.ECR{Port: 5001}}, rec: rec},
		"node group added":     {file: &config.File{Name: "t", ECR: &config.ECR{Port: 5001}, NodeGroups: []config.NodeGroup{{Name: "gpu", Count: 1}}}, rec: rec, want: "warning: kind cluster t runs the cluster config of shop/local, which created it; this file's nodeGroups differ and are not applied"},
		"kind-aws create made": {file: &config.File{Name: "t"}, want: "warning: kind cluster t runs the cluster config kind-aws create installed; this file's ecr differ and are not applied"},
	} {
		t.Run(name, func(t *testing.T) {
			var w bytes.Buffer
			warnClusterDrift(context.Background(), &w, host, c.file, c.rec)
			if got := strings.TrimSpace(w.String()); got != c.want {
				t.Errorf("warning = %q, want %q", got, c.want)
			}
		})
	}
	var w bytes.Buffer
	warnClusterDrift(context.Background(), &w, &kube.Client{CS: fake.NewClientset()}, &config.File{Name: "t"}, rec)
	if w.Len() != 0 {
		t.Errorf("no recorded install: %q, want nothing", w.String())
	}
}
