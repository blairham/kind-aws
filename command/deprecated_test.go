// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"strings"
	"testing"

	"github.com/blairham/kind-compose/pkg/plugin/targetv1"
	"google.golang.org/grpc"
)

// ensureStream records what Ensure sends.
type ensureStream struct {
	grpc.ServerStream
	ctx    context.Context
	events []*targetv1.Event
}

func (s *ensureStream) Context() context.Context { return s.ctx }

func (s *ensureStream) Send(e *targetv1.Event) error {
	s.events = append(s.events, e)
	return nil
}

// Every up through the plugin says it is deprecated, even one that fails.
func TestEnsureSaysThePluginIsDeprecated(t *testing.T) {
	s := &ensureStream{ctx: t.Context()}
	_ = (&Provider{}).Ensure(&targetv1.EnsureRequest{Common: &targetv1.Common{}}, s)
	for _, e := range s.events {
		if strings.Contains(e.GetProgress().GetLine(), "deprecated") {
			return
		}
	}
	t.Errorf("Ensure sent %v, want a deprecation notice", s.events)
}
