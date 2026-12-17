// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/streaming/pkg/httpstream"
)

// maxForwardedBody caps what GetThroughPortForward reads.
const maxForwardedBody = 1 << 20

// Forward forwards a free port of this machine's loopback to port on a pod,
// as kubectl port-forward does, and returns it. It runs until stop is called
// or ctx ends.
func (c *Client) Forward(ctx context.Context, ns, pod string, port int) (local uint16, stop func(), err error) {
	if c.Rest == nil {
		return 0, nil, errors.New("port forwarding needs a client made from a REST config")
	}
	u := c.CS.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod).SubResource("portforward").URL()
	transport, upgrader, err := spdy.RoundTripperFor(c.Rest)
	if err != nil {
		return 0, nil, err
	}
	spdyDialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, u)
	wsDialer, err := portforward.NewSPDYOverWebsocketDialer(u, c.Rest)
	if err != nil {
		return 0, nil, err
	}
	// As kubectl: websockets first, SPDY for an API server without them.
	dialer := portforward.NewFallbackDialer(wsDialer, spdyDialer, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
	fctx, cancel := context.WithCancel(ctx)
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	ready := make(chan struct{})
	pf, err := portforward.NewOnAddressesWithContext(fctx, dialer, []string{"127.0.0.1"},
		[]string{"0:" + strconv.Itoa(port)}, ready, io.Discard, io.Discard)
	if err != nil {
		return 0, nil, err
	}
	errc := make(chan error, 1)
	go func() { errc <- pf.ForwardPorts() }()
	select {
	case <-ready:
	case ferr := <-errc:
		return 0, nil, fmt.Errorf("port forward to %s/%s: %w", ns, pod, ferr)
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
	ports, err := pf.GetPorts()
	if err == nil && len(ports) != 1 {
		err = fmt.Errorf("%d local ports", len(ports))
	}
	if err != nil {
		return 0, nil, fmt.Errorf("port forward to %s/%s: %w", ns, pod, err)
	}
	return ports[0].Local, cancel, nil
}

// GetThroughPortForward GETs path from port on a pod's own loopback, through a
// port forward: the way to ask a process that listens on 127.0.0.1 only, as a
// localiam server beside its proxy does.
func (c *Client) GetThroughPortForward(ctx context.Context, ns, pod string, port int, path string) ([]byte, error) {
	local, stop, err := c.Forward(ctx, ns, pod, port)
	if err != nil {
		return nil, err
	}
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d%s", local, path), http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s/%s: GET %s: %s", ns, pod, path, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxForwardedBody))
}
