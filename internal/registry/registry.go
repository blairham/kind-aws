// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package registry pushes docker's images into the ECR stand-in under their
// ECR repository and tag, so pods naming the ECR reference pull them.
package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/kindstack-io/kind-aws/internal/docker"
	"github.com/kindstack-io/kind-aws/internal/output"
)

// Target is where image goes in the stand-in at host (host:port): the same
// repository and tag, under host. image must name one of the registries,
// or host itself, and a tag: a digest cannot be kept, because the image is
// re-serialized on the way.
func Target(image string, registries []string, host string) (name.Tag, error) {
	ref, err := name.ParseReference(image, name.WeakValidation)
	if err != nil {
		return name.Tag{}, err
	}
	tag, ok := ref.(name.Tag)
	if !ok {
		return name.Tag{}, fmt.Errorf("%s: push a tag, not a digest (the stand-in stores a re-serialized manifest, "+
			"whose digest differs from ECR's)", image)
	}
	reg := tag.RegistryStr()
	if !slices.Contains(registries, reg) && reg != host {
		return name.Tag{}, fmt.Errorf("%s: %s is not one of the ecr: registries (%s)", image, reg,
			strings.Join(registries, ", "))
	}
	return name.NewTag(host+"/"+tag.RepositoryStr()+":"+tag.TagStr(), name.Insecure)
}

// Push copies image from docker, for the docker engine's platform, to
// target. The registry stores only the blobs it does not have.
func Push(ctx context.Context, w io.Writer, image string, target name.Tag) (err error) {
	if docker.ImageID(ctx, image) == "" {
		return fmt.Errorf("docker has no image %s: build or pull it first", image)
	}
	f, err := os.CreateTemp("", "kind-aws-push-*.tar")
	if err != nil {
		return err
	}
	defer func() {
		if rerr := os.Remove(f.Name()); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}()
	err = save(ctx, f, image)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	img, err := tarball.ImageFromPath(f.Name(), nil)
	if err != nil {
		return fmt.Errorf("reading docker's export of %s: %w", image, err)
	}
	output.Progress(w, "pushing %s to %s", image, target)
	if werr := remote.Write(target, img, remote.WithContext(ctx)); werr != nil {
		return fmt.Errorf("pushing %s to %s (is the ECR stand-in installed? kind-aws install, with an ecr: section): %w",
			image, target, werr)
	}
	d, err := img.Digest()
	if err != nil {
		return err
	}
	output.Progress(w, "  %s@%s", target, d)
	return nil
}

// save writes docker's single-platform export of image to dst.
func save(ctx context.Context, dst io.Writer, image string) error {
	r, wait, err := docker.Save(ctx, image, docker.ServerArch(ctx))
	if err != nil {
		return err
	}
	_, cerr := io.Copy(dst, r)
	return errors.Join(cerr, r.Close(), wait())
}
