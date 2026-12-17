// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// A session SeaweedFS 4.57's own STS minted (`aws sts assume-role` against
// its S3 port, kind-aws#63), with the throwaway key its IAM config was given:
// the access key and secret are what SeaweedFS returned for session id sid.
// The S3 stand-in derives a session's credentials this way, so the agent
// must too; a change on either side fails here.
const (
	seaweedKey    = "FbO6EmRZsRx1c067u9IrS0+xppRKVa6GUgzc5yRkKCQ=" // gitleaks:allow (test vector)
	seaweedSID    = "d799e0bafacd3d8a2cd140d24306817a"
	seaweedAK     = "ASIA6adf56c717bf6d10"                         // gitleaks:allow (test vector)
	seaweedSecret = "VBfEd469l2q7z+GmWCs3QdxPikADf8R9p1iLHfh+o1Y=" // gitleaks:allow (test vector)
)

func TestSessionCredentialsAreSeaweedFSs(t *testing.T) {
	key, err := base64.StdEncoding.DecodeString(seaweedKey)
	if err != nil {
		t.Fatal(err)
	}
	ak, secret := sessionCredentials(key, seaweedSID)
	if ak != seaweedAK || secret != seaweedSecret {
		t.Errorf("credentials %s / %s, want SeaweedFS's %s / %s", ak, secret, seaweedAK, seaweedSecret)
	}
}

func sessionConfig() *Config {
	return &Config{
		ClusterName: "dev", SessionKey: seaweedKey,
		Associations: []Association{{
			ID: "a-00000000000000001", Namespace: "app", ServiceAccount: "api",
			RoleARN: "arn:aws:iam::111122223333:role/team/api",
		}},
	}
}

// claimsOf checks the token's signature with the config's key and returns its
// claims.
func claimsOf(t *testing.T, cfg *Config, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q is not a JWT", token)
	}
	key, err := base64.StdEncoding.DecodeString(cfg.SessionKey)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) != parts[2] {
		t.Fatal("the token is not signed with the session key")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

var sessionNameRE = regexp.MustCompile(
	`^eks-dev-(web-[12])-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
)

// Two pods of one association get two credentials: their own keys, secrets,
// session names and tokens, each expiring, each derivable by the verifiers.
func TestSessionsArePerPod(t *testing.T) {
	cfg := sessionConfig()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a := &cfg.Associations[0]
	c1, err := cfg.Session(a, "web-1", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := cfg.Session(a, "web-2", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if c1.AccessKeyID == c2.AccessKeyID || c1.SecretAccessKey == c2.SecretAccessKey || c1.Token == c2.Token {
		t.Fatal("two pods share credentials")
	}
	key, _ := base64.StdEncoding.DecodeString(cfg.SessionKey) //nolint:errcheck // a constant
	for i, c := range []Credentials{c1, c2} {
		claims := claimsOf(t, cfg, c.Token)
		name, _ := claims["snam"].(string)
		if m := sessionNameRE.FindStringSubmatch(name); m == nil || m[1] != []string{"web-1", "web-2"}[i] {
			t.Errorf("session name %q", name)
		}
		sid, _ := claims["sid"].(string)
		ak, secret := sessionCredentials(key, sid)
		if c.AccessKeyID != ak || c.SecretAccessKey != secret || !strings.HasPrefix(ak, "ASIA") {
			t.Errorf("credentials are not the session id's: %s", c.AccessKeyID)
		}
		want := map[string]any{
			"iss": SessionIssuer, "role": a.RoleARN, "svc": "app.api", "typ": "session",
			"principal": "arn:aws:sts::111122223333:assumed-role/api/" + name,
			"exp":       float64(now.Add(time.Hour).Unix()),
		}
		for k, v := range want {
			if claims[k] != v {
				t.Errorf("claim %s = %v, want %v", k, claims[k], v)
			}
		}
		if pol, _ := claims["pol"].([]any); len(pol) != 1 || pol[0] != BasePolicy {
			t.Errorf("pol = %v", claims["pol"])
		}
		if spol, _ := claims["spol"].(string); spol == "" {
			t.Error("a session without a session policy is granted all of BasePolicy")
		}
		if c.Expiration != "2026-12-17T13:00:00Z" || c.AccountID != "111122223333" {
			t.Errorf("expiration %s account %s", c.Expiration, c.AccountID)
		}
	}
}

func TestSessionNameKeepsItsEnds(t *testing.T) {
	uuid := "1b4e28ba-2fa1-41d2-883f-0016d3cca427"
	if got := SessionName("dev", "web-1", uuid); got != "eks-dev-web-1-"+uuid {
		t.Errorf("SessionName = %q", got)
	}
	long := SessionName(strings.Repeat("c", 40), strings.Repeat("p", 40), uuid)
	if len(long) != 64 || !strings.HasPrefix(long, "eks-ccc") || !strings.HasSuffix(long, "-"+uuid) {
		t.Errorf("long SessionName = %q (%d)", long, len(long))
	}
}

func TestSessionNeedsAKey(t *testing.T) {
	cfg := sessionConfig()
	cfg.SessionKey = ""
	if _, err := cfg.Session(&cfg.Associations[0], "p", time.Now(), time.Hour); err == nil {
		t.Error("minted without a session key")
	}
}

// The agent mints per pod: the pod is the TokenReview's bound pod name.
func TestAgentIssuesEachPodItsOwnCredentials(t *testing.T) {
	cfg := sessionConfig()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset()
	cs.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		create, ok := a.(k8stesting.CreateAction)
		if !ok {
			return false, nil, nil
		}
		tr, ok := create.GetObject().(*authnv1.TokenReview)
		if !ok {
			return false, nil, nil
		}
		tr.Status = authnv1.TokenReviewStatus{Authenticated: true, User: authnv1.UserInfo{
			Username: "system:serviceaccount:app:api",
			Extra:    map[string]authnv1.ExtraValue{podNameExtra: {tr.Spec.Token}},
		}}
		return true, tr, nil
	})
	agent := &Agent{Log: log.New(io.Discard, "", 0), CS: cs, Config: FileConfig(path), Lifetime: time.Minute}
	srv := httptest.NewServer(agent)
	defer srv.Close()
	names := map[string]string{}
	for _, pod := range []string{"web-1", "web-2"} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/v1/credentials", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", pod) // the reactor reads the token as the pod
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var c Credentials
		err = json.NewDecoder(resp.Body).Decode(&c)
		_ = resp.Body.Close() //nolint:errcheck // read in full
		if err != nil {
			t.Fatal(err)
		}
		name, _ := claimsOf(t, cfg, c.Token)["snam"].(string)
		if !strings.HasPrefix(name, "eks-dev-"+pod+"-") {
			t.Errorf("%s: session %q", pod, name)
		}
		names[c.AccessKeyID] = name
		exp, err := time.Parse(time.RFC3339, c.Expiration)
		if err != nil || time.Until(exp) > time.Minute+time.Second {
			t.Errorf("%s: expiration %s, want the agent's one minute", pod, c.Expiration)
		}
	}
	if len(names) != 2 {
		t.Errorf("two pods got %d access keys", len(names))
	}
}
