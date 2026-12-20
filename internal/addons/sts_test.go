// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// A services instance's static keys answer as IAM users in the role's
// account, as an IAM user's keys would.
func TestInstanceSTSPrincipalsAreIAMUsers(t *testing.T) {
	f, _ := iamTestFile()
	got := instanceSTSPrincipals(Instance{}, f, iamTestKeys())
	if len(got) != 2 {
		t.Fatalf("principals %+v", got)
	}
	for _, p := range got {
		if !strings.HasPrefix(p.ARN, "arn:aws:iam::111122223333:user/app.") || p.AccessKeyID == "" {
			t.Errorf("principal %+v", p)
		}
	}
}

func stsDeployment(t *testing.T, objs []runtimeObject) (*appsv1.Deployment, *corev1.Secret) {
	t.Helper()
	var d *appsv1.Deployment
	var s *corev1.Secret
	for _, o := range objs {
		switch x := o.(type) {
		case *appsv1.Deployment:
			d = x
		case *corev1.Secret:
			s = x
		}
	}
	if d == nil || s == nil {
		t.Fatalf("objects %v", objs)
	}
	return d, s
}

// The stand-in is localiam serving STS with the principals preloaded, and a
// change to them, which is how a runtime association reaches it, changes only
// its Secret.
func TestSTSObjectsServeThePrincipals(t *testing.T) {
	f, _ := iamTestFile()
	objs, err := stsObjects(DefaultInstance(), servicePrincipals(f), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	d, s := stsDeployment(t, objs)
	c := d.Spec.Template.Spec.Containers[0]
	if c.Image != LocalIAMImage || c.Args[0] != "server" || !slices.Contains(c.Args, "-sts-listen=:8081") ||
		!slices.Contains(c.Args, "-principals=/etc/localiam/principals.json") {
		t.Errorf("container %s %v", c.Image, c.Args)
	}
	if got, want := string(s.Data[principalsFile]), `[{"service":"app.api"},{"service":"app.s3-only"}]`; got != want {
		t.Errorf("principals.json %s, want %s", got, want)
	}
	if d.Labels[componentLabel] != componentSTS || !slices.Contains(serviceComponents, componentSTS) {
		t.Errorf("labels %v: a services instance's uninstall would leave it", d.Labels)
	}

	f.PodIdentity = f.PodIdentity[:1]
	objs2, err := stsObjects(DefaultInstance(), servicePrincipals(f), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	d2, s2 := stsDeployment(t, objs2)
	if string(s.Data[principalsFile]) == string(s2.Data[principalsFile]) {
		t.Fatal("the changed principals are not in the Secret")
	}
	if !equalJSON(t, d.Spec.Template, d2.Spec.Template) {
		t.Error("changed principals change the pod template: the stand-in would restart; localiam reloads them")
	}
}

func TestSTSEndpointIsTheService(t *testing.T) {
	if got := STSEndpoint("kind-aws"); got != "http://sts.kind-aws.svc.cluster.local" {
		t.Errorf("STSEndpoint = %q", got)
	}
}
