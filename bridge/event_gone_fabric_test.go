// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// TestAnEventOfAGoneFabricReachesNobody: an event the log refuses is told to
// no hook either, and the next one has the next number.
func TestAnEventOfAGoneFabricReachesNobody(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	var told []im.EventRecord
	b.SetOnEvent(func(_ context.Context, rec im.EventRecord) { told = append(told, rec) })
	emit := func(changeType acldef.ChangeTypeEnum) {
		b.EmitEvent(t.Context(), 0, acldef.ClusterID, acldef.EventAccessControlEntryChanged, entryChanged(changeType, 2), contract.EventPriorityInfo)
	}
	emit(acldef.ChangeTypeAdded)
	b.EventLog().DropFabric(2)
	emit(acldef.ChangeTypeChanged)
	b.EventLog().AdmitFabric(2)
	emit(acldef.ChangeTypeRemoved)
	if len(told) != 2 || told[1].Number != told[0].Number+1 {
		t.Fatalf("told %+v, want the first and the third event with numbers in a row", told)
	}
	if got := b.EventLog().Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0); len(got) != 1 || got[0].Number != told[1].Number {
		t.Errorf("the log holds %+v, want the third event alone", got)
	}
}
