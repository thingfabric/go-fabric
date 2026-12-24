// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package btp

import (
	"sync"
	"testing"
)

// The first case of matter.js
// packages/nodejs-ble/test/BlenoBleServerTest.ts at effbe2151, run against
// Accept (the peripheral's GATT server; the fakes of
// accept_parity_matterjs_test.go stand in for Bleno). Its second case,
// "stays open and reports the error when writing the handshake response
// fails", is not ported: Accept drops such a connection
// (BD-Matter-BTP-HandshakeTimerFromAccept).

// btpEvents records the events Accept reports.
type btpEvents struct {
	mu     sync.Mutex
	events []Event
}

func (r *btpEvents) ObserveBTP(e Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *btpEvents) closed() []CloseReason {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []CloseReason
	for i := range r.events {
		if r.events[i].Kind == EventClosed {
			out = append(out, r.events[i].Reason)
		}
	}
	return out
}

// TestBlenoBleServerClosesOnHandshakeWithoutSharedVersionParityMatterJS:
// "closes and reports the error when a handshake request shares no BTP
// version" (BlenoBleServerTest.ts:69-80). A handshake request naming only
// version 5 (656c05000000b90006) and the C2 subscription after it answer
// nothing, open no session and drop the connection once; the end is
// reported as the incompatible version.
func TestBlenoBleServerClosesOnHandshakeWithoutSharedVersionParityMatterJS(t *testing.T) {
	f, o, rec := newFakeGATT(), &opened{}, &btpEvents{}
	if err := Accept(f, o.open, Options{TimeSource: newFakeClock(), Observer: rec}); err != nil {
		t.Fatal(err)
	}
	f.write(unhex(t, "656c05000000b90006"))
	f.subscribe(MaximumATTMTU)
	if n := len(f.indicated()); n != 0 {
		t.Fatalf("%d indications, want none: a rejected handshake must not be answered", n)
	}
	if o.count() != 0 {
		t.Fatal("a handshake without a shared version opened a session")
	}
	f.mu.Lock()
	disconnects := f.disconnects
	f.mu.Unlock()
	if disconnects != 1 || !f.isGone() {
		t.Fatalf("disconnects = %d, gone = %v; want the connection dropped once", disconnects, f.isGone())
	}
	if got := rec.closed(); len(got) != 1 || got[0] != CloseIncompatibleVersions {
		t.Fatalf("closed events = %v, want one %q", got, CloseIncompatibleVersions)
	}
}
