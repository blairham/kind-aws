// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
)

func s3TestFile() *config.File {
	const role = "arn:aws:iam::111122223333:role/r"
	return &config.File{
		Region: "eu-west-1",
		S3:     &config.S3{Buckets: []string{"logs", "data"}, Port: 9000, Storage: "1Gi"},
		PodIdentity: []config.Association{
			{Namespace: "app", ServiceAccount: "api", RoleARN: role, S3: &config.S3Access{
				Read: []string{"logs"}, Write: []string{"data"},
			}},
			{Namespace: "app", ServiceAccount: "none", RoleARN: role},
		},
	}
}

// Read gets and lists, write also puts, each only on the buckets named: an
// action without a bucket would reach every one. An association without
// grants has an identity that may do nothing.
func TestS3ActionsAreScopedToTheGrantedBuckets(t *testing.T) {
	for _, c := range []struct {
		grants *config.S3Access
		want   []string
	}{
		{nil, []string{}},
		{&config.S3Access{Read: []string{"logs"}}, []string{"List:logs", "Read:logs"}},
		{&config.S3Access{Write: []string{"data"}}, []string{"List:data", "Read:data", "Write:data"}},
		{
			&config.S3Access{Read: []string{"data", "logs"}, Write: []string{"data"}},
			[]string{"List:data", "List:logs", "Read:data", "Read:logs", "Write:data"},
		},
	} {
		if got := s3Actions(c.grants); got == nil || !slices.Equal(got, c.want) {
			t.Errorf("s3Actions(%+v) = %#v, want %v", c.grants, got, c.want)
		}
	}
}

