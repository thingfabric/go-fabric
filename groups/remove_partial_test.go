// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package groups

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// failingRemoveStore fails the removal of one group's table entry.
type failingRemoveStore struct {
	*memStore
	group datatype.GroupID
}

var errRemove = errors.New("store: remove failed")

func (s failingRemoveStore) RemoveGroupTableEntry(ctx context.Context, fabric datatype.FabricIndex, group datatype.GroupID) error {
	if group == s.group {
		return errRemove
	}
	return s.memStore.RemoveGroupTableEntry(ctx, fabric, group)
}

// TestRemoveFromAllGroupsAnnouncesWhatItRemovedBeforeAStoreError: the groups
// removed before the store failed are gone from memory, so their address is
// left and the GroupTable's subscribers hear of it although the command
// fails.
func TestRemoveFromAllGroupsAnnouncesWhatItRemovedBeforeAStoreError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := newTestManager(t)
	m, err := NewManager(failingRemoveStore{memStore: st, group: 0x0102}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []datatype.GroupID{0x0101, 0x0102} {
		if err := m.AddEndpointForGroup(ctx, 1, g, 3, new("")); err != nil {
			t.Fatal(err)
		}
	}
	var memberships, tables int
	m.OnMembershipChanged(func() { memberships++ })
	m.OnGroupTableChanged(func(datatype.FabricIndex) { tables++ })
	if _, err := m.RemoveEndpoint(ctx, 1, 3, 0, true); !errors.Is(err, errRemove) {
		t.Fatalf("RemoveEndpoint(all) = %v, want the store's error", err)
	}
	if memberships != 1 || tables != 1 {
		t.Errorf("after a partial removal: %d membership and %d table notifications, want one each", memberships, tables)
	}
	// Nothing further to remove but the group whose removal fails: no change.
	if _, err := m.RemoveEndpoint(ctx, 1, 3, 0, true); !errors.Is(err, errRemove) {
		t.Fatal(err)
	}
	if memberships != 1 || tables != 1 {
		t.Errorf("a removal that changed nothing was announced (%d, %d)", memberships, tables)
	}
}
