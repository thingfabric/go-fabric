// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package mrp_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

var t0 = time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC)

// TestAckTrackerConstants asserts the three protocol constants match the
// Matter Core Spec values (locks the spec mapping against silent drift).
func TestAckTrackerConstants(t *testing.T) {
	if mrp.SecureChannelProtocolID != 0x0000 {
		t.Errorf("SecureChannelProtocolID = 0x%04X, want 0x0000", mrp.SecureChannelProtocolID)
	}
	if mrp.StandaloneAckOpcode != 0x10 {
		t.Errorf("StandaloneAckOpcode = 0x%02X, want 0x10", mrp.StandaloneAckOpcode)
	}
	if mrp.DefaultStandaloneAckDelay != 200*time.Millisecond {
		t.Errorf("DefaultStandaloneAckDelay = %v, want 200ms", mrp.DefaultStandaloneAckDelay)
	}
}

// TestAckTrackerOweAndPending verifies that a single Owe call raises
// Pending from 0 to 1.
func TestAckTrackerOweAndPending(t *testing.T) {
	tracker := mrp.NewAckTracker(0)
	if tracker.Pending() != 0 {
		t.Fatalf("Pending() = %d on fresh tracker, want 0", tracker.Pending())
	}
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 100, t0)
	if tracker.Pending() != 1 {
		t.Fatalf("Pending() = %d after Owe, want 1", tracker.Pending())
	}
}

// TestAckTrackerDischarge confirms Discharge returns true the first time
// (entry found), false the second (already removed), and Pending drops to 0.
func TestAckTrackerDischarge(t *testing.T) {
	tracker := mrp.NewAckTracker(0)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 100, t0)
	if _, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}); !ok {
		t.Fatal("Discharge(0, 1) = false on first call, want true")
	}
	if tracker.Pending() != 0 {
		t.Fatalf("Pending() = %d after Discharge, want 0", tracker.Pending())
	}
	if _, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}); ok {
		t.Fatal("Discharge(0, 1) = true on second call, want false")
	}
}

// TestAckTrackerDueWithDelay confirms that an obligation is not returned
// before the delay has elapsed but is returned (and correct) once past it.
func TestAckTrackerDueWithDelay(t *testing.T) {
	const delay = 100 * time.Millisecond
	tracker := mrp.NewAckTracker(delay)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 100, t0)

	// Before delay — nothing due.
	before := tracker.Due(t0)
	if len(before) != 0 {
		t.Fatalf("Due at t0: got %d obligations, want 0", len(before))
	}

	// Exactly at deadline — should be due now.
	after := tracker.Due(t0.Add(delay))
	if len(after) != 1 {
		t.Fatalf("Due at t0+delay: got %d obligations, want 1", len(after))
	}
	if after[0].AckCounter != 100 {
		t.Errorf("AckCounter = %d, want 100", after[0].AckCounter)
	}
}

// TestAckTrackerDueRemovesEntries drains obligations via Due and verifies
// the tracker is empty afterwards; a second Due call returns nil.
func TestAckTrackerDueRemovesEntries(t *testing.T) {
	tracker := mrp.NewAckTracker(0)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 7, Initiator: false}, 42, t0)

	first := tracker.Due(t0)
	if len(first) != 1 {
		t.Fatalf("first Due: got %d obligations, want 1", len(first))
	}
	if tracker.Pending() != 0 {
		t.Fatalf("Pending() = %d after Due, want 0", tracker.Pending())
	}
	second := tracker.Due(t0)
	if second != nil {
		t.Fatalf("second Due: got %v, want nil", second)
	}
}

