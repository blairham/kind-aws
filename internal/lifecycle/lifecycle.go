// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package lifecycle is what making and removing a kind-aws cluster does
// beside kind itself: kind-aws's image, the load balancer controller beside
// the nodes, the add-ons, the registry mirrors, and the containers delete
// clears away. The CLI (create, install, delete), kind-compose's target
// provider and the cluster-providers provider all go through it.
//
// It writes progress to the writer it is given and nowhere else, and never
// reads or writes the user's kubeconfig: what a caller does with that is the
// caller's choice.
package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/kindstack-io/kind-aws/addons/config"
	"github.com/kindstack-io/kind-aws/addons/kube"
	"github.com/kindstack-io/kind-aws/addons/stack"
	"github.com/kindstack-io/kind-aws/internal/cluster"
	"github.com/kindstack-io/kind-aws/internal/docker"
	"github.com/kindstack-io/kind-aws/internal/lb"
	"github.com/kindstack-io/kind-aws/internal/output"
)

// ReleaseImage is where releases publish kind-aws's image.
const ReleaseImage = "ghcr.io/kindstack-io/kind-aws"

// FormerReleaseImage is where releases published it before the repository
// moved to kindstack-io. Clusters those releases made still run it.
const FormerReleaseImage = "ghcr.io/blairham/kind-aws"

// DevImage is what make image builds and a development build uses.
const DevImage = "kind-aws:dev"

// LBControllerCommand is the hidden command the load balancer controller's
// container runs.
const LBControllerCommand = "lb-controller"

// releaseVersion is a release's version: X.Y.Z, no prerelease or build part.
var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// IsRelease reports whether v is a release's version: X.Y.Z, with no
// prerelease or build part.
func IsRelease(v string) bool { return releaseVersion.MatchString(v) }

// DefaultImage is the image a build of version uses: the release's own for a
// release, the locally built kind-aws:dev for anything else (make image).
func DefaultImage(version string) string {
	v := strings.TrimPrefix(version, "v")
	if !releaseVersion.MatchString(v) {
		return DevImage
	}
	return ReleaseImage + ":" + v
}

// Install loads image into the nodes, starts the load balancer controller,
// applies the add-ons f asks for and points the nodes' registry mirrors at
// the ECR stand-in. cl's cluster must exist, with its kubeconfig written.
func Install(
	ctx context.Context,
	w io.Writer,
	f *config.File,
	cl *cluster.Cluster,
	image string,
) (*kube.Client, error) {
	if err := f.ValidateSecrets(); err != nil {
		return nil, err
	}
	cfg, err := kube.Config(cl.Kubeconfig())
	if err != nil {
		return nil, err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return nil, err
	}
	if legacy := stack.RefuseLegacy(ctx, kc.CS, f.ClusterName()); legacy != nil {
		return nil, legacy
	}
	id, err := EnsureImage(ctx, w, image)
	if err != nil {
		return nil, err
	}
	if err := cl.LoadImages(ctx, w, []string{image}); err != nil {
		return nil, err
	}
	if err := startLBController(ctx, w, f, cl, image, id); err != nil {
		return nil, err
	}
	if err := stack.Install(ctx, w, kc, f, stack.Options{Image: image, ImageID: id}); err != nil {
		return nil, err
	}
	if err := mirrorRegistries(ctx, w, f, cl, kc); err != nil {
		return nil, err
	}
	return kc, nil
}

// mirrorRegistries points every node's containerd at the ECR stand-in for
// the mirrored hosts, or removes the mirrors when there is no ecr: section.
func mirrorRegistries(ctx context.Context, w io.Writer, f *config.File, cl *cluster.Cluster, kc *kube.Client) error {
	if f.ECR == nil {
		return cl.MirrorRegistries(w, "", nil)
	}
	server, err := stack.RegistryEndpoint(ctx, kc, f)
	if err != nil {
		return err
	}
	return cl.MirrorRegistries(w, server, f.MirroredHosts())
}

