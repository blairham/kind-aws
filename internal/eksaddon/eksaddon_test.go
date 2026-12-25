// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eksaddon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/kindstack-io/kind-aws/addons/stack"
)

// The add-on is what services install keeps the sections in.
var _ stack.CorefileStore = (*CoreDNS)(nil)

// fakeEKS is one cluster's coredns add-on, as the EKS API answers it.
type fakeEKS struct {
	values   string
	statuses []types.UpdateStatus
	errs     []types.ErrorDetail
	updates  []*eks.UpdateAddonInput
	missing  bool
}

func (f *fakeEKS) DescribeAddon(
	_ context.Context,
	in *eks.DescribeAddonInput,
	_ ...func(*eks.Options),
) (*eks.DescribeAddonOutput, error) {
	if f.missing {
		return nil, &types.ResourceNotFoundException{
			Message: aws.String("No addon: coredns found in cluster: " + aws.ToString(in.ClusterName)),
		}
	}
	return &eks.DescribeAddonOutput{
		Addon: &types.Addon{AddonName: in.AddonName, ConfigurationValues: aws.String(f.values)},
	}, nil
}

func (f *fakeEKS) UpdateAddon(
	_ context.Context,
	in *eks.UpdateAddonInput,
	_ ...func(*eks.Options),
) (*eks.UpdateAddonOutput, error) {
	f.updates = append(f.updates, in)
	f.values = aws.ToString(in.ConfigurationValues)
	return &eks.UpdateAddonOutput{Update: &types.Update{Id: aws.String("u-1")}}, nil
}

func (f *fakeEKS) DescribeUpdate(
	_ context.Context,
	in *eks.DescribeUpdateInput,
	_ ...func(*eks.Options),
) (*eks.DescribeUpdateOutput, error) {
	s := types.UpdateStatusSuccessful
	if len(f.statuses) > 0 {
		s, f.statuses = f.statuses[0], f.statuses[1:]
	}
	if aws.ToString(in.UpdateId) != "u-1" || aws.ToString(in.AddonName) != Name {
		return nil, &types.InvalidParameterException{Message: aws.String("wrong update")}
	}
	return &eks.DescribeUpdateOutput{Update: &types.Update{Id: in.UpdateId, Status: s, Errors: f.errs}}, nil
}

func addon(f *fakeEKS) *CoreDNS {
	return &CoreDNS{API: f, Cluster: "shop", Poll: time.Millisecond, Timeout: time.Second}
}

func values(t *testing.T, s string) map[string]any {
	t.Helper()
	v := map[string]any{}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return v
}

// Setting the corefile keeps every other value as it was, preserves the
// add-on's other changes, and waits out the update; clearing it removes the
// key and nothing else.
func TestSetCorefileKeepsTheOtherValues(t *testing.T) {
	ctx := context.Background()
	f := &fakeEKS{
		values:   `{"replicaCount":3,"podDisruptionBudget":{"enabled":true,"maxUnavailable":1}}`,
		statuses: []types.UpdateStatus{types.UpdateStatusInProgress, types.UpdateStatusInProgress},
	}
	a := addon(f)
	if s, held, err := a.Corefile(ctx); err != nil || held || s != "" {
		t.Fatalf("Corefile before = %q, %v, %v", s, held, err)
	}
	if err := a.SetCorefile(ctx, ".:53 {\n    ready\n}\n"); err != nil {
		t.Fatal(err)
	}
	got := values(t, f.values)
	if got["corefile"] != ".:53 {\n    ready\n}\n" || got["replicaCount"] != float64(3) ||
		got["podDisruptionBudget"] == nil {
		t.Errorf("values after = %s", f.values)
	}
	if u := f.updates[0]; u.ResolveConflicts != types.ResolveConflictsPreserve || aws.ToString(u.ClusterName) != "shop" ||
		aws.ToString(u.AddonName) != Name {
		t.Errorf("update = %+v", u)
	}
	if len(f.statuses) != 0 {
		t.Errorf("returned before the update finished (%d statuses unread)", len(f.statuses))
	}
	if s, held, err := a.Corefile(ctx); err != nil || !held || !strings.Contains(s, "ready") {
		t.Errorf("Corefile after = %q, %v, %v", s, held, err)
	}

	if err := a.SetCorefile(ctx, ""); err != nil {
		t.Fatal(err)
	}
	got = values(t, f.values)
	if _, ok := got["corefile"]; ok || got["replicaCount"] != float64(3) || got["podDisruptionBudget"] == nil {
		t.Errorf("values after clearing = %s", f.values)
	}
}

// An add-on with no values set reads as none, and gets just the corefile.
func TestNoValuesSet(t *testing.T) {
	f := &fakeEKS{}
	if err := addon(f).SetCorefile(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if f.values != `{"corefile":"x"}` {
		t.Errorf("values = %s", f.values)
	}
}

func TestRefusals(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		f    *fakeEKS
		want string
	}{
		{"no add-on", &fakeEKS{missing: true}, "EKS cluster shop has no managed coredns add-on"},
		{"values not an object", &fakeEKS{values: `[1]`}, "not a JSON object"},
		{"a failed update", &fakeEKS{
			statuses: []types.UpdateStatus{types.UpdateStatusFailed},
			errs: []types.ErrorDetail{{
				ErrorCode: types.ErrorCodeConfigurationConflict, ErrorMessage: aws.String("Conflicts found when trying to apply"),
			}},
		}, "Failed; ConfigurationConflict: Conflicts found"},
		{"an update that never ends", &fakeEKS{statuses: inProgress(2000)}, "context deadline exceeded"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := addon(c.f).SetCorefile(ctx, "x")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("SetCorefile = %v, want %q", err, c.want)
			}
		})
	}
}

func inProgress(n int) []types.UpdateStatus {
	s := make([]types.UpdateStatus, n)
	for i := range s {
		s[i] = types.UpdateStatusInProgress
	}
	return s
}