// An MRP ack acknowledges one message counter, so an obligation a newer
// message on the same exchange displaces is not dropped: it is due at once
// as a standalone ack, and the new counter becomes the pending one — in
// either counter order. Mirrors chip ReliableMessageContext.cpp:158-171 at
// 043d5633 ("forcing tx of solitary ack") and matter.js
// MessageExchange.ts:568-572 at effbe2151 (sendStandaloneAckForMessage for
// the old one before taking the new one).
func TestAckTrackerOweFlushesTheDisplacedObligation(t *testing.T) {
	const delay = 50 * time.Millisecond
	for name, counters := range map[string][2]uint32{"newer": {100, 150}, "older": {150, 100}} {
		t.Run(name, func(t *testing.T) {
			tracker := mrp.NewAckTracker(delay)
			tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, datatype.MessageCounter(counters[0]), t0)
			tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, datatype.MessageCounter(counters[1]), t0)
			if tracker.Pending() != 2 {
				t.Fatalf("Pending() = %d, want 2 (the displaced one awaits its standalone ack)", tracker.Pending())
			}
			// Before the grace window ends only the displaced obligation is due.
			due := tracker.Due(t0)
			if len(due) != 1 || due[0].AckCounter != datatype.MessageCounter(counters[0]) {
				t.Fatalf("Due(t0) = %+v, want the displaced counter %d", due, counters[0])
			}
			// The exchange still owes the new counter's ack, on its own role only.
			if !tracker.Owes(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}) || tracker.Owes(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: false}) {
				t.Fatal("Owes: want the newer obligation pending for the initiator role only")
			}
			// The new counter is the pending one: a piggyback takes it.
			if c, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}); !ok || c != datatype.MessageCounter(counters[1]) {
				t.Fatalf("Discharge = %d, %v, want %d", c, ok, counters[1])
			}
			if tracker.Pending() != 0 || tracker.Owes(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}) {
				t.Fatalf("Pending() = %d after the piggyback, want 0 and nothing owed", tracker.Pending())
			}
		})
	}
}

// Owing the counter already pending (a duplicate) keeps the obligation and
// its DueAt, so the deadline does not slide forward.
func TestAckTrackerOweSameCounterKeepsTheDeadline(t *testing.T) {
	const delay = 50 * time.Millisecond
	tracker := mrp.NewAckTracker(delay)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 150, t0)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 150, t0.Add(40*time.Millisecond))
	if tracker.Pending() != 1 {
		t.Fatalf("Pending() = %d, want 1", tracker.Pending())
	}
	obligations := tracker.Due(t0.Add(delay))
	if len(obligations) != 1 || obligations[0].AckCounter != 150 {
		t.Fatalf("Due = %+v, want counter 150 at the original deadline", obligations)
	}
}

// TestAckTrackerMultipleExchangesIndependent confirms that two separate
// exchanges each keep their own obligation and that all fields survive the
// round-trip through the tracker.
func TestAckTrackerMultipleExchangesIndependent(t *testing.T) {
	tracker := mrp.NewAckTracker(0)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 100, t0)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 2, Initiator: false}, 200, t0)

	if tracker.Pending() != 2 {
		t.Fatalf("Pending() = %d, want 2", tracker.Pending())
	}

	obligations := tracker.Due(t0)
	if len(obligations) != 2 {
		t.Fatalf("Due: got %d obligations, want 2", len(obligations))
	}

	// Build a map for order-independent assertion.
	byExchange := make(map[uint16]mrp.AckObligation, 2)
	for _, obl := range obligations {
		byExchange[uint16(obl.ExchangeID)] = obl
	}

	obl1, ok1 := byExchange[1]
	if !ok1 {
		t.Fatal("no obligation for ExchangeID 1")
	}
	if obl1.AckCounter != 100 {
		t.Errorf("ExchangeID 1: AckCounter = %d, want 100", obl1.AckCounter)
	}
	if !obl1.Initiator {
		t.Error("ExchangeID 1: Initiator = false, want true")
	}

	obl2, ok2 := byExchange[2]
	if !ok2 {
		t.Fatal("no obligation for ExchangeID 2")
	}
	if obl2.AckCounter != 200 {
		t.Errorf("ExchangeID 2: AckCounter = %d, want 200", obl2.AckCounter)
	}
	if obl2.Initiator {
		t.Error("ExchangeID 2: Initiator = true, want false")
	}
}