// EnsureImage returns the image's docker ID, pulling a published image that
// docker does not have. A local-only image (kind-aws:dev) is never pulled.
func EnsureImage(ctx context.Context, w io.Writer, image string) (string, error) {
	if id := docker.ImageID(ctx, image); id != "" {
		return id, nil
	}
	if !strings.Contains(image, "/") {
		return "", fmt.Errorf("docker has no image %s: build it with 'make image' (or pass -image)", image)
	}
	output.Progress(w, "pulling %s", image)
	if _, err := docker.Output(ctx, "pull", image); err != nil {
		return "", err
	}
	if id := docker.ImageID(ctx, image); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("pulled %s but docker does not report it", image)
}

// LBControllerName is the controller's container.
func LBControllerName(name string) string { return "kind-aws-lb-controller-" + name }

// legacyLBControllerName is LBControllerName before the rename, which delete
// still removes.
func legacyLBControllerName(name string) string { return "kind-eks-lb-controller-" + name }

// startLBController (re)starts the load balancer controller's container
// when its configuration or image changed.
func startLBController(ctx context.Context, w io.Writer, f *config.File, cl *cluster.Cluster, image, id string) error {
	kc, err := cl.InternalKubeconfig()
	if err != nil {
		return err
	}
	args := []string{
		LBControllerCommand, "-cluster=" + f.ClusterName(), "-image=" + image, "-address=" + f.LoadBalancer.Address,
	}
	for _, cls := range f.Classes() {
		args = append(args, "-class="+cls)
	}
	if f.LoadBalancer.Default {
		args = append(args, "-default")
	}
	sum := sha256.Sum256([]byte(strings.Join(append(args, id, kc), "\x00")))
	hash := hex.EncodeToString(sum[:8])
	name := LBControllerName(f.ClusterName())
	if out, ierr := docker.Output(
		ctx,
		"inspect",
		"--format",
		`{{index .Config.Labels "kind-aws.spec"}} {{.State.Running}}`,
		name,
	); ierr == nil {
		if strings.TrimSpace(string(out)) == hash+" true" {
			return nil
		}
		if _, rerr := docker.Output(ctx, "rm", "-f", name); rerr != nil {
			return rerr
		}
	}
	output.Progress(w, "starting the load balancer controller (%s)", strings.Join(f.Classes(), ", "))
	run := []string{
		"run", "-d", "--name", name, "--network", "kind", "--restart", "unless-stopped", "--user", "0:0",
		"--label", lb.LabelCluster + "-controller=" + f.ClusterName(), "--label", "kind-aws.spec=" + hash,
		"-v", "/var/run/docker.sock:/var/run/docker.sock",
		"-e", "KIND_AWS_KUBECONFIG=" + kc,
		image,
	}
	_, err = docker.Output(ctx, append(run, args...)...)
	return err
}

// Delete deletes the kind cluster, its own kubeconfig and the containers
// kind-aws runs beside it, warning about a container it could not remove.
// The user's kubeconfig is the caller's: the CLI removes its context there
// afterwards, a library caller never touches it.
func Delete(ctx context.Context, w io.Writer, warn func(string), f *config.File, cl *cluster.Cluster) error {
	if _, err := docker.Output(ctx, "rm", "-f", LBControllerName(f.ClusterName())); err != nil {
		warn("load balancer controller: " + err.Error())
	}
	// The proxies, and anything a cluster made before the rename left under
	// kind-eks's names: recreating is how such a cluster moves to kind-aws.
	for _, filter := range []string{
		"label=" + lb.LabelCluster + "=" + f.ClusterName(),
		"label=" + lb.LegacyLabelCluster + "=" + f.ClusterName(),
		"name=^" + legacyLBControllerName(f.ClusterName()) + "$",
	} {
		out, err := docker.Output(ctx, "ps", "-aq", "--filter", filter)
		if err != nil {
			continue
		}
		for _, id := range strings.Fields(string(out)) {
			if _, rerr := docker.Output(ctx, "rm", "-f", id); rerr != nil {
				warn("container " + id + ": " + rerr.Error())
			}
		}
	}
	return cl.DeleteOwn(w)
}
