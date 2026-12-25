// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/kindstack-io/kind-aws/internal/output"
)

// userKubeconfig is the kubeconfig kubectl itself writes to: with
// KUBECONFIG, its first file that exists, else its last; without it,
// ~/.kube/config.
func userKubeconfig() string {
	return clientcmd.NewDefaultPathOptions().GetDefaultFilename()
}

// exportContext merges the current context of raw (a kind kubeconfig) into
// the kubeconfig at dest, with its cluster and user, and returns the
// context's name and whether dest changed.
//
// It adds that one context and replaces only entries of the same names;
// every other context stays as it was, and so does the current context,
// which is set only when dest had no contexts at all (a user who unset
// theirs keeps it unset). A shared cluster exists to be used
// from kubectl and k9s, so its context belongs here; switching the user's
// current context would send their next command somewhere they did not
// choose. When dest already holds the same context, cluster and user, it is
// not rewritten at all, so a command that runs this every time stays quiet.
// The file is replaced through a rename, so a concurrent reader never sees
// it half-written.
func exportContext(raw []byte, dest string) (string, bool, error) {
	in, err := clientcmd.Load(raw)
	if err != nil {
		return "", false, err
	}
	name := in.CurrentContext
	kctx, ok := in.Contexts[name]
	if !ok {
		return "", false, fmt.Errorf("kind's kubeconfig has no current context")
	}
	cur := clientcmdapi.NewConfig()
	if _, serr := os.Stat(dest); serr == nil {
		if cur, err = clientcmd.LoadFromFile(dest); err != nil {
			return "", false, fmt.Errorf("reading %s: %w", dest, err)
		}
	} else if !os.IsNotExist(serr) {
		return "", false, serr
	}
	if sameEntry(cur, in, name) {
		return name, false, nil
	}
	fresh := len(cur.Contexts) == 0
	cur.Clusters[kctx.Cluster] = in.Clusters[kctx.Cluster]
	cur.AuthInfos[kctx.AuthInfo] = in.AuthInfos[kctx.AuthInfo]
	cur.Contexts[name] = kctx
	if fresh {
		cur.CurrentContext = name
	}
	b, err := clientcmd.Write(*cur)
	if err != nil {
		return "", false, err
	}
	if err := writeAtomic(dest, b); err != nil {
		return "", false, err
	}
	return name, true, nil
}

// sameEntry reports whether a and b hold the same context name, with the
// same cluster and user under the same names. It compares them as they
// would be written, so where each was read from does not count.
func sameEntry(a, b *clientcmdapi.Config, name string) bool {
	ea, oka := entry(a, name)
	eb, okb := entry(b, name)
	return oka && okb && bytes.Equal(ea, eb)
}

// entry is the context name of c with its cluster and user, serialized; ok
// is false when any of the three is missing.
func entry(c *clientcmdapi.Config, name string) ([]byte, bool) {
	kctx := c.Contexts[name]
	if kctx == nil || c.Clusters[kctx.Cluster] == nil || c.AuthInfos[kctx.AuthInfo] == nil {
		return nil, false
	}
	one := clientcmdapi.NewConfig()
	one.Contexts[name] = kctx
	one.Clusters[kctx.Cluster] = c.Clusters[kctx.Cluster]
	one.AuthInfos[kctx.AuthInfo] = c.AuthInfos[kctx.AuthInfo]
	b, err := clientcmd.Write(*one)
	return b, err == nil
}

// mergeContext merges raw's context into dest and says so on w only when
// dest changed.
func mergeContext(w io.Writer, raw []byte, dest string) error {
	name, changed, err := exportContext(raw, dest)
	if err != nil {
		return fmt.Errorf("adding the cluster's context to %s: %w", dest, err)
	}
	if changed {
		output.Progress(w, "updated context %s in %s (current context unchanged)", name, dest)
	}
	return nil
}

// refreshOwn brings raw's context up to date in kind-aws's own kubeconfig,
// dest, and says so on w only when dest changed. It is exportContext, so a
// user-supplied -kubeconfig keeps every other entry and its current context.
func refreshOwn(w io.Writer, raw []byte, dest string) error {
	name, changed, err := exportContext(raw, dest)
	if err != nil {
		return fmt.Errorf("refreshing the cluster's kubeconfig %s: %w", dest, err)
	}
	if changed {
		output.Progress(w, "updated context %s in %s", name, dest)
	}
	return nil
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
