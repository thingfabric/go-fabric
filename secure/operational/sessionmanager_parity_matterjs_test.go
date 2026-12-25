// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

// A port of matter.js packages/protocol/test/session/SessionManagerTest.ts at
// 862ad75f: the device-side session table — session-id allocation, the
// per-peer cap and who it spares, and the reported peer activity. The group
// counter cases live in groups/sessionmanager_parity_matterjs_test.go, the
// local parameter cases in client/exchange/sessionmanager_parity_matterjs_test.go.

import (
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

const (
	sessionManagerFabric datatype.FabricIndex = 1
	sessionManagerLocal  uint64               = 0xB0B
)

// sessionManagerOpen is createSecureSession for a CASE session with peer:
// isInitiator picks who established it.
func sessionManagerOpen(t *testing.T, m *Manager, id uint16, peer uint64, peerSessionID datatype.SessionID, isInitiator bool) *Entry {
	t.Helper()
	e, err := openBare(m, datatype.SessionID(id), CASESession{FabricIndex: sessionManagerFabric, LocalNodeID: datatype.NodeID(sessionManagerLocal), PeerNodeID: datatype.NodeID(peer), PeerSessionID: peerSessionID, Keys: closeParityKeys(byte(id))}, isInitiator, false)
	if err != nil {
		t.Fatalf("open session %#x: %v", id, err)
	}
	return e
}

// sessionManagerStamp is `session.timestamp = Timestamp(…)`: the session's
// last traffic at the fake's reading, one millisecond after the previous one.
func sessionManagerStamp(clk *clocktest.Fake, e *Entry) {
	clk.Advance(time.Millisecond)
	e.MarkActiveTx()
}

func sessionManagerClosing(m *Manager, id uint16) bool {
	_, err := m.Get(datatype.SessionID(id))
	return errors.Is(err, ErrSessionNotFound)
}

func TestSessionManagerGetNextAvailableSessionID(t *testing.T) {
	t.Parallel()
	t.Run("next number is increasing", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		first, err := m.AllocateStake()
		if err == nil && first.ID == 0xFFFF {
			// As in matter.js: step over the wrap.
			first, err = m.AllocateStake()
		}
		if err != nil {
			t.Fatal(err)
		}
		if second, err := m.AllocateStake(); err != nil || second.ID != first.ID+1 {
			t.Fatalf("next = %d, %v; want %d", second.ID, err, first.ID+1)
		}
	})

	t.Run("verify that id is 1 after being 0xffff", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		next := func() datatype.SessionID {
			t.Helper()
			stake, err := m.AllocateStake()
			if err != nil {
				t.Fatal(err)
			}
			// matter.js's allocation reserves nothing.
			m.ReleaseStake(stake)
			return stake.ID
		}
		if first := next(); first != 0xFFFF {
			for range 0xFFFE - first {
				next() // up to the one before the wrap
			}
			if id := next(); id != 0xFFFF {
				t.Fatalf("the id after 0xFFFE = %#x, want 0xFFFF", id)
			}
		}
		if id := next(); id != 1 {
			t.Fatalf("the id after 0xFFFF = %#x, want 1", id)
		}
	})

	t.Run("verify that existing session ids are skipped", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		firstStake, err := m.AllocateStake()
		if err != nil {
			t.Fatal(err)
		}
		// Keep the test simple, as matter.js does: step over the wrap.
		for firstStake.ID >= SessionIDSpace-1 {
			if firstStake, err = m.AllocateStake(); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := openBarePASE(m, firstStake.ID+1, PASESession{PeerSessionID: 0x8d4b, SharedSecret: []byte{1}}); err != nil {
			t.Fatal(err)
		}
		if nextStake, err := m.AllocateStake(); err != nil || nextStake.ID != firstStake.ID+2 {
			t.Fatalf("next = %d, %v; want %d", nextStake.ID, err, firstStake.ID+2)
		}
	})

	t.Run("never allocates 0 when the random seed is 0", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.nextID = 0 // nextSessionId = crypto.randomUint16 = 0
		for _, want := range []uint16{1, 2} {
			if gotStake, err := m.AllocateStake(); err != nil || gotStake.ID != datatype.SessionID(want) {
				t.Fatalf("AllocateStake = %d, %v; want %d", gotStake.ID, err, want)
			}
		}
		// The start at 0 costs the walk no id: with every other id taken it
		// still finds the last one.
		m = NewManager()
		m.nextID = 0
		for n := range datatype.SessionID(SessionIDSpace - 1) {
			m.sessions[n+1] = &Entry{sessionID: n + 1}
		}
		if stake, err := m.AllocateStake(); err != nil || stake.ID != SessionIDSpace {
			t.Fatalf("AllocateStake with one id free = %d, %v; want %d", stake.ID, err, SessionIDSpace)
		}
	})
}

