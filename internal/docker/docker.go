// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package docker drives the docker CLI on this machine: image lookups and
// export into kind nodes, and the load balancer controller's container.
package docker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// Binary is the docker CLI; overridable for tests.
var Binary = "docker"

// Output runs docker and returns stdout. A failure carries docker's stderr.
func Output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, Binary, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out, fmt.Errorf("docker %s: %s", args[0], msg)
	}
	return out, nil
}

// Run runs docker with its output streamed to w.
func Run(ctx context.Context, w io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, Binary, args...)
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker %s: %w", args[0], err)
	}
	return nil
}

// ImageID returns the local image's ID, or "" when docker does not have it.
func ImageID(ctx context.Context, ref string) string {
	out, err := Output(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ServerArch is the docker engine's architecture in Go's spelling (arm64,
// amd64): the platform a kind node runs.
func ServerArch(ctx context.Context) string {
	out, err := Output(ctx, "version", "--format", "{{.Server.Arch}}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Save streams `docker save` of one image for one platform. Saving a single
// platform matters: importing a multi-platform archive into a kind node fails
// with "content digest not found" when docker uses the containerd image
// store, because only one platform's layers are present locally.
func Save(ctx context.Context, ref, arch string) (io.ReadCloser, func() error, error) {
	try := func(args ...string) (io.ReadCloser, func() error, error) {
		cmd := exec.CommandContext(ctx, Binary, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		wait := func() error {
			if err := cmd.Wait(); err != nil {
				return fmt.Errorf("docker save %s: %s", ref, strings.TrimSpace(stderr.String()))
			}
			return nil
		}
		return out, wait, nil
	}
	if arch != "" {
		// Older engines have no --platform; probe before streaming.
		if help, err := Output(ctx, "save", "--help"); err == nil && bytes.Contains(help, []byte("--platform")) {
			return try("save", "--platform", "linux/"+arch, ref)
		}
	}
	return try("save", ref)
}
