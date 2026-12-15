// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"
)

// Mapping is one forwarded port: listen on :Port, connect to Target.
type Mapping struct {
	Target string
	Port   string
}

// ParseMapping reads PORT=HOST:PORT.
func ParseMapping(s string) (Mapping, error) {
	port, target, ok := strings.Cut(s, "=")
	if !ok || port == "" || target == "" {
		return Mapping{}, fmt.Errorf("mapping %q: want PORT=HOST:PORT", s)
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		return Mapping{}, fmt.Errorf("mapping %q: %w", s, err)
	}
	return Mapping{Port: port, Target: target}, nil
}

// Proxy forwards TCP connections for every mapping until ctx ends, and
// answers a Probe with id.
func Proxy(ctx context.Context, logger *log.Logger, id string, maps []Mapping) error {
	var lc net.ListenConfig
	var wg sync.WaitGroup
	errs := make(chan error, len(maps))
	for _, m := range maps {
		ln, err := lc.Listen(ctx, "tcp", ":"+m.Port)
		if err != nil {
			return err
		}
		logger.Printf("forwarding :%s -> %s", m.Port, m.Target)
		wg.Go(func() {
			go func() {
				<-ctx.Done()
				if err := ln.Close(); err != nil {
					logger.Printf("closing :%s: %v", m.Port, err)
				}
			}()
			for {
				conn, err := ln.Accept()
				if err != nil {
					if ctx.Err() == nil {
						errs <- err
					}
					return
				}
				go forward(ctx, logger, conn, m.Target, id)
			}
		})
	}
	wg.Wait()
	close(errs)
	var all []error
	for e := range errs {
		all = append(all, e)
	}
	return errors.Join(all...)
}

func forward(ctx context.Context, logger *log.Logger, in net.Conn, target, id string) {
	defer closeConn(logger, in)
	// Read the client's first bytes while dialing, never before: a server
	// that speaks first must not wait for a client that is waiting for it.
	client := bufio.NewReader(in)
	probed := make(chan bool, 1)
	go func() { probed <- isProbe(client) }()
	answer := func() {
		if _, err := io.WriteString(in, probeReply+id+"\n"); err != nil {
			logger.Printf("answering a probe: %v", err)
		}
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	out, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		// The port is still this proxy's when the Service has no pods yet.
		select {
		case p := <-probed:
			if p {
				answer()
				return
			}
		case <-time.After(probeWait):
		}
		logger.Printf("dialing %s: %v", target, err)
		return
	}
	defer closeConn(logger, out)
	done := make(chan struct{}, 2)
	pipe := func(dst net.Conn, src io.Reader) {
		// A copy ends when either side goes away; that is the normal end of
		// a connection, not something to report.
		if _, err := io.Copy(dst, src); err != nil && !errors.Is(err, net.ErrClosed) {
			logger.Printf("forwarding to %s: %v", target, err)
		}
		if tc, ok := dst.(*net.TCPConn); ok {
			if err := tc.CloseWrite(); err != nil && !errors.Is(err, net.ErrClosed) {
				logger.Printf("half-closing %s: %v", dst.RemoteAddr(), err)
			}
		}
		done <- struct{}{}
	}
	go pipe(in, out)
	if <-probed {
		answer()
		return // closes both sides, which ends the other copy
	}
	go pipe(out, client)
	<-done
	<-done
}

// closeConn closes a connection, reporting anything but an already closed
// one.
func closeConn(logger *log.Logger, c net.Conn) {
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		logger.Printf("closing %s: %v", c.RemoteAddr(), err)
	}
}
