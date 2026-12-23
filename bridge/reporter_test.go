// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestReporterUnderWriterPressure: the event hook the Bridge calls after
// an event's fan-out runs with the reporter's leaf locks free, and
// emitting events and counting and resetting a subscription's failed
// updates up to its cap complete while the Bridge's write lock is
// contended.
func TestReporterUnderWriterPressure(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	var hooked atomic.Int32
	b.SetOnEvent(func(context.Context, im.EventRecord) {
		hooked.Add(1)
		if !b.reports.locksFree() {
			t.Error("event hook called with a reporter lock held")
		}
	})
	const subID = uint32(7)
	underWriterPressure(t, b, func() {
		for range 3 {
			b.EmitEvent(context.Background(), 1, 0x0045, 0, nil, contract.EventPriorityInfo)
		}
		sub := b.plantTarget(subID, subTarget{sessionID: 3, subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}})
		b.noteSubscriptionSendError(sub, "report", errors.New("send"))
		b.noteUpdateDelivered(sub, nil, time.Time{})
		for range sendErrorRetryLimit + 1 {
			b.noteSubscriptionSendError(sub, "report", errors.New("send"))
		}
	})
	if _, live := b.plantedTarget(subID); live {
		t.Error("the routing target outlived the send-error cap")
	}
	if !b.reports.locksFree() {
		t.Error("a reporter lock is still held")
	}
	if hooked.Load() != 3 {
		t.Fatalf("event hook ran %d times, want 3", hooked.Load())
	}
}