// TestAckTrackerSessionScopedExchangeCollision verifies that two sessions
// sharing the same exchange ID keep fully independent obligations. Exchange
// IDs are picked independently by every peer, so a bare-exchange key would
// let a second controller (or a fresh CASE session replacing an old one)
// silently clobber or discharge the first controller's pending obligation.
// matter.js looks an exchange up under its session
// (#exchanges, packages/protocol/src/protocol/ExchangeManager.ts:400): the session is part
// of the exchange's identity.
func TestAckTrackerSessionScopedExchangeCollision(t *testing.T) {
	tracker := mrp.NewAckTracker(0)
	const exch = uint16(5)
	tracker.Owe(mrp.ExchangeKey{SessionID: 10, ExchangeID: datatype.ExchangeID(exch), Initiator: true}, 111, t0)
	tracker.Owe(mrp.ExchangeKey{SessionID: 20, ExchangeID: datatype.ExchangeID(exch), Initiator: false}, 222, t0)

	if got := tracker.Pending(); got != 2 {
		t.Fatalf("Pending() = %d after two sessions on the same exchange, want 2", got)
	}

	// Discharging session 10's obligation must not touch session 20's.
	if _, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: 10, ExchangeID: datatype.ExchangeID(exch), Initiator: true}); !ok {
		t.Fatal("Discharge(10, 5) = false, want true (obligation existed)")
	}
	if got := tracker.Pending(); got != 1 {
		t.Fatalf("Pending() = %d after Discharge(10, 5), want 1 (session 20 must survive)", got)
	}

	// Discharge on the surviving session returns its own counter,
	// not session 10's (already-discharged) one.
	counter, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: 20, ExchangeID: datatype.ExchangeID(exch), Initiator: false})
	if !ok {
		t.Fatal("Discharge(20, 5) = (_, false), want (_, true)")
	}
	if counter != 222 {
		t.Errorf("Discharge(20, 5) counter = %d, want 222 (session 20's own counter)", counter)
	}
	if got := tracker.Pending(); got != 0 {
		t.Fatalf("Pending() = %d after both sessions discharged, want 0", got)
	}
}

// TestAckTrackerExpediteDue verifies that ExpediteDue rewrites a pending
// obligation's DueAt to immediately-due without waiting out the piggyback
// grace delay, and that it reports false for a (session, exchange) pair with
// no pending obligation. Mirrors matter.js MessageExchange.ts:514-524 at
// effbe2151, where a duplicate that requires an acknowledgement gets a
// standalone one without delay, unless a retransmission of the pending
// message, which carries it, goes out instead.
func TestAckTrackerExpediteDue(t *testing.T) {
	const delay = 200 * time.Millisecond
	tracker := mrp.NewAckTracker(delay)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 100, t0)

	// Grace window has not elapsed yet — nothing due.
	if got := tracker.Due(t0); len(got) != 0 {
		t.Fatalf("Due at t0 before ExpediteDue: got %d obligations, want 0", len(got))
	}

	if !tracker.ExpediteDue(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}) {
		t.Fatal("ExpediteDue(0, 1) = false, want true (obligation existed)")
	}

	// Still evaluated at t0 (the grace window has NOT elapsed by wall-clock
	// time) — the obligation must be due anyway because ExpediteDue zeroed
	// its DueAt.
	obligations := tracker.Due(t0)
	if len(obligations) != 1 {
		t.Fatalf("Due at t0 after ExpediteDue: got %d obligations, want 1", len(obligations))
	}
	if obligations[0].AckCounter != 100 {
		t.Errorf("AckCounter = %d, want 100", obligations[0].AckCounter)
	}

	// Unknown (session, exchange) pair — no obligation to expedite.
	if tracker.ExpediteDue(mrp.ExchangeKey{SessionID: 0, ExchangeID: 999, Initiator: true}) {
		t.Error("ExpediteDue(0, 999) = true, want false (no obligation exists)")
	}
}

