// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lb

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"testing"
)

// listen serves handle on a loopback port and returns its address.
func listen(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	return ln.Addr().String()
}

func proxyTo(t *testing.T, target string) string {
	t.Helper()
	logger := log.New(io.Discard, "", 0)
	return listen(t, func(c net.Conn) { forward(context.Background(), logger, c, target, "c/ns/svc") })
}

func closing(t *testing.T, c net.Conn) {
	t.Helper()
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Error(err)
	}
}

func echo(t *testing.T) string {
	t.Helper()
	return listen(t, func(c net.Conn) {
		defer closing(t, c)
		if _, err := io.Copy(c, c); err != nil {
			return // the client went away
		}
	})
}

// greeter speaks first and then waits for the client, as MySQL does.
func greeter(t *testing.T) string {
	t.Helper()
	return listen(t, func(c net.Conn) {
		defer closing(t, c)
		if _, err := io.WriteString(c, "hello\n"); err != nil {
			return
		}
		if _, err := io.Copy(io.Discard, c); err != nil {
			return
		}
	})
}

func TestProbeIdentifiesTheProxy(t *testing.T) {
	// A port nothing listens on: a Service with no pods.
	closed := "127.0.0.1:1"
	for name, target := range map[string]string{
		"server waits": echo(t), "server speaks first": greeter(t), "no server": closed,
	} {
		id, err := Probe(t.Context(), proxyTo(t, target))
		if err != nil || id != "c/ns/svc" {
			t.Errorf("%s: Probe = %q, %v; want the proxy's identity", name, id, err)
		}
	}
}

func TestProbeRejectsAnotherProcess(t *testing.T) {
	for name, addr := range map[string]string{"echo": echo(t), "greeter": greeter(t)} {
		if id, err := Probe(t.Context(), addr); !errors.Is(err, ErrNotProxy) {
			t.Errorf("%s: Probe = %q, %v; want ErrNotProxy", name, id, err)
		}
	}
}

func TestProxyStillForwards(t *testing.T) {
	var d net.Dialer
	// The second starts like a probe and is not one: it must arrive whole.
	for _, msg := range []string{"GET / HTTP/1.1\r\n\r\n", probeRequest[:5] + "other", probeRequest[:3]} {
		conn, err := d.DialContext(t.Context(), "tcp", proxyTo(t, echo(t)))
		if err != nil {
			t.Fatal(err)
		}
		if _, werr := io.WriteString(conn, msg); werr != nil {
			t.Fatal(werr)
		}
		tc, ok := conn.(*net.TCPConn)
		if !ok {
			t.Fatalf("%T is not a TCP connection", conn)
		}
		if cerr := tc.CloseWrite(); cerr != nil {
			t.Fatal(cerr)
		}
		got, err := io.ReadAll(conn)
		if err != nil || string(got) != msg {
			t.Errorf("sent %q, got back %q, %v", msg, got, err)
		}
		closing(t, conn)
	}
	// A server that speaks first is heard by a client that says nothing.
	conn, err := d.DialContext(t.Context(), "tcp", proxyTo(t, greeter(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer closing(t, conn)
	buf := make([]byte, 6)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hello\n" {
		t.Errorf("greeting = %q, %v", buf, err)
	}
}
