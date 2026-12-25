// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

import (
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
)

// TestAllocateIDAtAFullTableOfLiveSessionsClosesTheLeastRecentlyActive: when
// live sessions hold every id — one fabric's administrator can open them for
// as many node ids as it issues NOCs — a handshake still gets an id: the
// least recently active session is closed and its id reused, as matter.js
// does (packages/protocol/src/session/SessionManager.ts:637-644,
// findOldestInactiveSession :610-618, #leastRecentlyUsedSession :599-608
// at effbe2151). Every session here is one fabric's; among several
// fabrics the choice is BD-chip-SessionEvictionFabricFirst's (next test).
func TestAllocateIDAtAFullTableOfLiveSessionsClosesTheLeastRecentlyActive(t *testing.T) {
	t.Parallel()
	m := NewManager()
	keys := lifecycleKeys(1)
	sess, err := channel.New(channel.Config{EncryptKey: keys.R2IKey[:], DecryptKey: keys.I2RKey[:], LocalNodeID: 1, PeerNodeID: 2})
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu     sync.Mutex
		closed []uint16
	)
	m.OnSessionClose(func(id datatype.SessionID) {
		mu.Lock()
		closed = append(closed, uint16(id))
		mu.Unlock()
	})
	const leastRecent = uint16(42)
	base := time.Now()
	m.mu.Lock()
	for n := range uint16(SessionIDSpace) {
		id := n + 1
		mono := 10 * time.Second
		if id == leastRecent {
			mono = time.Second
		}
		m.sessions[datatype.SessionID(id)] = &Entry{
			sessionID: datatype.SessionID(id), fabricIndex: 1, session: sess,
			lastActivity: base, lastActivityMono: mono, createdAt: base,
		}
	}
	m.mu.Unlock()

	stake, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake with every id held by a live session: %v, want the least recently active session's id", err)
	}
	if stake.ID != datatype.SessionID(leastRecent) {
		t.Fatalf("AllocateStake = %d, want %d (the least recently active session)", stake.ID, leastRecent)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(closed) != 1 || closed[0] != leastRecent {
		t.Fatalf("sessions closed = %v, want [%d]", closed, leastRecent)
	}
}

// TestAllocateIDAtAFullTableEvictsInsideTheFabricHoldingTheMost: when
// live sessions hold every id, the session closed for the new handshake
// is taken from the fabric that holds the most sessions — the least
// recently active of that fabric — so one fabric's administrator who
// fills the id space with busy sessions evicts its own, not another
// fabric's idle ones. Fabric 2 holds a few sessions, one of them the
// least recently active of the whole table; fabric 1 holds the rest. The
// id comes from fabric 1, and fabric 2 loses nothing.
func TestAllocateIDAtAFullTableEvictsInsideTheFabricHoldingTheMost(t *testing.T) {
	t.Parallel()
	m := NewManager()
	keys := lifecycleKeys(1)
	sess, err := channel.New(channel.Config{EncryptKey: keys.R2IKey[:], DecryptKey: keys.I2RKey[:], LocalNodeID: 1, PeerNodeID: 2})
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu     sync.Mutex
		closed []uint16
	)
	m.OnSessionClose(func(id datatype.SessionID) {
		mu.Lock()
		closed = append(closed, uint16(id))
		mu.Unlock()
	})
	const (
		victimIdle      = uint16(7)   // fabric 2, idle the longest of all
		fabricOneOldest = uint16(500) // fabric 1, its least recently active
	)
	base := time.Now()
	m.mu.Lock()
	for n := range uint16(SessionIDSpace) {
		id := n + 1
		fabric, mono := uint8(1), 10*time.Second
		if id <= 10 {
			fabric = 2
		}
		switch id {
		case victimIdle:
			mono = time.Second
		case fabricOneOldest:
			mono = 5 * time.Second
		}
		m.sessions[datatype.SessionID(id)] = &Entry{
			sessionID: datatype.SessionID(id), fabricIndex: datatype.FabricIndex(fabric), session: sess,
			lastActivity: base, lastActivityMono: mono, createdAt: base,
		}
	}
	m.mu.Unlock()

	stake, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake at a full table: %v", err)
	}
	if stake.ID != datatype.SessionID(fabricOneOldest) {
		t.Fatalf("AllocateStake = %d, want %d (fabric 1's least recently active); fabric 2's idle session %d must stay", stake.ID, fabricOneOldest, victimIdle)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(closed) != 1 || closed[0] != fabricOneOldest {
		t.Fatalf("sessions closed = %v, want [%d]", closed, fabricOneOldest)
	}
	if e, err := m.Get(datatype.SessionID(victimIdle)); err != nil || e.session == nil {
		t.Fatalf("fabric 2's session %d was taken", victimIdle)
	}
}
