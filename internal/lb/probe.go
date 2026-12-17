// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lb

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

// A published port can be carried to this machine by something docker does
// not control (a VM's port forwarder), which loses without an error to a
// process already listening there. Only a connection made from this machine
// shows who answers, so a proxy that is sent probeRequest answers with its
// identity instead of forwarding it.
const (
	// probeRequest starts with a NUL so that no text protocol begins with it.
	probeRequest = "\x00kind-aws-probe/1\n"
	probeReply   = "\x00kind-aws-proxy/1 "
	// probeWait bounds each side of a probe.
	probeWait = 2 * time.Second
)

// ErrNotProxy is a port that something other than a kind-aws proxy answers.
var ErrNotProxy = errors.New("another process answers")

// ProxyID identifies a Service's proxy across clusters.
func ProxyID(cluster, service string) string { return cluster + "/" + service }

// isProbe reports whether the connection opens with probeRequest. It
// consumes nothing, and returns at the first byte that differs.
func isProbe(r *bufio.Reader) bool {
	for n := 1; n <= len(probeRequest); n++ {
		b, err := r.Peek(n)
		if err != nil || b[n-1] != probeRequest[n-1] {
			return false
		}
	}
	return true
}

// Probe asks whatever answers at addr for its identity: the ProxyID of a
// kind-aws proxy, ErrNotProxy for anything else, or the dial's error.
func Probe(ctx context.Context, addr string) (id string, err error) {
	d := net.Dialer{Timeout: probeWait}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := conn.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(probeWait)); err != nil {
		return "", err
	}
	if _, err := io.WriteString(conn, probeRequest); err != nil {
		return "", ErrNotProxy
	}
	// The Service behind the proxy may speak first (MySQL does), so the reply
	// can follow other bytes.
	var got []byte
	buf := make([]byte, 4096)
	for len(got) < 1<<16 {
		n, rerr := conn.Read(buf)
		got = append(got, buf[:n]...)
		if _, after, ok := bytes.Cut(got, []byte(probeReply)); ok {
			if line, _, ok := strings.Cut(string(after), "\n"); ok {
				return line, nil
			}
		}
		if rerr != nil {
			break
		}
	}
	return "", ErrNotProxy
}
