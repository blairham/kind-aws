// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/podidentity"
)

func equalJSON(t *testing.T, a, b any) bool {
	t.Helper()
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(ja) == string(jb)
}

// associationObjects are every object applyAssociations applies for f, built
// from the pod-identity Secret c holds: the RDS instances with their
// localiam, SeaweedFS, the webhook and the agent, and the STS stand-in.
func associationObjects(
	t *testing.T, c *kube.Client, f *config.File, runtime []config.Association,
) (*podidentity.Config, []runtimeObject) {
	t.Helper()
	cfg, err := sharedConfig(context.Background(), c, f, runtime)
	if err != nil {
		t.Fatal(err)
	}
	var objs []runtimeObject
	for _, r := range f.RDS {
		o, werr := withLocalIAM(DefaultInstance(), f, r, podIdentityKeys(cfg), cfg.SessionKey,
			rdsObjects(DefaultInstance(), r))
		if werr != nil {
			t.Fatal(werr)
		}
		objs = append(objs, o...)
	}
	s3objs, err := s3Objects(f, cfg)
	if err != nil {
		t.Fatal(err)
	}
	objs = append(objs, s3objs...)
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	objs = append(objs, podIdentityObjects(Options{Image: "kind-aws:dev", ImageID: "sha256:1"}, cfgJSON,
		map[string][]byte{"tls.crt": []byte("c")})...)
	sts, err := stsObjects(DefaultInstance(), stsPrincipals(f, cfg), cfg.SessionKey)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, append(objs, sts...)
}

// podTemplates are the objects' pod templates, by kind and name.
func podTemplates(objs []runtimeObject) map[string]corev1.PodTemplateSpec {
	out := map[string]corev1.PodTemplateSpec{}
	for _, o := range objs {
		switch v := o.(type) {
		case *appsv1.Deployment:
			out["Deployment/"+v.Name] = v.Spec.Template
		case *appsv1.DaemonSet:
			out["DaemonSet/"+v.Name] = v.Spec.Template
		case *appsv1.StatefulSet:
			out["StatefulSet/"+v.Name] = v.Spec.Template
		}
	}
	return out
}

