// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

// White-box tests for the session-id lifecycle: the placeholder slots
// [Manager.AllocateStake] stakes for in-flight CASE handshakes, their
// reclamation, and what happens when a pre-allocated id is claimed for
// a peer while a live session still occupies it.

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
)

// lifecycleKeys returns deterministic, non-zero Sigma session keys.
func lifecycleKeys(seed byte) sigma.SessionKeys {
	var keys sigma.SessionKeys
	for i := range keys.I2RKey {
		keys.I2RKey[i] = seed + byte(i)
	}
	for i := range keys.R2IKey {
		keys.R2IKey[i] = seed + byte(i+16)
	}
	return keys
}

// TestOpenFromSigmaWithID_ClosesForeignSessionOccupyingTheID pins that a
// session installed under a bare id (openBare, with no stake, the
// install the test seam sessionseam.OpenAt runs) never silently displaces
// a live session of a DIFFERENT peer that occupies the same slot: the
// displaced session must go through the full teardown so its keys are
// zeroised and the subscription manager (wired to onSessionClose) drops
// the reports it was still encrypting for the old peer. Mirrors
// matter.js packages/protocol/src/session/SessionManager.ts:637-644 at
// effbe2151, where getNextAvailableSessionId closes a session before reusing its id.
func TestOpenFromSigmaWithID_ClosesForeignSessionOccupyingTheID(t *testing.T) {
	t.Parallel()
	m := NewManager()
	rec := &closeRecorder{}
	rec.wire(m)

	stake, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}
	first, err := openStaked(m, stake, 1, 0xB0B, 0xA11CE, 0x1111, nil, lifecycleKeys(0x10))
	if err != nil {
		t.Fatalf("openStaked first peer: %v", err)
	}

	// A second, DIFFERENT peer grafts onto the same exchange and lands
	// on the same pre-allocated id.
	second, err := openBare(m, stake.ID, CASESession{FabricIndex: 2, LocalNodeID: 0xB0B, PeerNodeID: 0xB0B0B, PeerSessionID: 0x2222, Keys: lifecycleKeys(0x50)}, false, false)
	if err != nil {
		t.Fatalf("openBare second peer: %v", err)
	}

	_, closed, _, _ := rec.snapshot()
	if len(closed) != 1 || closed[0] != stake.ID {
		t.Fatalf("onSessionClose calls = %v, want [%d] — the displaced session never fired the close cascade", closed, stake.ID)
	}
	if _, err := first.session.Encrypt(&message.Header{}, []byte{0x01}); err == nil {
		t.Error("displaced session still encrypts — its key material was never zeroised")
	}
	got, err := m.Get(stake.ID)
	if err != nil {
		t.Fatalf("Get(%d): %v", stake.ID, err)
	}
	if got != second {
		t.Errorf("Get(%d) returned the stale entry, want the newly opened one", stake.ID)
	}
}

// TestOpenFromPaseWithID_ClosesSessionOccupyingTheID pins the same
// contract on the PASE opener: a commissioning session installed under
// a bare id (without a stake) must not displace a live session
// silently either.
func TestOpenFromPaseWithID_ClosesSessionOccupyingTheID(t *testing.T) {
	t.Parallel()
	m := NewManager()
	rec := &closeRecorder{}
	rec.wire(m)

	stake, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}
	occupant, err := openStaked(m, stake, 1, 0xB0B, 0xA11CE, 0x1111, nil, lifecycleKeys(0x10))
	if err != nil {
		t.Fatalf("openStaked: %v", err)
	}
	if _, err := openBarePASE(m, stake.ID, PASESession{LocalNodeID: 0xB0B, PeerNodeID: 0xB0B0B, PeerSessionID: 0x2222, SharedSecret: []byte("shared-secret")}); err != nil {
		t.Fatal(err)
	}

	_, closed, _, _ := rec.snapshot()
	if len(closed) != 1 || closed[0] != stake.ID {
		t.Fatalf("onSessionClose calls = %v, want [%d]", closed, stake.ID)
	}
	if _, err := occupant.session.Encrypt(&message.Header{}, []byte{0x01}); err == nil {
		t.Error("displaced session still encrypts — its key material was never zeroised")
	}
}

