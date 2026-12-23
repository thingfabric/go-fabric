// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

import (
	"errors"
	"slices"
	"testing"
)

// TestOpenEstablishingAndComplete: the public install of a responder
// session establishing puts it under its stake's id, out of the listing
// until CompleteEstablishment establishes it once; a released stake
// installs nothing (ErrStakeLost), and a session closed while it was
// establishing never becomes established (matter.js NodeSession.ts:241-251).
func TestOpenEstablishingAndComplete(t *testing.T) {
	t.Parallel()
	m := NewManager()
	s, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}
	e, err := m.OpenEstablishing(s, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x20, PeerSessionID: 0x2000, Keys: closeParityKeys(1)})
	if err != nil {
		t.Fatalf("OpenEstablishing: %v", err)
	}
	if e.sessionID != s.ID {
		t.Fatalf("OpenEstablishing installed under %#x, want the stake's id %#x", e.sessionID, s.ID)
	}
	m.mu.Lock()
	establishing := e.establishing
	m.mu.Unlock()
	if !establishing {
		t.Fatal("OpenEstablishing's install is not establishing")
	}
	if slices.ContainsFunc(m.Sessions(), func(i SessionInfo) bool { return i.SessionID == e.sessionID }) {
		t.Fatal("an establishing session is listed")
	}
	if !m.CompleteEstablishment(e) {
		t.Fatal("CompleteEstablishment of the establishing entry completed nothing")
	}
	m.mu.Lock()
	establishing = e.establishing
	m.mu.Unlock()
	if establishing {
		t.Fatal("the entry is still establishing after its completion")
	}
	if !slices.ContainsFunc(m.Sessions(), func(i SessionInfo) bool { return i.SessionID == e.sessionID }) {
		t.Fatal("the established session is not listed")
	}

	lost, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}
	m.ReleaseStake(lost)
	if _, err := m.OpenEstablishing(lost, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x21, PeerSessionID: 0x2001, Keys: closeParityKeys(2)}); !errors.Is(err, ErrStakeLost) {
		t.Fatalf("OpenEstablishing under a released stake: %v, want ErrStakeLost", err)
	}

	closing, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}
	c, err := m.OpenEstablishing(closing, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x22, PeerSessionID: 0x2002, Keys: closeParityKeys(3)})
	if err != nil {
		t.Fatalf("OpenEstablishing: %v", err)
	}
	if !m.CloseEntry(c) {
		t.Fatal("CloseEntry of the establishing entry closed nothing")
	}
	if m.CompleteEstablishment(c) {
		t.Fatal("CompleteEstablishment of a session closed while establishing = true")
	}
}

// TestEntryPeerReadings: the readings of what the peer stated and when it
// was last heard; an entry that never carried a peer reports no activity.
func TestEntryPeerReadings(t *testing.T) {
	t.Parallel()
	e := &Entry{}
	if idle, active, threshold := e.PeerMRPIntervals(); idle != 0 || active != 0 || threshold != 0 {
		t.Fatalf("PeerMRPIntervals of a bare entry = %d, %d, %d, want zeros", idle, active, threshold)
	}
	if _, ok := e.LastPeerActivityMonotonic(); ok {
		t.Fatal("LastPeerActivityMonotonic of an entry without a peer reported activity")
	}
}
