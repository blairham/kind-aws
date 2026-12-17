// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hashicorp/cli"
)

// fakeCluster records EnsureContext calls.
type fakeCluster struct {
	err   error
	calls int
}

func (f *fakeCluster) EnsureContext(_ context.Context, w io.Writer) error {
	f.calls++
	if f.err != nil {
		return f.err
	}
	_, err := io.WriteString(w, "updated context kind-x\n")
	return err
}

func TestEnsureContextHonorsTheOptOut(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		calls int
	}{
		{nil, 1},
		{[]string{"-no-merge-context"}, 0},
		{[]string{"--no-merge-context"}, 0},
	} {
		var out, errOut bytes.Buffer
		m := Meta{UI: cli.NewMockUi(), Out: &out, Err: &errOut}
		if _, ok := m.Parse("status", true, nil, tc.args); !ok {
			t.Fatalf("%v: parse failed", tc.args)
		}
		fc := &fakeCluster{}
		if err := m.ensureContext(t.Context(), fc); err != nil {
			t.Fatal(err)
		}
		if fc.calls != tc.calls {
			t.Errorf("%v: EnsureContext ran %d times, want %d", tc.args, fc.calls, tc.calls)
		}
		if out.Len() != 0 {
			t.Errorf("%v: wrote %q to stdout; it belongs on stderr", tc.args, out.String())
		}
		if tc.calls == 1 && !strings.Contains(errOut.String(), "kind-x") {
			t.Errorf("%v: stderr = %q", tc.args, errOut.String())
		}
	}
}

func TestKeepContextOnlyWarns(t *testing.T) {
	ui := cli.NewMockUi()
	m := Meta{UI: ui, Out: io.Discard, Err: io.Discard}
	m.keepContext(t.Context(), &fakeCluster{err: errors.New("disk full")})
	if !strings.Contains(ui.ErrorWriter.String(), "disk full") {
		t.Errorf("the failure was not reported: %q", ui.ErrorWriter.String())
	}
}
