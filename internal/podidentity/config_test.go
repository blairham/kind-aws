// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"regexp"
	"testing"
)

// Ids are shaped as EKS's (a- and 17 lowercase letters and digits), and
// fresh each time.
func TestAssociationIDsAreEKSShaped(t *testing.T) {
	shape := regexp.MustCompile(`^a-[a-z0-9]{17}$`)
	seen := map[string]bool{}
	for range 200 {
		id := NewAssociationID()
		if !shape.MatchString(id) {
			t.Fatalf("id %q is not shaped as EKS's", id)
		}
		if seen[id] {
			t.Fatalf("id %q issued twice", id)
		}
		seen[id] = true
	}
}

func TestFindID(t *testing.T) {
	c := &Config{Associations: []Association{
		{ID: "a-one", Namespace: "app", ServiceAccount: "api"},
		{ID: "a-two", Namespace: "app", ServiceAccount: "worker"},
	}}
	a, ok := c.FindID("a-two")
	if !ok || a.ServiceAccount != "worker" {
		t.Fatalf("FindID(a-two) = %+v, %v", a, ok)
	}
	if _, ok := c.FindID("a-three"); ok {
		t.Fatal("FindID found an id nothing has")
	}
}
