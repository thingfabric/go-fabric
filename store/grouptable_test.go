// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	store "thingfabric.dev/go-fabric/store"
)

func TestGroupTable_RoundTripReplaceRemove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))
	addTestFabric(t, s, 1, 1)
	addTestFabric(t, s, 2, 2)

	for _, e := range []store.GroupTableEntry{
		{FabricIndex: 1, GroupID: 0x0102, GroupName: new("Hall"), Endpoints: []datatype.EndpointNumber{4, 2}},
		{FabricIndex: 1, GroupID: 0x0101, GroupName: new("Kitchen"), Endpoints: []datatype.EndpointNumber{3}},
		{FabricIndex: 2, GroupID: 0x0101, GroupName: new("Other fabric"), Endpoints: []datatype.EndpointNumber{3}},
	} {
		if err := s.UpsertGroupTableEntry(ctx, e); err != nil {
			t.Fatalf("UpsertGroupTableEntry: %v", err)
		}
	}
	got, err := s.ListGroupTable(ctx, 1)
	if err != nil {
		t.Fatalf("ListGroupTable: %v", err)
	}
	if len(got) != 2 || got[0].GroupID != 0x0101 || got[1].GroupID != 0x0102 || !slices.Equal(got[1].Endpoints, []datatype.EndpointNumber{4, 2}) {
		t.Fatalf("fabric 1 table = %s, want two rows ordered by group id, endpoint order kept", groupRows(got))
	}

	// Replace in place.
	if err := s.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: 1, GroupID: 0x0101, GroupName: new("Renamed"), Endpoints: []datatype.EndpointNumber{3, 5}}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ListGroupTable(ctx, 1)
	if got[0].GroupName == nil || *got[0].GroupName != "Renamed" || !slices.Equal(got[0].Endpoints, []datatype.EndpointNumber{3, 5}) {
		t.Fatalf("replaced row = %s", groupRows(got[:1]))
	}

	if err := s.RemoveGroupTableEntry(ctx, 1, 0x0102); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveGroupTableEntry(ctx, 1, 0x7777); err != nil {
		t.Fatalf("removing a missing row must not fail: %v", err)
	}
	got, _ = s.ListGroupTable(ctx, 1)
	if len(got) != 1 {
		t.Fatalf("after remove: %s", groupRows(got))
	}

	// An entry without endpoints is refused.
	if err := s.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: 1, GroupID: 9}); err == nil {
		t.Fatal("an entry without endpoints was stored")
	}

	// Removing the fabric cascades.
	if err := s.RemoveFabric(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListGroupTable(ctx, 1); len(got) != 0 {
		t.Fatalf("group table survived its fabric: %s", groupRows(got))
	}
	if got, _ := s.ListGroupTable(ctx, 2); len(got) != 1 {
		t.Fatalf("other fabric's table touched: %s", groupRows(got))
	}
}

// groupName prints an entry's GroupName: quoted, or <absent> for nil.
func groupName(n *string) string {
	if n == nil {
		return "<absent>"
	}
	return fmt.Sprintf("%q", *n)
}

// groupRows prints group table entries with their names dereferenced.
func groupRows(es []store.GroupTableEntry) string {
	rows := make([]string, 0, len(es))
	for _, e := range es {
		rows = append(rows, fmt.Sprintf("{fabric %d group %#04x name %s endpoints %v}", e.FabricIndex, e.GroupID, groupName(e.GroupName), e.Endpoints))
	}
	return "[" + strings.Join(rows, " ") + "]"
}
