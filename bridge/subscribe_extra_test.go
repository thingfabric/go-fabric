// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// White-box tests for resolveSessionFabric, SubscriptionReporter,
// and reportEventsWith. Lives in package bridge to access
// unexported methods.

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/channel"
)

// fabricResolvingLookup implements both SessionLookup and
// SessionDescriptorResolver, describing each session of its map as a CASE
// session on that fabric.
type fabricResolvingLookup struct {
	fabricMap map[datatype.SessionID]uint8
}

func (f fabricResolvingLookup) Lookup(_ datatype.SessionID) (*channel.Session, bool) {
	return nil, false
}

func (f fabricResolvingLookup) DescriptorFor(sessionID datatype.SessionID) (SessionDescriptor, bool) {
	idx, ok := f.fabricMap[sessionID]
	return SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(idx)}, ok
}

// ─── resolveSessionFabric ────────────────────────────────────────────────────

func TestResolveSessionFabric_ZeroSessionID_ReturnsZero(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		if idx := b.resolveSessionFabric(0); idx != 0 {
			t.Errorf("sessionID=0: want 0, got %d", idx)
		}
	})
}

// TestResolveSessionFabric_NoResolver_IsUnresolvable pins review 2026-11
// W2-sec-03: a session whose fabric the bridge cannot name is
// FabricIndexUnresolvable — denied by the ACL gates — whether or not an ACL
// lister is attached, never 0.
func TestResolveSessionFabric_NoResolver_IsUnresolvable(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// noopSessionLookup does not implement SessionDescriptorResolver.
		b.AttachSessionLookup(nil) // revert to noop
		if idx := b.resolveSessionFabric(7); idx != endpointpkg.FabricIndexUnresolvable {
			t.Errorf("noop lookup: want FabricIndexUnresolvable, got %d", idx)
		}
	})
}

func TestResolveSessionFabric_WithResolver_ReturnsCorrectFabric(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachSessionLookup(fabricResolvingLookup{
			fabricMap: map[datatype.SessionID]uint8{5: 3},
		})
		if idx := b.resolveSessionFabric(5); idx != 3 {
			t.Errorf("sessionID=5: want fabricIndex=3, got %d", idx)
		}
	})
}

// TestResolveSessionFabric_WithResolver_UnknownSession_IsUnresolvable pins
// the low of the F1 read (notes/review/fact-f1-f3.md §2): a wired resolver
// that does not know the session leaves its fabric unknown,
// FabricIndexUnresolvable, not 0 — which would read as "PASE before
// AddNOC".
func TestResolveSessionFabric_WithResolver_UnknownSession_IsUnresolvable(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachSessionLookup(fabricResolvingLookup{
			fabricMap: map[datatype.SessionID]uint8{5: 3},
		})
		if idx := b.resolveSessionFabric(99); idx != endpointpkg.FabricIndexUnresolvable {
			t.Errorf("unknown sessionID: want FabricIndexUnresolvable, got %d", idx)
		}
	})
}

// ─── reportEventsWith ────────────────────────────────────────────────────────

// TestReportEventsWith_NilSub_IsNoop verifies that calling
// reportEventsWith with a nil subscription returns without panicking.
func TestReportEventsWith_NilSub_IsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// nil sub → early return
		b.reportEventsWith(context.Background(), nil, nil, noDuePaths)
	})
}

// TestReportEventsWith_EmptyEvents_IsNoop verifies that an empty
// event list returns early without panicking.
func TestReportEventsWith_EmptyEvents_IsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// non-nil sub, empty events → early return
		b.reportEventsWith(context.Background(), &subscription.Subscription{}, nil, noDuePaths)
	})
}

// TestReportEventsWith_UnknownSubID_IsNoop verifies that when the
// subTarget is not registered, the function returns silently.
func TestReportEventsWith_UnknownSubID_IsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// Sub ID not in subTargets → Load returns ok=false → return
		b.reportEventsWith(context.Background(), &subscription.Subscription{ID: 99999},
			[]im.EventReport{{Path: im.ConcreteEventPath{Endpoint: 1}}}, noDuePaths)
	})
}

// ─── releaseReportCounter ───────────────────────────────────────────────────

// ─── reportSubscription ──────────────────────────────────────────────────────

// TestReportSubscription_NilSub_IsNoop verifies that nil sub returns early.
func TestReportSubscription_NilSub_IsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.reportSubscription(context.Background(), nil, nil)
	})
}

// TestReportSubscription_UnknownSubID_IsNoop verifies that missing
// subTarget returns early.
func TestReportSubscription_UnknownSubID_IsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.reportSubscription(context.Background(), &subscription.Subscription{ID: 77777},
			[]im.ConcreteAttributePath{{Endpoint: 0, HasEndpoint: true}})
	})
}

// ─── noteReportUndelivered ──────────────────────────────────────────────────

// TestNoteReportUndelivered_WrongType_IsNoop verifies that if the
// stored value is not an *owedReport (wrong type assertion), the function
// returns without panicking.
func TestNoteReportUndelivered_WrongType_IsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// Store a string instead of *owedReport to force the type-assertion failure.
		b.reports.counterOwnerMap().Store(reportCounterKey(0, 55), "not-an-owed-report")
		b.noteReportUndelivered(0, 55)
	})
}

// TestNoteReportUndelivered_ZeroSubID_IsNoop verifies that a stored
// subID of 0 counts nothing and leaves no entry.
func TestNoteReportUndelivered_ZeroSubID_IsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.reports.counterOwnerMap().Store(reportCounterKey(0, 66), &owedReport{})
		b.noteReportUndelivered(0, 66)
		// entry must be gone
		if _, ok := b.reports.counterOwnerMap().Load(reportCounterKey(0, 66)); ok {
			t.Error("reportCounterOwner still has entry after noteReportUndelivered with subID=0")
		}
		if _, ok := b.reports.sendErrorCountMap().Load(uint32(0)); ok {
			t.Error("a failed update counted against subscription 0")
		}
	})
}

// TestReleaseReportCounter_ZeroIsNoop verifies that calling
// releaseReportCounter(0) is a no-op and does not panic.
func TestReleaseReportCounter_ZeroIsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// Pre-store something to confirm nothing is deleted for counter=0.
		b.reports.counterOwnerMap().Store(reportCounterKey(0, 1), &owedReport{subID: 42})
		b.releaseReportCounter(0, 0) // must not panic, must not touch counter=1
		if _, ok := b.reports.counterOwnerMap().Load(reportCounterKey(0, 1)); !ok {
			t.Error("releaseReportCounter(0) deleted an unrelated counter entry")
		}
	})
}

// TestReleaseReportCounter_NonZeroDeletesEntry verifies that a non-zero
// counter is deleted from the map.
func TestReleaseReportCounter_NonZeroDeletesEntry(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.reports.counterOwnerMap().Store(reportCounterKey(0, 99), &owedReport{subID: 7})
		b.releaseReportCounter(0, 99)
		if _, ok := b.reports.counterOwnerMap().Load(reportCounterKey(0, 99)); ok {
			t.Error("releaseReportCounter(99): entry still present, expected deleted")
		}
	})
}

// noDuePaths hands no attribute path to [Bridge.reportEventsWith].
func noDuePaths() []im.ConcreteAttributePath { return nil }
