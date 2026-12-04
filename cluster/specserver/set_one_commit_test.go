// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver_test

import (
	"errors"
	"slices"
	"sync"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetAttributesIsOneCommit: the generic server stores a host set in
// one store and tells it once (F-db91886c-10).
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	v0 := srv.MatterDataVersion()
	paritytest.SetIsOneCommit(t, "*specserver.Server", srv, map[uint32]any{
		hepa.AttrCondition:        uint8(10),
		hepa.AttrChangeIndication: hepa.ChangeIndicationOk,
	})
	if got := srv.MatterDataVersion() - v0; got != 1 {
		t.Errorf("the set advanced the data version %d times, want 1", got)
	}
}

// TestCommitIsOneCommit: a host's composite change inside Commit — two
// Sets and a MarkChanged — advances the server's own data version once,
// at the close, and reaches the change listeners as one change of every
// attribute, ascending; a nested Commit joins it, and fn's error is
// returned with the stored change still told. A Commit that changes
// nothing advances and tells nothing.
func TestCommitIsOneCommit(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	var (
		mu      sync.Mutex
		changes []contract.Change
	)
	defer srv.OnAttributeChange(func(c contract.Change) {
		mu.Lock()
		changes = append(changes, c)
		mu.Unlock()
	})()
	told := func() []contract.Change {
		mu.Lock()
		defer mu.Unlock()
		out := changes
		changes = nil
		return out
	}
	v0 := srv.MatterDataVersion()
	boom := errors.New("boom")
	err := srv.Commit(func() error {
		if err := srv.Set(hepa.AttrCondition, uint8(20)); err != nil {
			return err
		}
		if srv.MatterDataVersion() != v0 || len(told()) != 0 {
			t.Error("a Set inside the commit advanced the version or was told before the close")
		}
		if err := srv.Commit(func() error { return srv.Set(hepa.AttrLastChangedTime, uint32(5)) }); err != nil {
			return err
		}
		if err := srv.MarkChanged(hepa.AttrChangeIndication); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Errorf("Commit returned %v, want fn's error", err)
	}
	if got := srv.MatterDataVersion() - v0; got != 1 {
		t.Errorf("the commit advanced the data version %d times, want 1", got)
	}
	got := told()
	want := slices.Sorted(slices.Values([]uint32{hepa.AttrChangeIndication, hepa.AttrCondition, hepa.AttrLastChangedTime}))
	if len(got) != 1 || !slices.Equal(got[0].Attributes, want) || got[0].Origin != contract.OriginHostSet {
		t.Errorf("the commit told %v, want one host change of %v", got, want)
	}
	if err := srv.Commit(func() error { return srv.Set(hepa.AttrCondition, uint8(20)) }); err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterDataVersion() - v0; got != 1 || len(told()) != 0 {
		t.Errorf("a commit that changed nothing advanced the version to +%d or was told", got)
	}
}
