// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestReporterTargetsRoundTrip locks in the Store / Load /
// Delete cycle [Bridge.captureSubTarget] / [Bridge.reportSubscription]
// / [Bridge.noteSubscriptionSendError] rely on to route ongoing
// reports back to the subscribing peer.
func TestReporterTargetsRoundTrip(t *testing.T) {
	var r reporter
	const subID = uint32(99)
	want := subTarget{sessionID: 3, exchangeID: 5, subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}}

	if _, ok := r.loadTarget(subID); ok {
		t.Fatal("unexpected hit on empty table")
	}

	r.storeTarget(subID, want)
	raw, ok := r.loadTarget(subID)
	if !ok {
		t.Fatal("Load: not found after Store")
	}
	got, ok := raw.(subTarget)
	if !ok {
		t.Fatalf("value type = %T, want subTarget", raw)
	}
	if got.sessionID != want.sessionID || got.exchangeID != want.exchangeID || got.subject.Fabric != want.subject.Fabric {
		t.Errorf("got = %+v, want %+v", got, want)
	}

	r.targetMap().Delete(subID)
	if _, ok := r.loadTarget(subID); ok {
		t.Error("entry still present after Delete")
	}
}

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
		b.reports.storeTarget(subID, subTarget{sessionID: 3, subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}})
		b.noteSubscriptionSendError(subID, "report", errors.New("send"))
		b.resetFailedUpdates(subID)
		for range sendErrorRetryLimit + 1 {
			b.noteSubscriptionSendError(subID, "report", errors.New("send"))
		}
	})
	if _, live := b.reports.loadTarget(subID); live {
		t.Error("the routing target outlived the send-error cap")
	}
	if !b.reports.locksFree() {
		t.Error("a reporter lock is still held")
	}
	if hooked.Load() != 3 {
		t.Fatalf("event hook ran %d times, want 3", hooked.Load())
	}
}
