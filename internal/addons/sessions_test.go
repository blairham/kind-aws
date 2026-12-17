// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/kube"
	"github.com/blairham/kind-aws/internal/podidentity"
)

// testSessionKey is base64 of 32 test bytes, not a real key.
const testSessionKey = "a2luZC1hd3MtdGVzdC1zZXNzaW9uLWtleS0zMmJ5dGVz" // gitleaks:allow

var sessionFlags = []string{
	"-session-key-file=/etc/localiam/session.key", "-session-issuer=" + podidentity.SessionIssuer,
}

// The session key is made on the first install and kept by every later one:
// a new key would invalidate every credential pods hold.
func TestSharedConfigKeepsTheSessionKey(t *testing.T) {
	f := &config.File{Name: "dev", Region: "us-east-1"}
	first, err := sharedConfig(context.Background(), &kube.Client{CS: fake.NewClientset()}, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.SessionKey) < 44 || first.ClusterName != "dev" {
		t.Fatalf("first install: key %q cluster %q", first.SessionKey, first.ClusterName)
	}
	c := &kube.Client{CS: fake.NewClientset(podIdentitySecret(t, first))}
	again, err := sharedConfig(context.Background(), c, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.SessionKey != first.SessionKey {
		t.Error("a re-install made a new session key")
	}
}

// SeaweedFS verifies the agent's sessions with the cluster's key, and each
// association's S3 grants are the policy its sessions name; read-only grants
// no write, and an association without S3 grants has no policy (deny).
func TestS3IAMConfigGrantsEachAssociationsBuckets(t *testing.T) {
	f := &config.File{Name: "dev", S3: &config.S3{Buckets: []string{"logs", "data"}}, PodIdentity: []config.Association{
		{Namespace: "app", ServiceAccount: "reader", RoleARN: role("r"), S3: &config.S3Access{Read: []string{"logs"}}},
		{Namespace: "app", ServiceAccount: "writer", RoleARN: role("w"), S3: &config.S3Access{Write: []string{"data"}}},
		{Namespace: "app", ServiceAccount: "none", RoleARN: role("n")},
	}}
	cfg := &podidentity.Config{SessionKey: testSessionKey, Associations: []podidentity.Association{
		{ID: "a-reader", Namespace: "app", ServiceAccount: "reader"},
		{ID: "a-writer", Namespace: "app", ServiceAccount: "writer"},
		{ID: "a-none", Namespace: "app", ServiceAccount: "none"},
	}}
	b, err := s3IAMConfig(f, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		STS struct {
			Issuer     string `json:"issuer"`
			SigningKey string `json:"signingKey"`
		} `json:"sts"`
		Policy struct {
			DefaultEffect string `json:"defaultEffect"`
		} `json:"policy"`
		Policies []struct {
			Name     string `json:"name"`
			Document struct {
				Statement []seaweedStatement `json:"Statement"`
			} `json:"document"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.STS.Issuer != podidentity.SessionIssuer || got.STS.SigningKey != testSessionKey ||
		got.Policy.DefaultEffect != "Deny" {
		t.Errorf("sts %+v policy %+v", got.STS, got.Policy)
	}
	actions := map[string][]string{}
	resources := map[string][]string{}
	for _, p := range got.Policies {
		for _, s := range p.Document.Statement {
			actions[p.Name] = append(actions[p.Name], s.Action...)
			resources[p.Name] = append(resources[p.Name], s.Resource...)
		}
	}
	if len(got.Policies) != 2 || actions["kind-aws-a-none"] != nil {
		t.Errorf("policies %+v: one per association with S3 grants", got.Policies)
	}
	if r := actions["kind-aws-a-reader"]; slices.Contains(r, "s3:PutObject*") || !slices.Contains(r, "s3:GetObject*") {
		t.Errorf("reader actions %v", r)
	}
	if !slices.Equal(resources["kind-aws-a-reader"], []string{"arn:aws:s3:::logs", "arn:aws:s3:::logs/*"}) {
		t.Errorf("reader resources %v", resources["kind-aws-a-reader"])
	}
	if w := actions["kind-aws-a-writer"]; !slices.Contains(w, "s3:PutObject*") || !slices.Contains(w, "s3:GetObject*") {
		t.Errorf("writer actions %v", w)
	}
	if slices.Contains(resources["kind-aws-a-writer"], "arn:aws:s3:::logs/*") {
		t.Errorf("writer reaches another bucket: %v", resources["kind-aws-a-writer"])
	}
}

// The S3 stand-in runs with the IAM config, and rolls when it changes (a new
// association's policy).
func TestS3RunsWithTheIAMConfig(t *testing.T) {
	d := s3Deployment(map[string]string{}, map[string]string{}, "h")
	if !slices.Contains(d.Spec.Template.Spec.Containers[0].Args, "-s3.iam.config=/etc/seaweedfs/iam.json") {
		t.Errorf("args %v", d.Spec.Template.Spec.Containers[0].Args)
	}
}

// The STS stand-in and RDS IAM's localiam verify sessions with the key, which
// rolls them when it changes; a services instance (no key) is unchanged.
func TestLocalIAMVerifiesSessions(t *testing.T) {
	f, cfg := stsTestConfig()
	with, err := stsObjects(DefaultInstance(), stsPrincipals(f, cfg), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	without, err := stsObjects(DefaultInstance(), stsPrincipals(f, cfg), "")
	if err != nil {
		t.Fatal(err)
	}
	d, s := stsDeployment(t, with)
	d0, s0 := stsDeployment(t, without)
	args := d.Spec.Template.Spec.Containers[0].Args
	if !slices.Contains(args, sessionFlags[0]) || !slices.Contains(args, sessionFlags[1]) ||
		string(s.Data[sessionKeyFile]) != testSessionKey {
		t.Errorf("sts args %v, key %q", args, s.Data[sessionKeyFile])
	}
	if slices.Contains(d0.Spec.Template.Spec.Containers[0].Args, sessionFlags[0]) || s0.Data[sessionKeyFile] != nil {
		t.Error("without a key the stand-in still verifies sessions")
	}
	if d.Spec.Template.Annotations[stsHashKey] == d0.Spec.Template.Annotations[stsHashKey] {
		t.Error("the session key does not roll the stand-in")
	}

	fr, r := iamTestFile()
	objs, err := withLocalIAM(DefaultInstance(), fr, r, iamTestKeys(), testSessionKey, rdsObjects(DefaultInstance(), r))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objs {
		switch v := o.(type) {
		case *appsv1.StatefulSet:
			for _, c := range v.Spec.Template.Spec.Containers {
				if c.Name == "localiam-server" && !slices.Contains(c.Args, sessionFlags[0]) {
					t.Errorf("localiam-server args %v", c.Args)
				}
			}
		case *corev1.Secret:
			if v.Name == r.ServiceName()+"-localiam" && string(v.Data[sessionKeyFile]) != testSessionKey {
				t.Errorf("localiam Secret has no session key")
			}
		}
	}
}
