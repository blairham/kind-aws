// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"fmt"
	"os"
	"path/filepath"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// userKubeconfig is the kubeconfig kubectl itself writes to: with
// KUBECONFIG, its first file that exists, else its last; without it,
// ~/.kube/config.
func userKubeconfig() string {
	return clientcmd.NewDefaultPathOptions().GetDefaultFilename()
}

// exportContext merges the current context of raw (a kind kubeconfig) into
// the kubeconfig at dest, with its cluster and user, and returns the
// context's name.
//
// It adds that one context and replaces only entries of the same names;
// every other context stays as it was, and so does the current context,
// which is set only when dest had none. A shared cluster exists to be used
// from kubectl and k9s, so its context belongs here; switching the user's
// current context would send their next command somewhere they did not
// choose. The file is replaced through a rename, so a concurrent reader
// never sees it half-written.
func exportContext(raw []byte, dest string) (string, error) {
	in, err := clientcmd.Load(raw)
	if err != nil {
		return "", err
	}
	name := in.CurrentContext
	kctx, ok := in.Contexts[name]
	if !ok {
		return "", fmt.Errorf("kind's kubeconfig has no current context")
	}
	cur := clientcmdapi.NewConfig()
	if _, serr := os.Stat(dest); serr == nil {
		if cur, err = clientcmd.LoadFromFile(dest); err != nil {
			return "", fmt.Errorf("reading %s: %w", dest, err)
		}
	} else if !os.IsNotExist(serr) {
		return "", serr
	}
	cur.Clusters[kctx.Cluster] = in.Clusters[kctx.Cluster]
	cur.AuthInfos[kctx.AuthInfo] = in.AuthInfos[kctx.AuthInfo]
	cur.Contexts[name] = kctx
	if cur.CurrentContext == "" {
		cur.CurrentContext = name
	}
	b, err := clientcmd.Write(*cur)
	if err != nil {
		return "", err
	}
	if err := writeAtomic(dest, b); err != nil {
		return "", err
	}
	return name, nil
}

// writeAtomic replaces path with b, mode 0600, through a temporary file in
// the same directory and a rename, so a concurrent reader never sees it
// half-written.
func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".kind-aws-kubeconfig-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		if rerr := os.Remove(tmp.Name()); rerr != nil && !os.IsNotExist(rerr) {
			return fmt.Errorf("%w (and %s was left behind: %w)", err, tmp.Name(), rerr)
		}
	}
	return err
}

// removeContext deletes the context name, with its cluster and user, from
// the kubeconfig at dest, the reverse of exportContext. Other entries stay;
// the current context is cleared only if it was this one. A file without
// the context is left untouched. It reports whether it removed anything.
func removeContext(dest, name string) (bool, error) {
	cur, err := clientcmd.LoadFromFile(dest)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", dest, err)
	}
	kctx, ok := cur.Contexts[name]
	if !ok {
		return false, nil
	}
	delete(cur.Contexts, name)
	delete(cur.Clusters, kctx.Cluster)
	delete(cur.AuthInfos, kctx.AuthInfo)
	if cur.CurrentContext == name {
		cur.CurrentContext = ""
	}
	b, err := clientcmd.Write(*cur)
	if err != nil {
		return false, err
	}
	return true, writeAtomic(dest, b)
}
