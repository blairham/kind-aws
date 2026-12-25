// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/internal/output"
	"github.com/kindstack-io/kind-aws/addons/kube"
)

// An association change reaches localiam (the STS stand-in, and RDS IAM's
// server beside each instance) as a change to the Secrets its files are
// mounted from. The kubelet updates the files, localiam re-reads them
// (localiamReload), and nothing restarts. What a change must then wait for
// is every localiam holding the new files, which localiam answers on its
// loopback API (GET /v1/config: the SHA-256 of each file it holds). So a
// change compares those with the Secrets it wrote, through a port forward,
// and returns only when every pod agrees: a credential issued once it
// returns is accepted by every verifier, by construction.

// localiamConfigPath is localiam's own report of what it holds.
const localiamConfigPath = "/v1/config"

// localiamAPIPort is the loopback port localiamAPI listens on.
const localiamAPIPort = 8080

// syncAnnotation is set on a localiam pod after its Secrets change. Updating
// the pod makes the kubelet sync it now, rather than at its next periodic
// sync (up to a minute and more), and with it the pod's Secret volumes. It
// changes nothing else: an annotation on the pod, not its template, restarts
// no container.
const syncAnnotation = "kind-aws/config-sync"

// localiamHolder is one set of pods running localiam server, and the files
// they should hold.
type localiamHolder struct {
	secrets  map[string]string
	selector string
}

// localiamHolders are a kind-aws cluster's localiam servers.
func localiamHolders(f *config.File) []localiamHolder {
	out := make([]localiamHolder, 0, 1+len(f.IAMInstances()))
	out = append(out, localiamHolder{
		selector: appLabel + "=" + stsName,
		secrets:  map[string]string{stsName: localiamDir},
	})
	for _, r := range f.IAMInstances() {
		n := r.ServiceName() + "-localiam"
		out = append(out, localiamHolder{
			selector: k8slabels.SelectorFromSet(k8slabels.Set{rdsInstance: r.Identifier(), componentLabel: componentRDS}).
				String(),
			secrets: map[string]string{n: localiamDir, n + "-specs": localiamSpecsDir},
		})
	}
	for _, e := range f.IAMCacheGroups() {
		n := cacheLocaliamName(e)
		out = append(out, localiamHolder{
			selector: k8slabels.SelectorFromSet(k8slabels.Set{
				cacheGroup: e.ReplicationGroupID(), componentLabel: componentElastiCache,
			}).String(),
			secrets: map[string]string{n: localiamDir, n + "-specs": localiamSpecsDir},
		})
	}
	for _, m := range f.IAMMSKClusters() {
		n := mskLocaliamName(m)
		out = append(out, localiamHolder{
			selector: k8slabels.SelectorFromSet(k8slabels.Set{
				mskCluster: m.Name(), componentLabel: componentMSK,
			}).String(),
			secrets: map[string]string{n: localiamDir, n + "-specs": localiamSpecsDir},
		})
	}
	return out
}

// localiamState is GET /v1/config's answer.
type localiamState struct {
	Files map[string]string `json:"files"`
	Error string            `json:"error"`
}

// expectedFiles are the digests localiam reports once it holds h's Secrets
// as they are now.
func (h localiamHolder) expectedFiles(ctx context.Context, c *kube.Client, ns string) (map[string]string, error) {
	want := map[string]string{}
	for name, dir := range h.secrets {
		s, err := c.CS.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		for k, v := range s.Data {
			sum := sha256.Sum256(v)
			want[path.Join(dir, k)] = "sha256:" + hex.EncodeToString(sum[:])
		}
	}
	return want, nil
}

// waitLocalIAM returns once every localiam server holds its Secrets as they
// are now.
func waitLocalIAM(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, timeout time.Duration) error {
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	for _, h := range localiamHolders(f) {
		want, err := h.expectedFiles(ctx, c, Namespace)
		if apierrors.IsNotFound(err) {
			continue // not installed here
		}
		if err != nil {
			return err
		}
		pods, err := c.CS.CoreV1().Pods(Namespace).List(ctx, metav1.ListOptions{LabelSelector: h.selector})
		if err != nil {
			return err
		}
		for _, p := range pods.Items {
			if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning {
				// A pod still starting mounts the Secrets as they are now.
				continue
			}
			if err := waitLocalIAMPod(ctx, c, p.Name, want, stamp, timeout); err != nil {
				return err
			}
			output.Progress(w, "  %s/%s holds the associations", Namespace, p.Name)
		}
	}
	return nil
}

// waitLocalIAMPod waits for one pod's localiam to hold want.
func waitLocalIAMPod(
	ctx context.Context, c *kube.Client, pod string, want map[string]string, stamp string, timeout time.Duration,
) error {
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, syncAnnotation, stamp)
	if _, err := c.CS.CoreV1().Pods(Namespace).Patch(ctx, pod, types.MergePatchType, patch,
		metav1.PatchOptions{FieldManager: kube.FieldManager}); err != nil {
		return err
	}
	var last string
	err := kube.Poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		b, err := c.GetThroughPortForward(ctx, Namespace, pod, localiamAPIPort, localiamConfigPath)
		if err != nil {
			last = err.Error()
			return false, nil //nolint:nilerr // not up yet, or between forwards: retried until the timeout
		}
		var st localiamState
		if err := json.Unmarshal(b, &st); err != nil {
			return false, fmt.Errorf("%s/%s: %s: %w", Namespace, pod, localiamConfigPath, err)
		}
		if maps.Equal(st.Files, want) {
			return true, nil
		}
		last = "holds an earlier configuration"
		if st.Error != "" {
			last += " (" + st.Error + ")"
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("waiting for %s/%s to take up the associations: %s: %w", Namespace, pod, last, err)
	}
	return nil
}
