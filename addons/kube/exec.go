// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/streaming/pkg/httpstream"
)

// Exec runs command in a pod's container, as kubectl exec does, with stdin
// as its input, and returns what it wrote. An error is a failure to run it
// or a non-zero exit; the output is returned either way.
func (c *Client) Exec(
	ctx context.Context, ns, pod, container string, command []string, stdin io.Reader,
) (stdout, stderr string, err error) {
	if c.Rest == nil {
		return "", "", errors.New("exec needs a client made from a REST config")
	}
	req := c.CS.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   command,
			Stdin:     stdin != nil,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)
	spdyExec, err := remotecommand.NewSPDYExecutor(c.Rest, http.MethodPost, req.URL())
	if err != nil {
		return "", "", err
	}
	wsExec, err := remotecommand.NewWebSocketExecutor(c.Rest, http.MethodGet, req.URL().String())
	if err != nil {
		return "", "", err
	}
	// As kubectl: websockets first, SPDY for an API server without them.
	exec, err := remotecommand.NewFallbackExecutor(wsExec, spdyExec, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
	if err != nil {
		return "", "", err
	}
	var out, errOut bytes.Buffer
	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: &out, Stderr: &errOut})
	if err != nil {
		err = fmt.Errorf("exec in %s/%s: %w", ns, pod, err)
	}
	return out.String(), errOut.String(), err
}