// TestAckTrackerRoleScopedExchangeCollision verifies that a peer-opened
// and a bridge-opened exchange carrying the SAME id on the SAME session
// keep independent obligations. Both kinds are live at once — an ongoing
// subscription report runs on a bridge-opened exchange while the
// controller drives its own requests on peer-opened ones — and with the
// role missing from the key the second Owe overwrites the first, so one
// peer's reliable message never gets its StandaloneAck and retransmits
// to its cap. Mirrors matter.js ExchangeManager.ts:171 at effbe2151, which
// ORs 0x10000 into the key of an initiated exchange because a received
// one can carry the same id.
func TestAckTrackerRoleScopedExchangeCollision(t *testing.T) {
	tracker := mrp.NewAckTracker(0)
	const (
		sess = uint16(3)
		exch = uint16(5)
	)
	tracker.Owe(mrp.ExchangeKey{SessionID: datatype.SessionID(sess), ExchangeID: datatype.ExchangeID(exch), Initiator: true}, 111, t0)  // exchange the bridge opened
	tracker.Owe(mrp.ExchangeKey{SessionID: datatype.SessionID(sess), ExchangeID: datatype.ExchangeID(exch), Initiator: false}, 222, t0) // exchange the peer opened

	if got := tracker.Pending(); got != 2 {
		t.Fatalf("Pending() = %d for both roles on one (session, exchange), want 2", got)
	}

	// Each obligation carries its own role onto the standalone ACK.
	due := tracker.Due(t0)
	if len(due) != 2 {
		t.Fatalf("Due() = %d obligations, want 2", len(due))
	}
	roles := map[bool]uint32{}
	for _, obl := range due {
		roles[obl.Initiator] = uint32(obl.AckCounter)
	}
	if roles[true] != 111 || roles[false] != 222 {
		t.Fatalf("obligations by role = %v, want {true:111, false:222}", roles)
	}

	// Discharging one role must leave the other intact.
	tracker.Owe(mrp.ExchangeKey{SessionID: datatype.SessionID(sess), ExchangeID: datatype.ExchangeID(exch), Initiator: true}, 333, t0)
	tracker.Owe(mrp.ExchangeKey{SessionID: datatype.SessionID(sess), ExchangeID: datatype.ExchangeID(exch), Initiator: false}, 444, t0)
	if _, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: datatype.SessionID(sess), ExchangeID: datatype.ExchangeID(exch), Initiator: true}); !ok {
		t.Fatal("Discharge(role=initiator) = false, want true")
	}
	counter, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: datatype.SessionID(sess), ExchangeID: datatype.ExchangeID(exch), Initiator: false})
	if !ok || counter != 444 {
		t.Fatalf("Discharge(role=responder) = (%d, %v), want (444, true)", counter, ok)
	}
}

// TestAckTrackerNextDue: the earliest obligation's time, at once for a
// displaced or an expedited one, none without one.
func TestAckTrackerNextDue(t *testing.T) {
	t.Parallel()
	tr := mrp.NewAckTracker(200 * time.Millisecond)
	start := time.Unix(1000, 0)
	want := func(step string, at time.Time, ok bool) {
		t.Helper()
		if gotAt, gotOK := tr.NextDue(); gotOK != ok || !gotAt.Equal(at) {
			t.Errorf("%s: %v, %v; want %v, %v", step, gotAt, gotOK, at, ok)
		}
	}
	want("nothing owed", time.Time{}, false)
	first, second := mrp.ExchangeKey{SessionID: 1, ExchangeID: 1}, mrp.ExchangeKey{SessionID: 1, ExchangeID: 2}
	tr.Owe(second, 7, start.Add(time.Second))
	tr.Owe(first, 5, start)
	want("two owed", start.Add(200*time.Millisecond), true)
	tr.Discharge(first)
	want("the first discharged", start.Add(1200*time.Millisecond), true)
	tr.ExpediteDue(second)
	want("expedited", time.Time{}, true)
	tr.Discharge(second)
	tr.Owe(first, 5, start)
	tr.Owe(first, 6, start)
	want("one displaced", time.Time{}, true)
	tr.Due(start)
	want("the displaced one handed out", start.Add(200*time.Millisecond), true)
}
