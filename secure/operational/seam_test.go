// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestSessionSeamOpenAtInstallsUnderTheChosenID: the fixture install puts
// the session under the id it names, responder and initiator alike, and
// refuses a nil manager (decision 160).
func TestSessionSeamOpenAtInstallsUnderTheChosenID(t *testing.T) {
	t.Parallel()
	m := NewManager(newMinimalFakeStore())
	for i, initiator := range []bool{false, true} {
		id := uint16(0x0A01 + i)
		e, err := openAt(m, datatype.SessionID(id), initiator, 1, 0x10, 0x20, 0x2000, nil, closeParityKeys(byte(i)))
		if err != nil {
			t.Fatalf("OpenAt(%#x, initiator %t): %v", id, initiator, err)
		}
		if e.sessionID != datatype.SessionID(id) || e.isInitiator != initiator {
			t.Fatalf("OpenAt(%#x, initiator %t) = %+v, want an entry under the id with that role", id, initiator, e)
		}
		if cur, err := m.Get(datatype.SessionID(id)); err != nil || cur != e {
			t.Fatalf("Get(%#x) = (%p, %v), want the installed entry", id, cur, err)
		}
	}
	if _, err := openAt(nil, 1, false, 1, 0x10, 0x20, 0x2000, nil, closeParityKeys(9)); err == nil {
		t.Fatal("OpenAt with a nil manager succeeded")
	}
}

// TestManagerCloseEntryClosesOnlyThatEntry: the close of an entry takes
// it while it holds its id, and leaves alone a session or a stake that
// holds that id by then (decision 159, Fable Q1 record).
func TestManagerCloseEntryClosesOnlyThatEntry(t *testing.T) {
	t.Parallel()
	m := NewManager(newMinimalFakeStore())
	var closed closedIDs
	m.OnSessionClose(closed.add)
	s, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}
	e, err := openStaked(m, s, 1, 0x10, 0x20, 0x2000, nil, closeParityKeys(1))
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if !m.CloseEntry(e) {
		t.Fatal("CloseEntry of the installed entry closed nothing")
	}
	if ids := closed.snapshot(); len(ids) != 1 || ids[0] != e.sessionID {
		t.Fatalf("closed %v, want [%d]", ids, e.sessionID)
	}
	if m.CloseEntry(e) {
		t.Fatal("a second CloseEntry of the same entry closed something")
	}

	// The id held by another session now: the stale entry closes nothing.
	got, err := openAt(m, e.sessionID, false, 1, 0x10, 0x21, 0x2001, nil, closeParityKeys(2))
	if err != nil {
		t.Fatalf("OpenAt: %v", err)
	}
	if m.CloseEntry(e) {
		t.Fatal("CloseEntry of a closed entry closed the session that holds its id now")
	}
	if cur, err := m.Get(e.sessionID); err != nil || cur != got {
		t.Fatalf("Get(%d) = (%p, %v), want the other session", e.sessionID, cur, err)
	}
	if m.CloseEntry(nil) {
		t.Fatal("CloseEntry of a nil entry closed something")
	}
}
