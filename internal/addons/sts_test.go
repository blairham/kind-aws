// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// sessionShape is what STS accepts as a role session name.
var sessionShape = regexp.MustCompile(`^[\w+=,.@-]{2,64}$`)

func TestSessionNameIsEKSShaped(t *testing.T) {
	got := SessionName("dev", "api", "a-00000000000000001")
	if got != "eks-dev-api-a-00000000000000001" || !sessionShape.MatchString(got) {
		t.Errorf("SessionName = %q", got)
	}
	// Too long: the front is cut, the association id kept whole.
	long := SessionName(strings.Repeat("c", 40), strings.Repeat("s", 40), "a-00000000000000001")
	if len(long) != 64 || !strings.HasSuffix(long, "-a-00000000000000001") || !strings.HasPrefix(long, "eks-ccc") ||
		!sessionShape.MatchString(long) {
		t.Errorf("long SessionName = %q (%d)", long, len(long))
	}
}

func stsTestConfig() (*config.File, *podidentity.Config) {
	f := &config.File{Name: "dev", Region: "us-east-1"}
	cfg := &podidentity.Config{Associations: []podidentity.Association{{
		Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::111122223333:role/api", ID: "a-00000000000000001",
		Keys: podidentity.Keys{AccessKeyID: "ASIAKINDAWSAPI", SecretAccessKey: "api-secret"},
	}}}
	return f, cfg
}

// The stand-in answers for exactly the keys the agent hands out, as the role
// the association names.
func TestSTSPrincipalsAreTheAgentsKeys(t *testing.T) {
	f, cfg := stsTestConfig()
	got := stsPrincipals(f, cfg)
	want := []localiamPrincipal{{
		AccessKeyID: "ASIAKINDAWSAPI", SecretKey: "api-secret", ARN: "arn:aws:iam::111122223333:role/api",
		Service: "app.api", SessionName: "eks-dev-api-a-00000000000000001",
	}}
	if !slices.Equal(got, want) {
		t.Errorf("principals\n got %+v\nwant %+v", got, want)
	}
}

// A services instance's static keys answer as IAM users in the role's
// account, as an IAM user's keys would.
func TestInstanceSTSPrincipalsAreIAMUsers(t *testing.T) {
	f, _ := iamTestFile()
	got := instanceSTSPrincipals(f, iamTestKeys())
	if len(got) != 2 {
		t.Fatalf("principals %+v", got)
	}
	for _, p := range got {
		if !strings.HasPrefix(p.ARN, "arn:aws:iam::111122223333:user/app.") || p.SessionName != "" {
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

// The stand-in is localiam serving STS with the principals preloaded, and it
// rolls when they change, which is how a runtime association reaches it.
func TestSTSObjectsServeThePrincipals(t *testing.T) {
	f, cfg := stsTestConfig()
	objs, err := stsObjects(DefaultInstance(), stsPrincipals(f, cfg), "")
	if err != nil {
		t.Fatal(err)
	}
	d, s := stsDeployment(t, objs)
	c := d.Spec.Template.Spec.Containers[0]
	if c.Image != LocalIAMImage || c.Args[0] != "server" || !slices.Contains(c.Args, "-sts-listen=:8081") ||
		!slices.Contains(c.Args, "-principals=/etc/localiam/principals.json") {
		t.Errorf("container %s %v", c.Image, c.Args)
	}
	var ps []localiamPrincipal
	if jerr := json.Unmarshal(s.Data[principalsFile], &ps); jerr != nil || len(ps) != 1 ||
		ps[0].SessionName != "eks-dev-api-a-00000000000000001" {
		t.Errorf("principals.json %s (%v)", s.Data[principalsFile], jerr)
	}
	if d.Labels[componentLabel] != componentSTS || !slices.Contains(serviceComponents, componentSTS) {
		t.Errorf("labels %v: a services instance's uninstall would leave it", d.Labels)
	}

	cfg.Associations[0].AccessKeyID = "ASIAKINDAWSNEW"
	objs2, err := stsObjects(DefaultInstance(), stsPrincipals(f, cfg), "")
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