func TestSessionManagerMaybeSessionFor(t *testing.T) {
	t.Parallel()
	t.Run("never evicts a session we initiated, even when it is the least recently used", func(t *testing.T) {
		t.Parallel()
		const peer uint64 = 0x9abc
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		ours := sessionManagerOpen(t, m, 0x0300, peer, 0x0021, true)
		sessionManagerStamp(clk, ours) // the oldest
		theirs := make([]uint16, 0, 6)
		for i := range uint16(6) {
			e := sessionManagerOpen(t, m, 0x0301+i, peer, datatype.SessionID(0x0031+i), false)
			sessionManagerStamp(clk, e)
			theirs = append(theirs, uint16(e.sessionID))
		}
		if sessionManagerClosing(m, uint16(ours.sessionID)) {
			t.Fatal("the session we initiated was evicted")
		}
		if !sessionManagerClosing(m, theirs[0]) {
			t.Fatal("the peer's least recently used session survived")
		}
		for _, id := range theirs[1:] {
			if sessionManagerClosing(m, id) {
				t.Fatalf("session %#x evicted", id)
			}
		}
	})

	t.Run("leaves sessions we initiated alone; peer loss reclaims those", func(t *testing.T) {
		t.Parallel()
		const peer uint64 = 0x5678
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		for i := range uint16(6) {
			sessionManagerStamp(clk, sessionManagerOpen(t, m, 0x0200+i, peer, datatype.SessionID(0x0011+i), true))
		}
		for i := range uint16(6) {
			if sessionManagerClosing(m, 0x0200+i) {
				t.Fatalf("session %#x evicted", 0x0200+i)
			}
		}
	})
}

// TestSessionManagerEvictsOnlyForSessionsThePeerEstablished: a session we
// initiate does not run the per-peer check, so it cannot push one of the
// peer's sessions out (SessionManager.ts:764-768 at effbe2151, only !isInitiator calls
// #evictExcessSessionsFor). It stands beside the ported cases.
func TestSessionManagerEvictsOnlyForSessionsThePeerEstablished(t *testing.T) {
	t.Parallel()
	const peer uint64 = 0x1234
	m := NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m.SetClock(clk)
	for i := range uint16(MaxSessionsPerPeer) {
		sessionManagerStamp(clk, sessionManagerOpen(t, m, 0x0100+i, peer, datatype.SessionID(0x0001+i), false))
	}
	sessionManagerOpen(t, m, 0x0200, peer, 0x0020, true)
	for i := range uint16(MaxSessionsPerPeer) {
		if sessionManagerClosing(m, 0x0100+i) {
			t.Fatalf("adding our own session evicted the peer's %#x", 0x0100+i)
		}
	}
	// The peer's next session still finds the cap full and evicts its oldest.
	sessionManagerOpen(t, m, 0x0300, peer, 0x0030, false)
	if !sessionManagerClosing(m, 0x0100) {
		t.Fatal("the peer's sixth session evicted nothing")
	}
}