// TestReapIdle_ReclaimsAbandonedPlaceholderIDs pins that the id a CASE
// handshake staked via AllocateStake comes back when the handshake never
// reaches Sigma3. The per-exchange CASE adapter is dropped by node's
// reaper at the latest (caseAdapterTTL, node/security.go: at least 60 s),
// and once it is gone nothing can claim the placeholder — without
// reclamation every aborted Sigma1 burns one of the 65534 session-id
// slots for the lifetime of the daemon.
func TestReapIdle_ReclaimsAbandonedPlaceholderIDs(t *testing.T) {
	t.Parallel()
	m := NewManager()
	rec := &closeRecorder{}
	rec.wire(m)

	const aborted = 32
	for range aborted {
		if _, err := m.AllocateStake(); err != nil {
			t.Fatalf("AllocateStake: %v", err)
		}
	}
	if n := m.Active(); n != aborted {
		t.Fatalf("Active() = %d, want %d staked placeholders", n, aborted)
	}

	// A placeholder younger than the TTL must survive — an in-flight
	// handshake still owns its id.
	m.reapIdle(time.Minute)
	if n := m.Active(); n != aborted {
		t.Fatalf("Active() = %d after an early sweep, want %d — an in-flight handshake lost its id", n, aborted)
	}

	// Age every placeholder past the TTL and sweep again.
	m.mu.Lock()
	for _, e := range m.sessions {
		e.allocatedAtMono -= 2 * PlaceholderIDTTL
	}
	m.mu.Unlock()
	m.reapIdle(time.Minute)

	if n := m.Active(); n != 0 {
		t.Fatalf("Active() = %d after the TTL sweep, want 0 — abandoned placeholders leak their session id", n)
	}
	graceful, closed, _, reannounce := rec.snapshot()
	if len(graceful) != 0 || len(closed) != 0 || reannounce != 0 {
		t.Errorf("placeholder reap fired peer-facing hooks (graceful=%v closed=%v reannounce=%d) — there is no session to notify",
			graceful, closed, reannounce)
	}
}

// TestAllocateID_EvictsOldestPlaceholderWhenExhausted pins the
// last-resort reclaim: with every id staked by a handshake that never
// completed, a fresh allocation takes the oldest placeholder's slot
// instead of failing the CASE exchange outright. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:627
// (`getNextAvailableSessionId` → `findOldestInactiveSession`).
func TestAllocateID_EvictsOldestPlaceholderWhenExhausted(t *testing.T) {
	t.Parallel()
	m := NewManager()

	base := time.Hour
	const maxID = uint16(0xFFFE)
	m.mu.Lock()
	for id := uint16(1); id <= maxID; id++ {
		// id 7 is the oldest placeholder; every other slot is younger.
		age := base
		if id == 7 {
			age = 0
		}
		e := &Entry{sessionID: datatype.SessionID(id), allocatedAtMono: age}
		m.sessions[datatype.SessionID(id)] = e
		// AllocateStake queues each placeholder in allocation order
		// (Manager.placeholders): the oldest first.
		if id == 7 {
			m.placeholders = append([]placeholderRef{{id: datatype.SessionID(id), e: e}}, m.placeholders...)
		} else {
			m.placeholders = append(m.placeholders, placeholderRef{id: datatype.SessionID(id), e: e})
		}
	}
	m.mu.Unlock()

	stake, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake with a full table: %v, want the oldest placeholder's id", err)
	}
	if stake.ID != 7 {
		t.Fatalf("AllocateStake = %d, want 7 (the oldest placeholder)", stake.ID)
	}
	if n := m.Active(); n != int(maxID) {
		t.Errorf("Active() = %d, want %d — the evicted slot was not reused", n, maxID)
	}
}
