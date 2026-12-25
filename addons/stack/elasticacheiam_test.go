// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/kindstack-io/kind-aws/addons/config"
)

const cacheUserARNPrefix = "arn:aws:elasticache:us-east-1:111122223333:user:"

func cacheIAMTestFile() (*config.File, config.ElastiCache) {
	e := testCache()
	e.IAMUsers = []config.CacheUser{{UserID: "app-user"}, {UserID: "batch", AccessString: "on ~batch:* +@read"}}
	f := &config.File{
		Region: "us-east-1", ElastiCache: []config.ElastiCache{e},
		PodIdentity: []config.Association{
			{
				Namespace: "app", ServiceAccount: "api", RoleARN: "arn:aws:iam::111122223333:role/api",
				ElastiCache: &config.ElastiCacheAccess{Connect: []string{
					"arn:aws:elasticache:us-east-1:111122223333:replicationgroup:my-redis",
					cacheUserARNPrefix + "app-user",
				}},
			},
			{Namespace: "app", ServiceAccount: "s3-only", RoleARN: "arn:aws:iam::111122223333:role/s3"},
		},
	}
	return f, e
}

func cacheIAMDeployments(t *testing.T, f *config.File, e config.ElastiCache) map[string]*appsv1.Deployment {
	t.Helper()
	objs := elasticacheObjects(DefaultInstance(), e)
	withCacheIAM(DefaultInstance(), f, e, testSessionKey, objs)
	deps := map[string]*appsv1.Deployment{}
	for _, o := range objs {
		if d, ok := o.(*appsv1.Deployment); ok {
			deps[d.Name] = d
		}
	}
	return deps
}

func containerNamed(pod corev1.PodSpec, name string) *corev1.Container {
	for i := range pod.Containers {
		if pod.Containers[i].Name == name {
			return &pod.Containers[i]
		}
	}
	return nil
}

// With IAM users, every node's server moves to loopback in plaintext with
// each IAM user on the proxy's password, and localiam's proxy takes the
// group's port and its TLS, naming the IAM users and the group the tokens
// are signed for.
func TestAnIAMGroupIsFrontedByLocalIAM(t *testing.T) {
	t.Parallel()
	f, e := cacheIAMTestFile()
	deps := cacheIAMDeployments(t, f, e)
	if len(deps) != 2 {
		t.Fatalf("%d deployments, want the primary's and the replicas'", len(deps))
	}
	for name, d := range deps {
		pod := d.Spec.Template.Spec
		srv := pod.Containers[0]
		args := strings.Join(srv.Args, " ")
		for _, want := range []string{
			"--bind 127.0.0.1 --port 6380",
			"--user app-user on ~* +@all >$(" + cacheProxyPassEnv + ") --user",
			"--user batch on ~batch:* +@read >$(" + cacheProxyPassEnv + ")",
			"--tls-replication yes", "--requirepass $(AUTH_TOKEN)",
		} {
			if !strings.Contains(args, want) {
				t.Errorf("%s: server args lack %q: %s", name, want, args)
			}
		}
		if strings.Contains(args, "--tls-port") || len(srv.Ports) != 0 {
			t.Errorf("%s: the server still serves the group's port: %s", name, args)
		}
		if !strings.Contains(strings.Join(srv.ReadinessProbe.Exec.Command, " "), "-p 6380 ") ||
			strings.Contains(strings.Join(srv.ReadinessProbe.Exec.Command, " "), "--tls") {
			t.Errorf("%s: probe %q does not ask the server on loopback", name, srv.ReadinessProbe.Exec.Command)
		}
		proxy := containerNamed(pod, "localiam-proxy")
		if proxy == nil || containerNamed(pod, "localiam-server") == nil {
			t.Fatalf("%s: containers %v", name, pod.Containers)
		}
		pargs := strings.Join(proxy.Args, " ")
		for _, want := range []string{
			"-redis-listen=:6380", "-redis-backend=127.0.0.1:6380", "-redis-replication-group=my-redis",
			"-redis-iam-users=app-user,batch", "-redis-tls-cert=/tls/tls.crt",
		} {
			if !strings.Contains(pargs, want) {
				t.Errorf("%s: proxy args lack %q: %s", name, want, pargs)
			}
		}
		if len(proxy.Env) != 1 || proxy.Env[0].ValueFrom.SecretKeyRef.Name != cacheProxySecret(e) {
			t.Errorf("%s: the proxy's password is not from its Secret: %+v", name, proxy.Env)
		}
	}
}

// The association that grants connect gets elastiCacheUsers; one that
// grants nothing here is refused.
func TestCacheGrantsAreLocalIAMSpecs(t *testing.T) {
	t.Parallel()
	f, e := cacheIAMTestFile()
	objs, err := cacheIAMSecrets(DefaultInstance(), f, e, nil, testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	specs := objs[1].(*corev1.Secret).Data //nolint:forcetypeassert // cacheIAMSecrets' order
	got := map[string]map[string]any{}
	for k, v := range specs {
		var s struct {
			PodIdentity struct {
				Permissions map[string]any `json:"permissions"`
			} `json:"podIdentity"`
		}
		if err := json.Unmarshal(v, &s); err != nil {
			t.Fatal(err)
		}
		got[k] = s.PodIdentity.Permissions
	}
	api := got["app.api.yaml"]
	if api["elastiCache"] != true || !reflect.DeepEqual(api["elastiCacheUsers"], []any{"app-user"}) {
		t.Errorf("app.api: %v", api)
	}
	if s3 := got["app.s3-only.yaml"]; s3["elastiCache"] != false || s3["elastiCacheUsers"] != nil {
		t.Errorf("app.s3-only: %v", s3)
	}
}

// An association change changes only the Secrets, never a pod template, so
// it restarts nothing.
func TestACacheGrantChangeRestartsNothing(t *testing.T) {
	t.Parallel()
	f, e := cacheIAMTestFile()
	before := cacheIAMDeployments(t, f, e)
	f.PodIdentity[0].ElastiCache.Connect = append(f.PodIdentity[0].ElastiCache.Connect, cacheUserARNPrefix+"batch")
	f.PodIdentity = f.PodIdentity[:1]
	after := cacheIAMDeployments(t, f, e)
	for n := range before {
		if !reflect.DeepEqual(before[n].Spec.Template, after[n].Spec.Template) {
			t.Errorf("%s: the pod template changed with the grants", n)
		}
	}
}

// A group's localiam is one of the holders an association change waits for.
func TestAnIAMGroupsLocalIAMIsWaitedFor(t *testing.T) {
	t.Parallel()
	f, e := cacheIAMTestFile()
	if !slices.ContainsFunc(localiamHolders(f), func(h localiamHolder) bool {
		_, ok := h.secrets[cacheLocaliamName(e)+"-specs"]
		return ok && strings.Contains(h.selector, "my-redis")
	}) {
		t.Error("the group's localiam is not a holder")
	}
}

// Each word of a user's rule is an argument of its own: the server reads an
// argument with a space in it as one word, which as the first is the user's
// name ("Spaces not allowed in ACL usernames", found on a real cluster).
func TestCacheIAMUserRulesAreSeparateArguments(t *testing.T) {
	t.Parallel()
	_, e := cacheIAMTestFile()
	for _, a := range cacheIAMUserArgs(e) {
		if strings.Contains(a, " ") {
			t.Errorf("argument %q has a space", a)
		}
	}
}
