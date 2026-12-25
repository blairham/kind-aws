// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/blairham/kind-compose/pkg/plugin/targetv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/stack"
	"github.com/kindstack-io/kind-aws/internal/lifecycle"
	"github.com/kindstack-io/kind-aws/internal/output"
)

// Who owns a cluster, and who deletes it.
//
// A cluster with a kind-aws-owner record is one kind-aws made (Ensure created
// it) or took over (takeOwnership, #127) for projects. Every project that
// ensures it is a user, by a user key in the record, the creator included,
// and every one of them is handed an OWNED handle, so kind-compose calls
// Delete on each one's down -v. Delete takes the project off the users and,
// in the same update of the record, finds out whether anyone is left: the
// last one out deletes the cluster, anyone earlier leaves it running and
// succeeds. Before this, the creator's down -v was refused while another
// project used the cluster, and the other project, handed a SHARED handle,
// never called Delete, so the cluster outlived everyone.
//
// A cluster with no record (kind-aws create made it) and one the file adopts
// (context:) are never deleted.

// ownerRecord is a new record naming creator.
func ownerRecord(creator, origin string, mounts []string, version string) *corev1.ConfigMap {
	data := map[string]string{ownerCreator: creator, ownerOrigin: origin, ownerMounts: strings.Join(mounts, "\n")}
	if version != "" {
		data[ownerVersion] = version
	}
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: ownerConfigMap, Namespace: stack.Namespace},
		Data:       data,
	}
}

// updateOwner reads the record, lets change edit it and writes it back,
// re-reading on a conflict, so two projects joining or leaving at once each
// see the other's change. change returns false to write nothing. A cluster
// with no record is not found.
func updateOwner(
	ctx context.Context, host *kube.Client, change func(*corev1.ConfigMap) bool,
) (*corev1.ConfigMap, bool, error) {
	var rec *corev1.ConfigMap
	found := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var err error
		rec, found, err = readOwner(ctx, host)
		if err != nil || !found || !change(rec) {
			return err
		}
		rec, err = host.CS.CoreV1().ConfigMaps(stack.Namespace).Update(ctx, rec, metav1.UpdateOptions{})
		return err
	})
	return rec, found, err
}

// leaveCluster takes common's project off the cluster's users and returns
// whoever still uses it, read from the record it wrote: of two projects
// leaving at once, the one whose update lands second sees the other gone,
// so exactly one of them is last. A dry run writes nothing.
func leaveCluster(
	ctx context.Context, host *kube.Client, common *targetv1.Common, dryRun bool,
) ([]string, bool, error) {
	rec, found, err := updateOwner(ctx, host, func(r *corev1.ConfigMap) bool {
		if _, ok := r.Data[userKey(common)]; !ok {
			return false
		}
		delete(r.Data, userKey(common))
		return !dryRun
	})
	if err != nil || !found {
		return nil, found, err
	}
	others, err := otherUsers(ctx, host, rec, common)
	return others, true, err
}

// takeOwnership is the record that hands a cluster kind-aws create made to
// common's project (#127): refused unless the cluster has a recorded install
// whose cluster sections the file's match, so the project takes over what it
// would have made. The record keeps the installed kind-aws version, so the
// usual upgrade rule applies to the next join; it is written by joinCluster.
func takeOwnership(
	ctx context.Context, w io.Writer, host *kube.Client, base *config.File, common *targetv1.Common,
) (*corev1.ConfigMap, error) {
	saved, err := stack.InstalledConfig(ctx, host)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "kind cluster %s: takeOwnership: %v", base.Name, err)
	}
	diff, err := clusterSectionsDiffer(saved, base)
	if err != nil {
		return nil, err
	}
	if len(diff) > 0 {
		return nil, status.Errorf(codes.FailedPrecondition,
			"kind cluster %s: takeOwnership: this file's %s differ from the cluster's installed config; "+
				"make them match before taking it over", base.Name, strings.Join(diff, ", "))
	}
	image, err := stack.InstalledImage(ctx, host)
	if err != nil {
		return nil, err
	}
	version := releaseOf(image)
	output.Progress(w, "kind cluster %s: taking ownership for %s (made by kind-aws create, image %s)",
		base.Name, member(common), image)
	return ownerRecord(member(common), originTakeOwnership, nil, version), nil
}

// releaseOf is the release a kind-aws image is, published under either name
// ("" for any other image, such as kind-aws:dev, which the next join then
// re-installs).
func releaseOf(image string) string {
	for _, repo := range []string{ReleaseImage, lifecycle.FormerReleaseImage} {
		if v, ok := strings.CutPrefix(image, repo+":"); ok && lifecycle.IsRelease(v) {
			return v
		}
	}
	return ""
}

// clusterSectionsDiffer names the top-level sections of kind-aws.yml in which
// two files' cluster sections (clusterFile) differ, in order.
func clusterSectionsDiffer(a, b *config.File) ([]string, error) {
	sections := func(f *config.File) (map[string]json.RawMessage, error) {
		out := map[string]json.RawMessage{}
		raw, err := json.Marshal(clusterFile(f))
		if err == nil {
			err = json.Unmarshal(raw, &out)
		}
		return out, err
	}
	sa, err := sections(a)
	if err != nil {
		return nil, err
	}
	sb, err := sections(b)
	if err != nil {
		return nil, err
	}
	var diff []string
	for k, v := range sa {
		if string(v) != string(sb[k]) {
			diff = append(diff, k)
		}
	}
	for k := range sb {
		if _, ok := sa[k]; !ok {
			diff = append(diff, k)
		}
	}
	slices.Sort(diff)
	return diff, nil
}

// readOwner reads the record of a cluster kind-aws made or took over for
// projects; a cluster without one (kind-aws create made it) is not found.
func readOwner(ctx context.Context, host *kube.Client) (*corev1.ConfigMap, bool, error) {
	rec, err := host.CS.CoreV1().ConfigMaps(stack.Namespace).Get(ctx, ownerConfigMap, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	if rec.Data == nil {
		rec.Data = map[string]string{}
	}
	return rec, true, nil
}

// warnClusterDrift warns when the file's cluster sections differ from what
// an existing cluster was installed with (#128). Joining never applies them:
// the cluster keeps the config it was created with, and an upgrade
// re-installs that one (installedOr), so with several projects each carrying
// a copy of the cluster sections, a change to one copy would otherwise
// silently do nothing. A cluster with no recorded install says nothing here.
func warnClusterDrift(ctx context.Context, w io.Writer, host *kube.Client, base *config.File, rec *corev1.ConfigMap) {
	saved, err := stack.InstalledConfig(ctx, host)
	if err != nil {
		return
	}
	diff, err := clusterSectionsDiffer(saved, base)
	if err != nil || len(diff) == 0 {
		return
	}
	output.Progress(w, "warning: kind cluster %s runs the cluster config %s; this file's %s differ and are not applied",
		base.Name, installedBy(rec), strings.Join(diff, ", "))
}

// installedBy says whose cluster config a cluster runs, from its record.
func installedBy(rec *corev1.ConfigMap) string {
	switch {
	case rec == nil:
		return "kind-aws create installed"
	case rec.Data[ownerOrigin] == originTakeOwnership:
		return "kind-aws create installed (taken over by " + rec.Data[ownerCreator] + ")"
	default:
		return "of " + rec.Data[ownerCreator] + ", which created it"
	}
}
