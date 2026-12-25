// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/podidentity"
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

// SeaweedFS verifies the agent's sessions with the cluster's key and holds one
// policy, the base every session names; the grants are each session's own
// session policy. So its config names no association at all.
func TestS3IAMConfigHoldsNoAssociation(t *testing.T) {
	cfg := &podidentity.Config{SessionKey: testSessionKey, Associations: []podidentity.Association{
		{ID: "a-reader", Namespace: "app", ServiceAccount: "reader", S3: &config.S3Access{Read: []string{"logs"}}},
	}}
	b, err := s3IAMConfig(cfg)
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
			Name string `json:"name"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.STS.Issuer != podidentity.SessionIssuer || got.STS.SigningKey != testSessionKey ||
		got.Policy.DefaultEffect != "Deny" {
		t.Errorf("sts %+v policy %+v", got.STS, got.Policy)
	}
	if len(got.Policies) != 1 || got.Policies[0].Name != podidentity.BasePolicy {
		t.Errorf("policies %+v, want only the base policy", got.Policies)
	}
	cfg.Associations = nil
	without, err := s3IAMConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if string(without) != string(b) {
		t.Error("the IAM config changes with the associations: SeaweedFS would roll")
	}
}

// The S3 stand-in runs with the IAM config.
func TestS3RunsWithTheIAMConfig(t *testing.T) {
	d := s3Deployment(DefaultInstance(), map[string]string{}, map[string]string{}, "h", true)
	if !slices.Contains(d.Spec.Template.Spec.Containers[0].Args, "-s3.iam.config=/etc/seaweedfs/iam.json") {
		t.Errorf("args %v", d.Spec.Template.Spec.Containers[0].Args)
	}
}

// The STS stand-in and RDS IAM's localiam verify sessions with the key; a
// services instance (no key) is unchanged.
func TestLocalIAMVerifiesSessions(t *testing.T) {
	f, _ := iamTestFile()
	with, err := stsObjects(DefaultInstance(), servicePrincipals(f), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	without, err := stsObjects(DefaultInstance(), servicePrincipals(f), "")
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
