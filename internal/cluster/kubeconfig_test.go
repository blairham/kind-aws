// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

const kindKubeconfig = `apiVersion: v1
kind: Config
clusters:
- cluster: {server: "https://127.0.0.1:41234"}
  name: kind-k8s
users:
- name: kind-k8s
  user: {token: kind-token}
contexts:
- context: {cluster: kind-k8s, user: kind-k8s}
  name: kind-k8s
current-context: kind-k8s
`

const userConfig = `apiVersion: v1
kind: Config
clusters:
- cluster: {server: "https://prod.example.invalid"}
  name: prod
users:
- name: prod
  user: {token: prod-token}
contexts:
- context: {cluster: prod, user: prod}
  name: prod
current-context: prod
`

func TestExportKeepsEverythingAndTheCurrentContext(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(dest, []byte(userConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	name, _, err := exportContext([]byte(kindKubeconfig), dest)
	if err != nil {
		t.Fatal(err)
	}
	got, err := clientcmd.LoadFromFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if name != "kind-k8s" || got.Contexts["kind-k8s"] == nil || got.Clusters["kind-k8s"] == nil ||
		got.AuthInfos["kind-k8s"] == nil {
		t.Fatalf("kind-k8s not exported: %+v", got.Contexts)
	}
	if got.CurrentContext != "prod" {
		t.Fatalf("current context = %q; exporting must never switch it", got.CurrentContext)
	}
	if got.Contexts["prod"] == nil || got.AuthInfos["prod"].Token != "prod-token" {
		t.Fatal("an existing context was lost or changed")
	}
	if fi, _ := os.Stat(dest); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600: it holds credentials", fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dest), ".kind-aws-kubeconfig-*")); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

func TestExportIntoNoKubeconfig(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "kube", "config")
	if _, _, err := exportContext([]byte(kindKubeconfig), dest); err != nil {
		t.Fatal(err)
	}
	got, err := clientcmd.LoadFromFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentContext != "kind-k8s" {
		t.Fatalf("with no current context to keep, the new one becomes current; got %q", got.CurrentContext)
	}
}

func TestUserKubeconfigFollowsKUBECONFIG(t *testing.T) {
	// kubectl's rule: the first file in KUBECONFIG that exists, else the last.
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	t.Setenv("KUBECONFIG", a+string(os.PathListSeparator)+b)
	if got := userKubeconfig(); got != b {
		t.Fatalf("none exist: userKubeconfig = %s, want the last, %s", got, b)
	}
	if err := os.WriteFile(a, []byte(userConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := userKubeconfig(); got != a {
		t.Fatalf("first exists: userKubeconfig = %s, want %s", got, a)
	}
}

func TestRemoveContextUndoesExport(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "config")
	keep := clientcmdapi.NewConfig()
	keep.Clusters["other"] = &clientcmdapi.Cluster{Server: "https://other"}
	keep.AuthInfos["other"] = &clientcmdapi.AuthInfo{Token: "t"}
	keep.Contexts["other"] = &clientcmdapi.Context{Cluster: "other", AuthInfo: "other"}
	keep.CurrentContext = "other"
	b, err := clientcmd.Write(*keep)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(dest, b, 0o600); err != nil {
		t.Fatal(err)
	}
	kind := clientcmdapi.NewConfig()
	kind.Clusters["kind-x"] = &clientcmdapi.Cluster{Server: "https://127.0.0.1:1"}
	kind.AuthInfos["kind-x"] = &clientcmdapi.AuthInfo{Token: "k"}
	kind.Contexts["kind-x"] = &clientcmdapi.Context{Cluster: "kind-x", AuthInfo: "kind-x"}
	kind.CurrentContext = "kind-x"
	raw, err := clientcmd.Write(*kind)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = exportContext(raw, dest); err != nil {
		t.Fatal(err)
	}
	removed, err := removeContext(dest, "kind-x")
	if err != nil || !removed {
		t.Fatalf("removeContext = %v, %v; want true, nil", removed, err)
	}
	got, err := clientcmd.LoadFromFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Contexts["kind-x"]; ok {
		t.Error("kind-x context still present")
	}
	if _, ok := got.Clusters["kind-x"]; ok {
		t.Error("kind-x cluster still present")
	}
	if got.CurrentContext != "other" || got.Contexts["other"] == nil {
		t.Errorf("other context or current context changed: current=%q", got.CurrentContext)
	}
	if again, aerr := removeContext(dest, "kind-x"); aerr != nil || again {
		t.Errorf("second removeContext = %v, %v; want false, nil", again, aerr)
	}
}

// userWithKind is userConfig with kind-k8s already merged, at an old port.
const userWithKind = `apiVersion: v1
kind: Config
clusters:
- cluster: {server: "https://prod.example.invalid"}
  name: prod
- cluster: {server: "https://127.0.0.1:1111"}
  name: kind-k8s
users:
- name: prod
  user: {token: prod-token}
- name: kind-k8s
  user: {token: kind-token}
contexts:
- context: {cluster: prod, user: prod}
  name: prod
- context: {cluster: kind-k8s, user: kind-k8s}
  name: kind-k8s
current-context: prod
`

// ensureInto points KUBECONFIG at a temporary file holding content and
// returns its path: the tests never touch the real ~/.kube/config.
func ensureInto(t *testing.T, content string) string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "config")
	t.Setenv("KUBECONFIG", dest)
	if err := os.WriteFile(dest, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := userKubeconfig(); got != dest {
		t.Fatalf("userKubeconfig = %s, want %s", got, dest)
	}
	return dest
}

// ensure runs what EnsureContext runs once the cluster answers.
func ensure(t *testing.T) string {
	t.Helper()
	var w bytes.Buffer
	if err := mergeContext(&w, []byte(kindKubeconfig), userKubeconfig()); err != nil {
		t.Fatal(err)
	}
	return w.String()
}

func load(t *testing.T, path string) *clientcmdapi.Config {
	t.Helper()
	got, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// assertProdUntouched checks the unrelated entries and the current context.
func assertProdUntouched(t *testing.T, got *clientcmdapi.Config) {
	t.Helper()
	want, err := clientcmd.Load([]byte(userConfig))
	if err != nil {
		t.Fatal(err)
	}
	if !sameEntry(got, want, "prod") {
		t.Error("the prod context, cluster or user changed")
	}
	if got.CurrentContext != "prod" {
		t.Errorf("current context = %q; it must never change", got.CurrentContext)
	}
}

func TestEnsureReaddsAMissingContext(t *testing.T) {
	dest := ensureInto(t, userConfig)
	msg := ensure(t)
	got := load(t, dest)
	if got.Contexts["kind-k8s"] == nil || got.Clusters["kind-k8s"] == nil || got.AuthInfos["kind-k8s"] == nil {
		t.Fatalf("kind-k8s was not re-added: %v", got.Contexts)
	}
	if !strings.Contains(msg, "kind-k8s") {
		t.Errorf("re-adding said %q; it must say what it changed", msg)
	}
	assertProdUntouched(t, got)
}

func TestEnsureUpdatesAStaleServer(t *testing.T) {
	dest := ensureInto(t, userWithKind)
	msg := ensure(t)
	got := load(t, dest)
	if s := got.Clusters["kind-k8s"].Server; s != "https://127.0.0.1:41234" {
		t.Errorf("server = %s; the stale port was not updated", s)
	}
	if msg == "" {
		t.Error("updating the server said nothing")
	}
	assertProdUntouched(t, got)
}

func TestEnsureIsQuietWhenNothingChanged(t *testing.T) {
	dest := ensureInto(t, userConfig)
	ensure(t)
	before, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if msg := ensure(t); msg != "" {
		t.Errorf("second ensure said %q; it must be quiet when nothing changed", msg)
	}
	after, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	fi2, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !os.SameFile(fi, fi2) {
		t.Error("the kubeconfig was rewritten although nothing changed")
	}
}

func TestEnsureLeavesAnUnsetCurrentContextUnset(t *testing.T) {
	dest := ensureInto(t, strings.Replace(userConfig, "current-context: prod", "current-context: \"\"", 1))
	ensure(t)
	if got := load(t, dest); got.CurrentContext != "" || got.Contexts["kind-k8s"] == nil {
		t.Errorf("current context = %q, kind-k8s = %v; want unset and added", got.CurrentContext,
			got.Contexts["kind-k8s"])
	}
}

// refreshInto sets up kind-aws's own kubeconfig with content and a user
// kubeconfig (KUBECONFIG) holding only prod, and returns both paths.
func refreshInto(t *testing.T, own string) (*Cluster, string, string) {
	t.Helper()
	user := ensureInto(t, userConfig)
	path := filepath.Join(t.TempDir(), "kind-aws", "k8s", "kubeconfig")
	if own != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(own), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &Cluster{kubeconfig: path}, path, user
}

// userWithKind stands for a user-supplied -kubeconfig here: prod, current,
// plus kind-k8s at a port docker no longer publishes.
func TestRefreshCorrectsAStaleServerInTheOwnKubeconfig(t *testing.T) {
	c, own, _ := refreshInto(t, userWithKind)
	var w bytes.Buffer
	if err := c.refresh(&w, []byte(kindKubeconfig), false); err != nil {
		t.Fatal(err)
	}
	got := load(t, own)
	if s := got.Clusters["kind-k8s"].Server; s != "https://127.0.0.1:41234" {
		t.Errorf("server = %s; the stale port was not corrected", s)
	}
	if !strings.Contains(w.String(), own) {
		t.Errorf("correcting it said %q; it must name the file", w.String())
	}
	assertProdUntouched(t, got)
}

func TestRefreshLeavesAnUpToDateOwnKubeconfigUnwritten(t *testing.T) {
	c, own, _ := refreshInto(t, kindKubeconfig)
	fi, err := os.Stat(own)
	if err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	if err = c.refresh(&w, []byte(kindKubeconfig), false); err != nil {
		t.Fatal(err)
	}
	if w.Len() != 0 {
		t.Errorf("refresh said %q; it must be quiet when nothing changed", w.String())
	}
	fi2, err := os.Stat(own)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(fi, fi2) || !fi.ModTime().Equal(fi2.ModTime()) {
		t.Error("the up-to-date kubeconfig was rewritten")
	}
}

func TestRefreshWritesAMissingOwnKubeconfig(t *testing.T) {
	c, own, _ := refreshInto(t, "")
	if err := c.refresh(io.Discard, []byte(kindKubeconfig), false); err != nil {
		t.Fatal(err)
	}
	if got := load(t, own); got.CurrentContext != "kind-k8s" || got.Clusters["kind-k8s"] == nil {
		t.Errorf("current context = %q; want kind-k8s, written", got.CurrentContext)
	}
}

// -no-merge-context (user unset) leaves the user's kubeconfig alone; without
// it the user's gets the context too.
func TestRefreshTouchesTheUserKubeconfigOnlyWhenAsked(t *testing.T) {
	for _, user := range []bool{false, true} {
		c, _, dest := refreshInto(t, userWithKind)
		before, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.refresh(io.Discard, []byte(kindKubeconfig), user); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		got := load(t, dest)
		if merged := got.Contexts["kind-k8s"] != nil; merged != user {
			t.Errorf("user=%v: kind-k8s in the user's kubeconfig = %v", user, merged)
		}
		if !user && !bytes.Equal(before, after) {
			t.Error("user=false: the user's kubeconfig changed")
		}
		assertProdUntouched(t, got)
	}
}
