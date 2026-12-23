// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

import (
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

func mustStake(t *testing.T, m *Manager) Stake {
	t.Helper()
	s, err := m.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustHold(t *testing.T, m *Manager) Stake {
	t.Helper()
	s := mustStake(t, m)
	if err := m.HoldStake(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestHeldIDIsNoSession: an id held for another table's session is taken
// and nothing else: no lookup, count, close or sweep of the manager answers
// for it or takes it away, no install gets it, and only its release frees
// it.
func TestHeldIDIsNoSession(t *testing.T) {
	t.Parallel()
	m, clk := newEstablishingManager(t)
	var closed []datatype.SessionID
	m.OnSessionClose(func(id datatype.SessionID) { closed = append(closed, id) })
	s := mustHold(t, m)
	if !m.EstablishHeld(s, HeldSession{FabricIndex: 1, PeerNodeID: 0x22}) {
		t.Fatal("EstablishHeld of a held stake = false")
	}
	if _, err := m.Get(s.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("Get: %v, want ErrSessionNotFound", err)
	}
	if n, ids := m.Active(), m.SessionIDsForPeer(1, 0x22); n != 0 || len(ids) != 0 || len(m.Sessions()) != 0 || len(m.SessionCounts()) != 0 {
		t.Errorf("Active %d, SessionIDsForPeer %v, Sessions %v, SessionCounts %v; want none", n, ids, m.Sessions(), m.SessionCounts())
	}
	if _, ok := m.NewestSessionForPeer(1, 0x22, nil); ok {
		t.Error("NewestSessionForPeer returned the held id")
	}
	if occ := m.Occupancy(); occ.Held != 1 || occ.Live != 0 || occ.Reserved != 0 || occ.Free() != SessionIDSpace-1 {
		t.Errorf("Occupancy %+v, %d free; want one held", occ, occ.Free())
	}
	if _, err := m.OpenFromPase(s, PASESession{LocalNodeID: 1, PeerNodeID: 2, PeerSessionID: 3, SharedSecret: make([]byte, 32)}); !errors.Is(err, ErrStakeLost) {
		t.Errorf("an install under the held id: %v, want ErrStakeLost", err)
	}

	if err := m.Close(s.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("Close: %v, want ErrSessionNotFound", err)
	}
	m.CloseFabric(0)
	m.CloseFabric(1)
	m.CloseFabricExcept(0, 0)
	m.ClosePASESessions()
	m.ClosePeerLostBefore(1, 0x22, m.RegistrationCount()+1)
	clk.Advance(2 * PlaceholderIDTTL)
	m.reapIdle(time.Minute)
	if n := m.CloseAllGraceful(time.Time{}); n != 0 {
		t.Errorf("CloseAllGraceful closed %d", n)
	}
	if m.Occupancy().Held != 1 || len(closed) != 0 {
		t.Fatalf("held %d, closes announced %v; want the id still held and none", m.Occupancy().Held, closed)
	}

	m.ReleaseStake(s)
	if occ := m.Occupancy(); occ != (SessionTableOccupancy{Capacity: SessionIDSpace}) {
		t.Errorf("Occupancy after the release %+v", occ)
	}
	if err := m.HoldStake(s); !errors.Is(err, ErrStakeLost) {
		t.Errorf("HoldStake after the release: %v, want ErrStakeLost", err)
	}
	if m.EstablishHeld(s, HeldSession{FabricIndex: 1, PeerNodeID: 0x22}) {
		t.Error("EstablishHeld after the release = true")
	}
}

// TestHeldIDOutlivesAFullTable: with every id taken the allocator takes back
// a stake, never a held id, and the ids handed out never repeat a held one.
func TestHeldIDOutlivesAFullTable(t *testing.T) {
	t.Parallel()
	m := NewManager()
	held := map[datatype.SessionID]bool{}
	for i := range SessionIDSpace {
		s := mustStake(t, m)
		if i%1000 == 0 {
			if err := m.HoldStake(s); err != nil {
				t.Fatal(err)
			}
			held[s.ID] = true
		}
	}
	for range SessionIDSpace {
		if s := mustStake(t, m); held[s.ID] {
			t.Fatalf("a full table gave out id %d, which is held", s.ID)
		}
	}
	if occ := m.Occupancy(); occ.Held != len(held) || occ.Free() != 0 {
		t.Fatalf("Occupancy %+v, want %d held", occ, len(held))
	}
}

// TestSupersessionAcrossTables: a session another table keeps supersedes
// and is superseded as one of this manager's, by the same rule — the same
// fabric and peer node with equal CATs, whoever opened either. Mirrors
// matter.js packages/protocol/src/session/SessionManager.ts:1233-1250 at
// effbe2151 (supersedes: "The role does not matter").
func TestSupersessionAcrossTables(t *testing.T) {
	t.Parallel()
	type pair struct{ older, newer datatype.SessionID }
	setup := func(t *testing.T) (*Manager, *[]pair) {
		t.Helper()
		m, _ := newEstablishingManager(t)
		var got []pair
		m.OnSessionSuperseded(func(older, newer datatype.SessionID) { got = append(got, pair{older, newer}) })
		return m, &got
	}
	open := func(t *testing.T, m *Manager, fabric datatype.FabricIndex, peer datatype.NodeID, cats ...uint32) *Entry {
		t.Helper()
		e, err := openStaked(m, mustStake(t, m), fabric, 0x11, peer, 1, cats, closeParityKeys(1))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	t.Run("the held session is the newer", func(t *testing.T) {
		t.Parallel()
		m, got := setup(t)
		own := open(t, m, 1, 0x22, 7, 8)
		other := mustHold(t, m)
		m.EstablishHeld(other, HeldSession{FabricIndex: 1, PeerNodeID: 0x22, PeerCATs: []uint32{8, 7, 7}})
		if want := []pair{{own.SessionID(), other.ID}}; !slices.Equal(*got, want) {
			t.Fatalf("superseded %v, want %v", *got, want)
		}
		if m.EstablishHeld(other, HeldSession{FabricIndex: 1, PeerNodeID: 0x22}) || len(*got) != 1 {
			t.Fatalf("a second establishment counted: %v", *got)
		}
	})
	t.Run("the held session is the older", func(t *testing.T) {
		t.Parallel()
		m, got := setup(t)
		other := mustHold(t, m)
		m.EstablishHeld(other, HeldSession{FabricIndex: 1, PeerNodeID: 0x22})
		own := open(t, m, 1, 0x22)
		if want := []pair{{other.ID, own.SessionID()}}; !slices.Equal(*got, want) {
			t.Fatalf("superseded %v, want %v", *got, want)
		}
	})
	t.Run("two held sessions", func(t *testing.T) {
		t.Parallel()
		m, got := setup(t)
		first, second := mustHold(t, m), mustHold(t, m)
		m.EstablishHeld(first, HeldSession{FabricIndex: 1, PeerNodeID: 0x22})
		m.EstablishHeld(second, HeldSession{FabricIndex: 1, PeerNodeID: 0x22})
		if want := []pair{{first.ID, second.ID}}; !slices.Equal(*got, want) {
			t.Fatalf("superseded %v, want %v", *got, want)
		}
	})
	t.Run("another subject", func(t *testing.T) {
		t.Parallel()
		m, got := setup(t)
		open(t, m, 1, 0x22, 7)
		open(t, m, 2, 0x22)
		open(t, m, 1, 0x23)
		for _, subject := range []HeldSession{
			{FabricIndex: 1, PeerNodeID: 0x22},                           // other CATs
			{FabricIndex: 1, PeerNodeID: 0x22, PeerCATs: []uint32{7, 8}}, // more CATs
			{FabricIndex: 3, PeerNodeID: 0x22},
			{FabricIndex: 1, PeerNodeID: 0x24},
		} {
			if !m.EstablishHeld(mustHold(t, m), subject) {
				t.Fatalf("%+v not established", subject)
			}
		}
		for _, subject := range []HeldSession{{PeerNodeID: 0x22}, {FabricIndex: 0xFF, PeerNodeID: 0x22}, {FabricIndex: 1}} {
			if m.EstablishHeld(mustHold(t, m), subject) {
				t.Errorf("%+v names no CASE subject and was established", subject)
			}
		}
		if len(*got) != 0 {
			t.Fatalf("superseded %v, want none", *got)
		}
	})
	t.Run("not before it is established, nor once released", func(t *testing.T) {
		t.Parallel()
		m, got := setup(t)
		waiting, gone := mustHold(t, m), mustHold(t, m)
		m.EstablishHeld(gone, HeldSession{FabricIndex: 1, PeerNodeID: 0x22})
		m.ReleaseStake(gone)
		open(t, m, 1, 0x22)
		if len(*got) != 0 {
			t.Fatalf("superseded %v, want none (%d waits for its handshake)", *got, waiting.ID)
		}
	})
}
