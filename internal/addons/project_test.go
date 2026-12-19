// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"slices"
	"strings"
	"testing"

	"github.com/blairham/kind-aws/internal/config"
	"github.com/blairham/kind-aws/internal/podidentity"
)

func TestReplaceRuntimeTakesOnlyTheOwnersAssociations(t *testing.T) {
	mine := config.Association{Namespace: "shop", ServiceAccount: "api", RoleARN: "arn:aws:iam::1:role/old"}
	theirs := config.Association{Namespace: "shop", ServiceAccount: "worker", RoleARN: "arn:aws:iam::1:role/w"}
	now := &podidentity.Config{Associations: []podidentity.Association{
		{ID: "a-1", Namespace: "shop", ServiceAccount: "api", Runtime: true},
		{ID: "a-2", Namespace: "shop", ServiceAccount: "worker", Runtime: true},
		{ID: "a-3", Namespace: "shop", ServiceAccount: "declared"},
	}}
	runtime := []config.Association{mine, theirs}

	updated := mine
	updated.RoleARN = "arn:aws:iam::1:role/new"
	got, err := ReplaceRuntime([]string{mine.Key()}, []config.Association{updated})(now, slices.Clone(runtime))
	if err != nil || len(got) != 2 || got[0] != theirs || got[1] != updated {
		t.Errorf("replacing the owner's: %v, %v; want theirs kept and the new one", got, err)
	}
	if got, _ := ReplaceRuntime([]string{mine.Key()}, nil)(now, slices.Clone(runtime)); len(got) != 1 || got[0] != theirs {
		t.Errorf("removing the owner's: %v, want only theirs left", got)
	}
	// Unrecorded but identical: an install that failed after making it.
	if _, err := ReplaceRuntime(nil, []config.Association{mine})(now, slices.Clone(runtime)); err != nil {
		t.Errorf("an identical unrecorded association was refused: %v", err)
	}
	taken := theirs
	taken.RoleARN = "arn:aws:iam::1:role/mine-now"
	if _, err := ReplaceRuntime(
		nil,
		[]config.Association{taken},
	)(
		now,
		runtime,
	); err == nil ||
		!strings.Contains(err.Error(), "a-2") {
		t.Errorf("taking another owner's association over: %v, want a refusal naming a-2", err)
	}
	declared := config.Association{Namespace: "shop", ServiceAccount: "declared", RoleARN: "arn:aws:iam::1:role/d"}
	if _, err := ReplaceRuntime(nil, []config.Association{declared})(now, slices.Clone(runtime)); err == nil {
		t.Error("a declared association was taken over")
	}
}
