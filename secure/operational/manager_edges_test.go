// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestObserversNil: a nil observer registers nothing, and its stop is
// callable; the session that follows opens and closes as without it.
func TestObserversNil(t *testing.T) {
	t.Parallel()
	m := NewManager()
	stops := []func(){m.OnPeerGone(nil), m.OnSessionEvicted(nil), m.OnSessionSuperseded(nil)}
	open := make([]*Entry, 0, 2)
	for i := range 2 {
		s, err := m.AllocateStake()
		if err != nil {
			t.Fatal(err)
		}
		e, err := openStaked(m, s, 1, 0x10, 0x20, 0x2000, nil, closeParityKeys(byte(i)))
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, e)
	}
	for _, e := range open {
		if !m.CloseEntry(e) {
			t.Error("the session was closed before")
		}
	}
	for _, stop := range stops {
		stop()
	}
}

// TestSessionTableOccupancyFree: the free ids are what the holders leave,
// never fewer than none.
func TestSessionTableOccupancyFree(t *testing.T) {
	t.Parallel()
	for occ, want := range map[SessionTableOccupancy]int{
		{Capacity: 10, Live: 3, Reserved: 2, Held: 1}: 4,
		{Capacity: 2, Live: 2, Held: 1}:               0,
	} {
		if got := occ.Free(); got != want {
			t.Errorf("%+v: %d free, want %d", occ, got, want)
		}
	}
}

// TestCompleteEstablishmentWithoutAnEntry: there is no session to establish.
func TestCompleteEstablishmentWithoutAnEntry(t *testing.T) {
	t.Parallel()
	if NewManager().CompleteEstablishment(nil) {
		t.Error("nothing was established")
	}
}

// TestNewestSessionOfTheSameInstant: of two sessions active at the same
// instant the one with the higher id is the newest.
func TestNewestSessionOfTheSameInstant(t *testing.T) {
	t.Parallel()
	m := NewManager()
	var highest datatype.SessionID
	for i := range 3 {
		s, err := m.AllocateStake()
		if err != nil {
			t.Fatal(err)
		}
		e, err := openStaked(m, s, 1, 0x10, 0x20, 0x2000, nil, closeParityKeys(byte(i)))
		if err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		e.lastPeerActivityMono = 0
		e.mu.Unlock()
		highest = max(highest, s.ID)
	}
	if id, ok := m.NewestSessionForPeer(1, 0x20, nil); !ok || id != highest {
		t.Errorf("newest %d, %t; want %d", id, ok, highest)
	}
}