func TestSessionManagerWallClockSteps(t *testing.T) {
	t.Parallel()
	t.Run("reports a peer never heard from with a last active time of 0", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		e := sessionManagerOpen(t, m, 0x0100, 0x1234, 0x0100, false)
		// A secure session counts its peer active from creation
		// (NodeSession.ts:130 at effbe2151); the matter.js case resets it to model a
		// peer never heard from (`session.activeTimestamp = 0`).
		e.mu.Lock()
		e.lastPeerActivity = time.Time{}
		e.mu.Unlock()
		clk.StepWall(time.Hour) // the wall clock steps one hour forward
		infos := m.Sessions()
		if len(infos) != 1 || !infos[0].LastPeerActivity.IsZero() {
			t.Fatalf("sessions = %+v, want one with a zero last peer activity", infos)
		}
	})

	// The peer-active decision on the monotonic reading: a wall-clock step
	// neither ages nor rejuvenates the peer. The observable is the MRP
	// base interval (active 1000 ms, idle 5000 ms, threshold 4000 ms as
	// the spec's default); matter.js reads session.isPeerActive
	// (Session.ts:150-152 at effbe2151).
	const activeMs, idleMs, thresholdMs = 1000, 5000, 4000
	active, idle := activeMs*time.Millisecond, idleMs*time.Millisecond
	open := func(t *testing.T, m *Manager, id uint16) *Entry {
		t.Helper()
		e, err := openBare(m, datatype.SessionID(id), CASESession{FabricIndex: sessionManagerFabric, LocalNodeID: datatype.NodeID(sessionManagerLocal), PeerNodeID: 0x1234, PeerSessionID: datatype.SessionID(id), Keys: closeParityKeys(byte(id)), PeerParameters: &sessionparams.Parameters{SessionIdleInterval: idleMs, SessionActiveInterval: activeMs, SessionActiveThreshold: thresholdMs}}, false, false)
		if err != nil {
			t.Fatalf("open session %#x: %v", id, err)
		}
		return e
	}
	t.Run("keeps a peer heard from just now active across a forward step", func(t *testing.T) {
		// SessionManagerTest.ts:1273-1280 at effbe2151.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		e := open(t, m, 0x0100)
		if got := e.PeerMRPSchedule().BaseInterval(); got != active {
			t.Fatalf("base interval at creation = %v, want %v (peer active)", got, active)
		}
		clk.StepWall(time.Hour)
		if got := e.PeerMRPSchedule().BaseInterval(); got != active {
			t.Fatalf("base interval after a forward step = %v, want %v (still active)", got, active)
		}
	})
	t.Run("keeps a peer silent beyond the active threshold idle across a backward step", func(t *testing.T) {
		// SessionManagerTest.ts:1282-1290 at effbe2151.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		e := open(t, m, 0x0100)
		clk.Advance(thresholdMs*time.Millisecond + time.Second)
		if got := e.PeerMRPSchedule().BaseInterval(); got != idle {
			t.Fatalf("base interval past the threshold = %v, want %v (idle)", got, idle)
		}
		clk.StepWall(-time.Hour)
		if got := e.PeerMRPSchedule().BaseInterval(); got != idle {
			t.Fatalf("base interval after a backward step = %v, want %v (still idle)", got, idle)
		}
	})
	t.Run("evicts the least recently used session when the clock stepped back since its last traffic", func(t *testing.T) {
		// SessionManagerTest.ts:1304-1318 at effbe2151: five sessions with traffic, the
		// wall clock steps back an hour, the first one carries traffic
		// again — on the wall clock its stamp is now the oldest, on the
		// monotonic reading the newest — and the sixth session evicts the
		// second, not the first.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		sessions := make([]*Entry, 0, MaxSessionsPerPeer)
		for i := range uint16(MaxSessionsPerPeer) {
			e := open(t, m, 0x0100+i)
			sessionManagerStamp(clk, e)
			sessions = append(sessions, e)
		}
		clk.StepWall(-time.Hour)
		clk.Advance(time.Second)
		sessions[0].MarkActiveTx()
		open(t, m, 0x0200)
		if sessionManagerClosing(m, 0x0100) || !sessionManagerClosing(m, 0x0101) {
			t.Fatalf("evicted 0x0100: %v, 0x0101: %v; want the second session evicted, the first kept",
				sessionManagerClosing(m, 0x0100), sessionManagerClosing(m, 0x0101))
		}
	})
	t.Run("closes a session on peer loss after the clock stepped back", func(t *testing.T) {
		// SessionManagerTest.ts:1320-1328 at effbe2151.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		open(t, m, 0x0100)
		clk.StepWall(-time.Hour)
		clk.Advance(time.Second)
		if n := m.ClosePeerLostBefore(sessionManagerFabric, 0x1234, m.RegistrationCount()); n != 1 || !sessionManagerClosing(m, 0x0100) {
			t.Fatalf("ClosePeerLostBefore closed %d, want the session closed", n)
		}
	})
	t.Run("closes a session on peer shutdown after the clock stepped back", func(t *testing.T) {
		// SessionManagerTest.ts:1340-1348 at effbe2151: handlePeerShutdown
		// without a keep cuts at registrationCount (SessionManager.ts:722-735
		// at effbe2151) and still closes a session created before a backward
		// wall-clock step. Go's one sweep is ClosePeerLostBefore, the same
		// cut: handlePeerShutdown and handlePeerLoss (SessionManager.ts:742-748)
		// both run #handlePeerLoss (:812-838). What the shutdown cause adds is
		// keepSubscriptions: the subscriptions the peer holds on the sessions
		// are not closed first and end when the sessions close
		// (SessionManager.ts:712-714, Session.ts:333-335, NodeSession.ts:498).
		// Its callers are the client's reaction to a peer's shutdown or
		// restart (packages/node/src/node/client/Peers.ts:913, :947,
		// packages/protocol/src/peer/RebootResubscribeArmer.ts:158); the
		// device side has no such trigger.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		open(t, m, 0x0100)
		clk.StepWall(-time.Hour)
		clk.Advance(time.Second)
		if n := m.ClosePeerLostBefore(sessionManagerFabric, 0x1234, m.RegistrationCount()); n != 1 || !sessionManagerClosing(m, 0x0100) {
			t.Fatalf("ClosePeerLostBefore closed %d, want the session created before the step closed", n)
		}
	})
	t.Run("keeps a session created after the shutdown was observed, across a backward step", func(t *testing.T) {
		// SessionManager.ts:825-830 at effbe2151: a session not registered
		// before registeredBefore is kept. Go cuts by registration order: the count read when the
		// shutdown was observed spares the session registered after it,
		// and the backward step between the two does not condemn it.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		open(t, m, 0x0100)
		clk.Advance(time.Second)
		before := m.RegistrationCount()
		clk.StepWall(-time.Hour)
		clk.Advance(time.Second)
		open(t, m, 0x0101)
		if n := m.ClosePeerLostBefore(sessionManagerFabric, 0x1234, before); n != 1 || !sessionManagerClosing(m, 0x0100) || sessionManagerClosing(m, 0x0101) {
			t.Fatalf("ClosePeerLostBefore closed %d (0x0100 closing %v, 0x0101 closing %v), want only the older session",
				n, sessionManagerClosing(m, 0x0100), sessionManagerClosing(m, 0x0101))
		}
	})
	t.Run("closes a session on peer loss when the clock stepped forward before it was created", func(t *testing.T) {
		// SessionManagerTest.ts:1330-1338 at effbe2151.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		clk.StepWall(time.Hour)
		open(t, m, 0x0100)
		clk.Advance(time.Second)
		if n := m.ClosePeerLostBefore(sessionManagerFabric, 0x1234, m.RegistrationCount()); n != 1 || !sessionManagerClosing(m, 0x0100) {
			t.Fatalf("ClosePeerLostBefore closed %d, want the session closed", n)
		}
	})
	t.Run("reports session activity on the wall clock as it reads now", func(t *testing.T) {
		// SessionManagerTest.ts:1350-1361 at effbe2151: the stamps are monotonic; the
		// report converts them with the wall-clock offset of the moment
		// (Session.ts:154-165), so a step since the traffic moves the
		// reported time with the clock.
		t.Parallel()
		m := NewManager()
		clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
		m.SetClock(clk)
		clk.Advance(400 * time.Millisecond)
		e := open(t, m, 0x0100)
		e.MarkActiveRx()
		clk.Advance(5 * time.Second)
		clk.StepWall(time.Hour)
		infos := m.Sessions()
		want := clk.Now().Add(-5 * time.Second)
		if len(infos) != 1 || !infos[0].LastActivity.Equal(want) || !infos[0].LastPeerActivity.Equal(want) {
			t.Fatalf("sessions = %+v, want last activity and last peer activity at %v", infos, want)
		}
	})
}
