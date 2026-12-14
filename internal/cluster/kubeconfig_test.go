// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"os"
	"path/filepath"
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
	name, err := exportContext([]byte(kindKubeconfig), dest)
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
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dest), ".kind-compose-kubeconfig-*")); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

func TestExportIntoNoKubeconfig(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "kube", "config")
	if _, err := exportContext([]byte(kindKubeconfig), dest); err != nil {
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
	if _, err = exportContext(raw, dest); err != nil {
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