// SeaweedFS in an instance knows the keys the instance's Secret holds, with
// the grants of the association each is for, and an admin.
func TestInstanceIdentitiesHoldTheStaticKeys(t *testing.T) {
	f := s3TestFile()
	keys := iamKeys{
		"app/api":  {AccessKeyID: "AKIAAPI", SecretAccessKey: "sa"},
		"app/none": {AccessKeyID: "AKIANONE", SecretAccessKey: "sn"},
	}
	b, err := instanceIdentities(f, podidentity.Keys{AccessKeyID: "ADMIN", SecretAccessKey: "x"}, keys)
	if err != nil {
		t.Fatal(err)
	}
	var got seaweedIdentities
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	lines := make([]string, 0, len(got.Identities))
	for _, id := range got.Identities {
		lines = append(lines, id.Name+" "+id.Credentials[0]["accessKey"]+" "+id.Credentials[0]["secretKey"]+" "+
			strings.Join(id.Actions, ","))
	}
	want := []string{
		"kind-aws-admin ADMIN x Admin,Read,Write,List,Tagging",
		"app.api AKIAAPI sa List:data,List:logs,Read:data,Read:logs,Write:data",
		"app.none AKIANONE sn ",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("identities\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// An instance's SeaweedFS is in its namespace and fits its cluster; nothing
// serves a load balancer class there, and it has no sessions to verify. A
// kind-aws cluster's is as it was.
func TestSeaweedFSFitsTheInstance(t *testing.T) {
	in := Instance{
		Namespace: "team-a", ImageRegistry: "mirror/hub.io", StorageClass: "gp3",
		NodeSelector: map[string]string{"pool": "data"},
		Tolerations:  []corev1.Toleration{{Key: "data", Operator: corev1.TolerationOpExists}},
	}
	s := s3TestFile().S3
	for _, o := range seaweedObjects(in, s, []byte("{}"), nil) {
		m, ok := o.(metav1.Object)
		if !ok {
			t.Fatalf("unexpected %T", o)
		}
		if m.GetNamespace() != "team-a" || !slices.Contains(serviceComponents, m.GetLabels()[componentLabel]) {
			t.Errorf("%T %s/%s labels %v: uninstall would leave it", o, m.GetNamespace(), m.GetName(), m.GetLabels())
		}
		switch x := o.(type) {
		case *corev1.Secret:
			if _, ok := x.Data[s3IAMFile]; ok || string(x.Data[s3IdentitiesFile]) != "{}" {
				t.Errorf("config %v", x.Data)
			}
		case *corev1.PersistentVolumeClaim:
			if x.Spec.StorageClassName == nil || *x.Spec.StorageClassName != "gp3" {
				t.Errorf("storageClassName %v", x.Spec.StorageClassName)
			}
		case *corev1.Service:
			if x.Spec.Type != "" || x.Spec.LoadBalancerClass != nil || x.Spec.Ports[0].Port != 9000 {
				t.Errorf("service %+v", x.Spec)
			}
		case *appsv1.Deployment:
			p := x.Spec.Template.Spec
			if p.Containers[0].Image != "mirror/hub.io/"+SeaweedFSImage || p.NodeSelector["pool"] != "data" ||
				len(p.Tolerations) != 1 {
				t.Errorf("pod %s %v %v", p.Containers[0].Image, p.NodeSelector, p.Tolerations)
			}
			if a := strings.Join(p.Containers[0].Args, " "); strings.Contains(a, "iam.config") ||
				!strings.Contains(a, "-s3.config=/etc/seaweedfs/s3.json") {
				t.Errorf("args %s", a)
			}
		}
	}
	for _, o := range seaweedObjects(DefaultInstance(), s, []byte("{}"), []byte("{}")) {
		switch x := o.(type) {
		case *corev1.Secret:
			if string(x.Data[s3IAMFile]) != "{}" {
				t.Errorf("a kind-aws cluster's config %v", x.Data)
			}
		case *corev1.PersistentVolumeClaim:
			if x.Spec.StorageClassName != nil {
				t.Errorf("a kind-aws cluster's storageClassName %q, want none", *x.Spec.StorageClassName)
			}
		case *corev1.Service:
			if x.Spec.Type != corev1.ServiceTypeLoadBalancer || x.Spec.LoadBalancerClass == nil ||
				*x.Spec.LoadBalancerClass != config.OwnClass {
				t.Errorf("a kind-aws cluster's service %+v", x.Spec)
			}
		}
	}
}

// s3 sync and s3 env read what install left: its admin's keys (the same a
// second install keeps), the Service's port and the file's region.
func TestInstanceS3ReadsWhatInstallLeft(t *testing.T) {
	f, in := s3TestFile(), Instance{Namespace: "team-a"}
	admin := podidentity.Keys{AccessKeyID: "ADMIN", SecretAccessKey: "x"}
	ids, err := instanceIdentities(f, admin, iamKeys{"app/api": {AccessKeyID: "AKIAAPI", SecretAccessKey: "sa"}})
	if err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset(append(seaweedObjects(in, f.S3, ids, nil), stateObject(in, f, false, nil))...)
	c := &kube.Client{CS: cs}

	s, err := InstanceS3(t.Context(), c, "team-a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Admin != admin || s.Region != "eu-west-1" || s.Port != 9000 || s.Namespace != "team-a" {
		t.Errorf("access %+v ", s)
	}
	if got, gerr := instanceS3Endpoint(t.Context(), c, "team-a"); gerr != nil ||
		got != "http://s3.team-a.svc.cluster.local:9000" {
		t.Errorf("endpoint %q, %v", got, gerr)
	}

	if _, err := InstanceS3(t.Context(), c, "team-b"); err == nil || !strings.Contains(err.Error(), "no S3 stand-in") {
		t.Errorf("an instance without S3: %v", err)
	}
	if _, err := InstanceS3(t.Context(), c, Namespace); err == nil || !strings.Contains(err.Error(), "own instance") {
		t.Errorf("a kind-aws cluster's: %v", err)
	}
	cs = fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: s3ConfigSecret, Namespace: "team-a"},
		Data:       map[string][]byte{s3IdentitiesFile: []byte("not json")},
	})
	// New keys here would lock out whatever holds the old.
	if _, _, err := instanceS3Admin(t.Context(), &kube.Client{CS: cs}, "team-a"); err == nil {
		t.Error("an unreadable admin key was taken for none")
	}
}

// The state names the buckets and region only for an instance with S3.
func TestStateRecordsTheBuckets(t *testing.T) {
	f, in := s3TestFile(), Instance{Namespace: "team-a"}
	d := stateObject(in, f, true, nil).Data
	if d[stateBuckets] != "logs\ndata" || d[stateRegion] != "eu-west-1" {
		t.Errorf("state %v", d)
	}
	f.S3 = nil
	if d := stateObject(in, f, true, nil).Data; len(d) != 2 {
		t.Errorf("state without S3 %v", d)
	}
}

// A forward goes to a pod that serves: not one starting, nor the one a
// re-install is replacing.
func TestPodReady(t *testing.T) {
	ready := corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
		{Type: corev1.PodReady, Status: corev1.ConditionTrue},
	}}}
	if !podReady(ready) {
		t.Error("a ready pod is not")
	}
	now := metav1.Now()
	leaving := ready
	leaving.DeletionTimestamp = &now
	if podReady(leaving) || podReady(corev1.Pod{}) {
		t.Error("a pod leaving or starting counts as ready")
	}
}
