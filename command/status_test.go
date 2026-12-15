// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"net"
	"strings"
	"testing"
)

func TestParseListeners(t *testing.T) {
	// A process with two sockets is listed once per file.
	got := parseListeners("p42\ncssh\nf9\np7\nck5\nf3\nf4\n")
	if got != "k5 (pid 7), ssh (pid 42)" {
		t.Errorf("parseListeners = %q", got)
	}
	if got := parseListeners(""); got != "" {
		t.Errorf("parseListeners of nothing = %q", got)
	}
}

func TestPortProblem(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if err := c.Close(); err != nil {
				return
			}
		}
	}()
	addr := ln.Addr().String()
	if got := portProblem(t.Context(), addr, "k/ns/svc", 0); !strings.Contains(got, "another process") {
		t.Errorf("foreign listener: %q", got)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if got := portProblem(t.Context(), addr, "k/ns/svc", 0); got != "nothing answers" {
		t.Errorf("closed port: %q", got)
	}
}
