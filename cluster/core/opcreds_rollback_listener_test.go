// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	mstore "thingfabric.dev/go-fabric/store"
)

// TestABlockedFabricListListenerDoesNotHoldUpTheRemoval: when a fail-safe's end
// rolls fabrics back, the removal of each and the restored fabric are handed on, and
// the PASE sessions closed, before a listener of the fabric list runs, which hears of
// it once.
func TestABlockedFabricListListenerDoesNotHoldUpTheRemoval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gc := newArmedGencomm(t)
		ctl, st := gc.Ctl(), newFakeStore()
		oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: ctl})
		if err != nil {
			t.Fatal(err)
		}
		for i, pending := range []mstore.FabricPending{mstore.FabricPendingUpdate, mstore.FabricPendingAdd, mstore.FabricPendingAdd} {
			if _, err := st.AddFabric(t.Context(), mstore.FabricRecord{FabricID: datatype.FabricID(i + 1), RootPublicKey: []byte{4, byte(i)}, Pending: pending}); err != nil {
				t.Fatal(err)
			}
		}
		gc.SetOnFailSafeExpiredForTest(ctl.RollBackCredentials)
		closed, told := false, 0
		gc.SetFailSafeSessionCloserForTest(closeNamingNone(func(context.Context) { closed = true }))
		var updated, removed []datatype.FabricIndex
		oc.OnFabricUpdated(func(_ context.Context, f datatype.FabricIndex) { updated = append(updated, f) })
		oc.OnFabricRemoved(func(_ context.Context, f datatype.FabricIndex) { removed = append(removed, f) })
		release := make(chan struct{})
		oc.OnMatterValueChanged(func(context.Context) {
			<-release
			told++
		})
		go ctl.ExpireFailSafe(t.Context())
		synctest.Wait()
		if !slices.Equal(updated, []datatype.FabricIndex{1}) || !slices.Equal(removed, []datatype.FabricIndex{2, 3}) || !closed {
			t.Errorf("while a listener blocks: restored %v, removed %v, PASE sessions closed %t; want [1], [2 3], true", updated, removed, closed)
		}
		close(release)
		synctest.Wait()
		if told != 1 {
			t.Errorf("the listener heard %d times of one rollback, want once", told)
		}
	})
}