// kind-aws#61: creating an association changes Secrets and nothing else. No
// pod template that reads associations (the webhook, the agent, SeaweedFS,
// the STS stand-in, an IAM RDS instance with its localiam) changes, so no pod
// restarts; each takes the change up live.
func TestAnAssociationChangeRestartsNothing(t *testing.T) {
	f, _ := iamTestFile()
	f.Name = "dev"
	f.S3 = &config.S3{Buckets: []string{"data"}, Port: 8333, Storage: "1Gi"}
	cs := fake.NewClientset()
	c := &kube.Client{CS: cs}
	before, objsBefore := associationObjects(t, c, f, nil)
	if _, err := cs.CoreV1().Secrets(Namespace).Create(context.Background(), podIdentitySecret(t, before),
		metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	added := config.Association{
		Namespace: "app", ServiceAccount: "new", RoleARN: role("new"),
		S3: &config.S3Access{Write: []string{"data"}},
		RDS: &config.RDSAccess{Connect: []string{
			"arn:aws:rds-db:us-east-1:111122223333:dbuser:" + iamResource + "/new_user",
		}},
	}
	after, objsAfter := associationObjects(t, c, withRuntime(f, []config.Association{added}), []config.Association{added})
	if len(after.Associations) != len(before.Associations)+1 {
		t.Fatalf("associations %d -> %d: the change is not in the input", len(before.Associations),
			len(after.Associations))
	}

	tb, ta := podTemplates(objsBefore), podTemplates(objsAfter)
	for _, want := range []string{
		"Deployment/" + webhookName, "DaemonSet/" + agentName, "Deployment/" + s3Name, "Deployment/" + stsName,
		"StatefulSet/" + f.RDS[0].ServiceName(),
	} {
		if _, ok := tb[want]; !ok {
			t.Fatalf("no %s among %v", want, keys(tb))
		}
	}
	for k, b := range tb {
		if !equalJSON(t, b, ta[k]) {
			t.Errorf("%s: the pod template changed with an association: its pods would restart", k)
		}
	}
	// The change is in the Secrets the pods read.
	changed := map[string]bool{}
	secrets := func(objs []runtimeObject) map[string]*corev1.Secret {
		out := map[string]*corev1.Secret{}
		for _, o := range objs {
			if s, ok := o.(*corev1.Secret); ok {
				out[s.Name] = s
			}
		}
		return out
	}
	sb, sa := secrets(objsBefore), secrets(objsAfter)
	for n, s := range sb {
		if !equalJSON(t, s.Data, sa[n].Data) {
			changed[n] = true
		}
	}
	for _, n := range []string{
		PodIdentitySecret, stsName, f.RDS[0].ServiceName() + "-localiam", f.RDS[0].ServiceName() + "-localiam-specs",
	} {
		if !changed[n] {
			t.Errorf("Secret %s did not change: the association never reaches its readers", n)
		}
	}
	if changed[s3ConfigSecret] {
		t.Error("SeaweedFS's config changed with an association")
	}
}

func keys(m map[string]corev1.PodTemplateSpec) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// What a change waits for is localiam reporting the files it was pointed at:
// each file waitLocalIAM expects must be one the container's flags name (the
// principals file, the session key, or a spec in the specs directory), or the
// wait could never be satisfied, or be satisfied by files localiam never read.
func TestLocalIAMHoldersExpectTheFilesLocalIAMReads(t *testing.T) {
	f, r := iamTestFile()
	cfg := &podidentity.Config{SessionKey: testSessionKey}
	objs, err := withLocalIAM(DefaultInstance(), f, r, iamTestKeys(), testSessionKey, rdsObjects(DefaultInstance(), r))
	if err != nil {
		t.Fatal(err)
	}
	sts, err := stsObjects(DefaultInstance(), stsPrincipals(f, cfg), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	objs = append(objs, sts...)
	secrets := map[string]*corev1.Secret{}
	args := map[string][]string{}
	for _, o := range objs {
		switch v := o.(type) {
		case *corev1.Secret:
			secrets[v.Name] = v
		case *appsv1.Deployment:
			args[v.Name] = v.Spec.Template.Spec.Containers[0].Args
		case *appsv1.StatefulSet:
			for _, ct := range v.Spec.Template.Spec.Containers {
				if ct.Name == "localiam-server" {
					args[v.Name] = ct.Args
				}
			}
		}
	}
	holders := localiamHolders(f)
	if len(holders) != 2 {
		t.Fatalf("holders %+v: want the STS stand-in and the IAM instance", holders)
	}
	for i, h := range holders {
		owner := []string{stsName, r.ServiceName()}[i]
		flag := map[string]string{}
		for _, a := range args[owner] {
			if k, v, ok := strings.Cut(a, "="); ok {
				flag[k] = v
			}
		}
		if !slices.Contains(args[owner], localiamReload) {
			t.Errorf("%s: localiam does not reload: %v", owner, args[owner])
		}
		n := 0
		for name, dir := range h.secrets {
			s, ok := secrets[name]
			if !ok {
				t.Fatalf("%s: holder names Secret %s, which is not applied", owner, name)
			}
			for k := range s.Data {
				p := path.Join(dir, k)
				n++
				if p != flag["-principals"] && p != flag["-session-key-file"] && path.Dir(p) != flag["-specs"] {
					t.Errorf("%s: expects %s, which localiam's flags %v do not read", owner, p, flag)
				}
			}
		}
		if n == 0 {
			t.Errorf("%s: expects no file", owner)
		}
	}
}

// The webhook and the agent can read their config Secret, and only it.
func TestWebhookAndAgentReadTheirConfigSecret(t *testing.T) {
	objs := podIdentityObjects(Options{Image: "i"}, []byte("{}"), map[string][]byte{})
	var found bool
	for _, o := range objs {
		if r, ok := o.(interface{ GetName() string }); ok && r.GetName() == configReader {
			found = true
		}
	}
	if !found {
		t.Error("no Role lets the webhook and the agent read the config Secret")
	}
	for _, tmpl := range podTemplates(objs) {
		for _, v := range tmpl.Spec.Volumes {
			if v.Secret != nil && v.Secret.SecretName == PodIdentitySecret {
				t.Error("the config is mounted: its readers would wait on kubelet syncs")
			}
		}
	}
}

// A roll of the webhook (a new image) never leaves it unanswered: two
// replicas, a new one ready before an old one goes, a PDB, and a drain on
// termination (kind-aws#64).
func TestWebhookStaysAvailableThroughARoll(t *testing.T) {
	d := webhookDeployment(Options{Image: "i"})
	ru := d.Spec.Strategy.RollingUpdate
	if *d.Spec.Replicas < 2 || ru == nil || ru.MaxUnavailable.IntValue() != 0 {
		t.Errorf("replicas %d, strategy %+v", *d.Spec.Replicas, d.Spec.Strategy)
	}
	pre := d.Spec.Template.Spec.Containers[0].Lifecycle
	if pre == nil || pre.PreStop == nil || pre.PreStop.Sleep == nil || pre.PreStop.Sleep.Seconds <= 0 {
		t.Error("no preStop drain")
	}
	if pdb := webhookPDB(); pdb.Spec.MinAvailable == nil || pdb.Spec.MinAvailable.IntValue() < 1 {
		t.Error("no PodDisruptionBudget")
	}
}
