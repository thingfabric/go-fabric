// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

// Parity tests for graceful secure-session teardown against matter.js
// at effbe2151:
//
//   - packages/protocol/src/session/Session.ts:304 initiateClose —
//     graceful close begins while the session keys are still live.
//   - packages/protocol/src/session/NodeSession.ts:485-504 close() emits
//     gracefulClose (unless the peer is lost) BEFORE state is dropped.
//   - packages/protocol/src/protocol/ExchangeManager.ts:767/:790-800 —
//     gracefulClose observer ships the CloseSession StatusReport.
//   - packages/protocol/src/session/NodeSession.ts:406 handlePeerClose
//     marks the peer lost, so a peer-initiated close never echoes a
//     CloseSession back.
//   - packages/protocol/src/protocol/DeviceAdvertiser.ts:132-150 —
//     a deleted session resumes mDNS broadcast only when the peer has
//     no remaining session (`fabric.hasSessionForPeer` guard).
//
// White-box (package operational) so the reaper sweep can be driven
// directly via reapIdle.

import (
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
)

// closeRecorder captures graceful-close notifier, close-hook, and
// reannounce-trigger invocations for assertion.
type closeRecorder struct {
	mu         sync.Mutex
	graceful   []datatype.SessionID // sessionIDs passed to SendCloseSession
	encryptOK  []bool               // whether the session could still encrypt then
	closed     []datatype.SessionID // sessionIDs passed to the onSessionClose hook
	reannounce int
	fabrics    []datatype.FabricIndex // fabric index of every Reannounce
	keepsIdle  func(sessionID datatype.SessionID) bool
}

// own makes o the owner of m.
func own(m *Manager, o Owner) {
	if _, err := m.Own(o); err != nil {
		panic(err)
	}
}

// wire makes r the owner of m and an observer of its closes.
func (r *closeRecorder) wire(m *Manager) {
	own(m, Owner{
		SendCloseSession: func(sessionID datatype.SessionID, sess *channel.Session) {
			_, err := sess.Encrypt(&message.Header{}, []byte{0x01})
			r.mu.Lock()
			r.graceful = append(r.graceful, sessionID)
			r.encryptOK = append(r.encryptOK, err == nil)
			r.mu.Unlock()
		},
		Reannounce: func(fabricIndex datatype.FabricIndex) {
			r.mu.Lock()
			r.reannounce++
			r.fabrics = append(r.fabrics, fabricIndex)
			r.mu.Unlock()
		},
		KeepsIdle: r.keepsIdle,
	})
	m.OnSessionClose(func(sessionID datatype.SessionID) {
		r.mu.Lock()
		r.closed = append(r.closed, sessionID)
		r.mu.Unlock()
	})
}

func (r *closeRecorder) snapshot() (graceful, closed []datatype.SessionID, encryptOK []bool, reannounce int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]datatype.SessionID(nil), r.graceful...),
		append([]datatype.SessionID(nil), r.closed...),
		append([]bool(nil), r.encryptOK...),
		r.reannounce
}

func (r *closeRecorder) reannouncedFabrics() []datatype.FabricIndex {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]datatype.FabricIndex(nil), r.fabrics...)
}

func closeParityKeys(seed byte) sigma.SessionKeys {
	var keys sigma.SessionKeys
	for i := range keys.I2RKey {
		keys.I2RKey[i] = seed + byte(i)
	}
	for i := range keys.R2IKey {
		keys.R2IKey[i] = seed + byte(i+16)
	}
	return keys
}

// TestReapIdle_NotifiesPeerBeforeKeyZeroise verifies the reaper fires
// the graceful-close notifier while the session can still encrypt
// (matter.js NodeSession.ts:492 emits gracefulClose before state is
// dropped; ExchangeManager.ts:790-800 seals the CloseSession report under
// the live keys) and only then zeroises + cascades the close hook.
func TestReapIdle_NotifiesPeerBeforeKeyZeroise(t *testing.T) {
	t.Parallel()
	m := NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000)) // the stamps the reaper judges
	m.SetClock(clk)
	rec := &closeRecorder{}
	rec.wire(m)

	entry, err := openPaseFresh(m, 0xB0B, 0xA11, 0x2222, []byte("shared-secret"))
	if err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}
	entry.MarkActiveRx()
	clk.Advance(2 * time.Millisecond)

	m.reapIdle(time.Millisecond)

	graceful, closed, encryptOK, reannounce := rec.snapshot()
	if len(graceful) != 1 || graceful[0] != entry.sessionID {
		t.Fatalf("graceful notifier calls = %v, want [%d]", graceful, entry.sessionID)
	}
	if len(encryptOK) != 1 || !encryptOK[0] {
		t.Errorf("session could not encrypt then — keys zeroised too early")
	}
	if len(closed) != 1 || closed[0] != entry.sessionID {
		t.Errorf("onSessionClose calls = %v, want [%d]", closed, entry.sessionID)
	}
	if reannounce != 1 {
		t.Errorf("reannounce trigger fired %d times, want 1 (peer has no remaining session)", reannounce)
	}
	if n := m.Active(); n != 0 {
		t.Errorf("Active() = %d, want 0 after reap", n)
	}
	if _, err := entry.session.Encrypt(&message.Header{}, []byte{0x01}); err == nil {
		t.Error("Encrypt after reap succeeded — session keys were not zeroised")
	}
}

// TestReapIdle_ReannounceSkippedWhilePeerKeepsAnotherSession:
// reaping one of two sessions to the same peer must not resume the
// operational broadcast, the `hasSessionForPeer` guard of
// DeviceAdvertiser.ts:138. The sessions here are PASE sessions without a
// fabric, which matter.js keeps from the guard (DeviceAdvertiser.ts:133-150,
// `if (fabric)`); the announcement after a closed PASE session is the
// bridge's.
func TestReapIdle_ReannounceSkippedWhilePeerKeepsAnotherSession(t *testing.T) {
	t.Parallel()
	m := NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000)) // the stamps the reaper judges
	m.SetClock(clk)
	rec := &closeRecorder{}
	rec.wire(m)

	idle, err := openPaseFresh(m, 0xB0B, 0xA11, 0x2222, []byte("shared-secret"))
	if err != nil {
		t.Fatalf("OpenFromPase (idle): %v", err)
	}
	survivor, err := openPaseFresh(m, 0xB0B, 0xA11, 0x2223, []byte("shared-secret"))
	if err != nil {
		t.Fatalf("OpenFromPase (survivor): %v", err)
	}
	// The first session saw traffic once and fell silent; the survivor's
	// traffic is inside the idle timeout. (A session without any traffic
	// is no survivor: its idle clock runs from its creation)
	idle.MarkActiveRx()
	clk.Advance(2 * time.Millisecond)
	survivor.MarkActiveRx()

	m.reapIdle(time.Millisecond)

	graceful, _, _, reannounce := rec.snapshot()
	if len(graceful) != 1 || graceful[0] != idle.sessionID {
		t.Fatalf("graceful notifier calls = %v, want [%d]", graceful, idle.sessionID)
	}
	if reannounce != 0 {
		t.Errorf("reannounce fired %d times, want 0 — peer still holds a live session", reannounce)
	}
	if n := m.Active(); n != 1 {
		t.Errorf("Active() = %d, want 1 (survivor)", n)
	}
}

// TestPeerCapEviction_ForceClosesWithoutCloseSessionOrReannounce
// verifies the per-peer cap (evictExcessPeerSessionsLocked): the evicted
// session is force-closed — no CloseSession to its peer, because
// matter.js skips the graceful path for the cap
// (SessionManager.ts:806-807: the target is typically the peer it can
// no longer reach, and a graceful close would hold the mutex for a
// full retransmission window) — the onSessionClose hook still fires,
// and the reannounce trigger stays silent because the peer still has
// sessions, exactly the `hasSessionForPeer` skip in
// DeviceAdvertiser.ts:138.
func TestPeerCapEviction_ForceClosesWithoutCloseSessionOrReannounce(t *testing.T) {
	t.Parallel()
	m := NewManager()
	rec := &closeRecorder{}
	rec.wire(m)

	const (
		fabricIndex datatype.FabricIndex = 1
		localNodeID datatype.NodeID      = 0xB0B
		peerNodeID  datatype.NodeID      = 0xA11
	)
	firstStake, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake (first): %v", err)
	}
	if _, err := openStaked(m, firstStake, fabricIndex, localNodeID, peerNodeID, 0x1000, nil, closeParityKeys(0)); err != nil {
		t.Fatalf("openStaked (first): %v", err)
	}
	for i := 1; i < MaxSessionsPerPeer; i++ {
		stake, err := m.AllocateStake()
		if err != nil {
			t.Fatalf("AllocateStake (#%d): %v", i+1, err)
		}
		e, err := openStaked(m, stake, fabricIndex, localNodeID, peerNodeID, datatype.SessionID(0x1000+uint16(i)), nil, closeParityKeys(byte(i)))
		if err != nil {
			t.Fatalf("openStaked (#%d): %v", i+1, err)
		}
		e.MarkActiveRx()
	}
	if graceful, closed, _, _ := rec.snapshot(); len(graceful) != 0 || len(closed) != 0 {
		t.Fatalf("within the cap nothing closes: graceful=%v closed=%v", graceful, closed)
	}

	lastStake, err := m.AllocateStake()
	if err != nil {
		t.Fatalf("AllocateStake (beyond cap): %v", err)
	}
	if _, err := openStaked(m, lastStake, fabricIndex, localNodeID, peerNodeID, 0x1FFF, nil, closeParityKeys(32)); err != nil {
		t.Fatalf("openStaked (beyond cap): %v", err)
	}

	graceful, closed, _, reannounce := rec.snapshot()
	if len(graceful) != 0 {
		t.Errorf("graceful notifier calls = %v, want none — the cap force-closes without CloseSession", graceful)
	}
	if len(closed) != 1 || closed[0] != firstStake.ID {
		t.Errorf("onSessionClose calls = %v, want [%d] (least recently active)", closed, firstStake.ID)
	}
	if reannounce != 0 {
		t.Errorf("reannounce fired %d times, want 0 — the peer still holds sessions", reannounce)
	}
	if _, err := m.Get(lastStake.ID); err != nil {
		t.Errorf("session %d that prompted the check missing after eviction: %v", lastStake.ID, err)
	}
}

// TestReapIdle_ReannouncePerFabricPeerPair verifies the trigger fires
// once per (fabric, peer) pair the sweep leaves without a session, with
// that pair's fabric: matter.js runs the sessions.deleted check per
// deleted session and resumes only the session's fabric's advertisement
// (packages/protocol/src/protocol/DeviceAdvertiser.ts:131-150 at
// effbe2151). Two fabrics losing their peer in one sweep fire twice, one
// each; two sessions of one pair fire once.
func TestReapIdle_ReannouncePerFabricPeerPair(t *testing.T) {
	t.Parallel()
	m := NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000)) // the stamps the reaper judges
	m.SetClock(clk)
	rec := &closeRecorder{}
	rec.wire(m)

	opened := make([]*Entry, 0, 3)
	for i, fabricIndex := range []uint8{1, 2, 2} {
		e, err := openSigmaFresh(m, datatype.FabricIndex(fabricIndex), 0xB0B, 0xA11, closeParityKeys(byte(i)))
		if err != nil {
			t.Fatalf("OpenFromSigma (fabric %d): %v", fabricIndex, err)
		}
		opened = append(opened, e)
	}
	for _, e := range opened {
		e.MarkActiveRx()
	}
	clk.Advance(2 * time.Millisecond)

	m.reapIdle(time.Millisecond)

	got := rec.reannouncedFabrics()
	slices.Sort(got)
	if !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
		t.Errorf("reannounce fabrics = %v, want [1 2] — one trigger per fabric whose peer is gone", got)
	}
	if n := m.Active(); n != 0 {
		t.Errorf("Active() = %d, want 0 after reap", n)
	}
}

// TestClose_PeerInitiated_DoesNotEchoGracefulClose verifies that
// [Manager.Close] — the inbound-CloseSession teardown path — never
// fires the graceful-close notifier: matter.js marks the peer lost in
// handlePeerClose (NodeSession.ts:406-410) so close() skips the
// gracefulClose emit, and no CloseSession is echoed back. The
// subscription cascade and the conditional broadcast resume still run.
func TestClose_PeerInitiated_DoesNotEchoGracefulClose(t *testing.T) {
	t.Parallel()
	m := NewManager()
	rec := &closeRecorder{}
	rec.wire(m)

	entry, err := openPaseFresh(m, 0xB0B, 0xA11, 0x2222, []byte("shared-secret"))
	if err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}
	if err := m.Close(entry.sessionID); err != nil {
		t.Fatalf("Close: %v", err)
	}

	graceful, closed, _, reannounce := rec.snapshot()
	if len(graceful) != 0 {
		t.Errorf("graceful notifier fired %v — a peer-initiated close must not echo a CloseSession", graceful)
	}
	if len(closed) != 1 || closed[0] != entry.sessionID {
		t.Errorf("onSessionClose calls = %v, want [%d]", closed, entry.sessionID)
	}
	if reannounce != 1 {
		t.Errorf("reannounce fired %d times, want 1 (peer fully gone)", reannounce)
	}
}

// TestCloseAllGraceful_NotifiesEveryPeerWithoutReannounce verifies the
// shutdown drain: every live session is notified before its keys are
// zeroised (matter.js's graceful-close hook: NodeSession.ts:490-496 emits
// gracefulClose, ExchangeManager.ts:767 answers it with
// #sendCloseSession, :790-800, at effbe2151; its own shutdown force-closes
// without it — BD-Matter-Shutdown-CloseSessionKept), placeholders are
// dropped silently, and the reannounce trigger stays silent — matter.js
// shuts the advertiser down before removing sessions to prevent
// re-announces during teardown (ServerNetworkRuntime.ts:450-453 at
// effbe2151).
func TestCloseAllGraceful_NotifiesEveryPeerWithoutReannounce(t *testing.T) {
	t.Parallel()
	m := NewManager()
	rec := &closeRecorder{}
	rec.wire(m)

	first, err := openPaseFresh(m, 0xB0B, 0xA11, 0x2222, []byte("shared-secret"))
	if err != nil {
		t.Fatalf("OpenFromPase (first): %v", err)
	}
	second, err := openSigmaFresh(m, 2, 0xB0B, 0xC0C, closeParityKeys(3))
	if err != nil {
		t.Fatalf("OpenFromSigma (second): %v", err)
	}
	// A pre-allocated placeholder must neither be notified nor counted.
	if _, err := m.AllocateStake(); err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}

	n := m.CloseAllGraceful(time.Now().Add(time.Second))
	if n != 2 {
		t.Fatalf("CloseAllGraceful = %d, want 2 (placeholder excluded)", n)
	}

	graceful, closed, encryptOK, reannounce := rec.snapshot()
	if len(graceful) != 2 {
		t.Fatalf("graceful notifier calls = %v, want both sessions", graceful)
	}
	want := map[uint16]bool{uint16(first.sessionID): true, uint16(second.sessionID): true}
	for _, id := range graceful {
		if !want[uint16(id)] {
			t.Errorf("graceful notifier saw unexpected session %d", id)
		}
	}
	for i, ok := range encryptOK {
		if !ok {
			t.Errorf("session (call %d) could not encrypt then", i)
		}
	}
	if len(closed) != 2 {
		t.Errorf("onSessionClose calls = %v, want 2", closed)
	}
	if reannounce != 0 {
		t.Errorf("reannounce fired %d times during shutdown drain, want 0", reannounce)
	}
	if active := m.Active(); active != 0 {
		t.Errorf("Active() = %d, want 0", active)
	}
}

// TestCloseAllGraceful_DeadlinePastSkipsNotifications verifies the
// shutdown cap: an already-expired deadline suppresses every wire
// notification while local teardown still completes, so a wedged wire
// path can never stall daemon shutdown.
func TestCloseAllGraceful_DeadlinePastSkipsNotifications(t *testing.T) {
	t.Parallel()
	m := NewManager()
	rec := &closeRecorder{}
	rec.wire(m)

	entry, err := openPaseFresh(m, 0xB0B, 0xA11, 0x2222, []byte("shared-secret"))
	if err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}

	n := m.CloseAllGraceful(time.Now().Add(-time.Second))
	if n != 1 {
		t.Fatalf("CloseAllGraceful = %d, want 1", n)
	}

	graceful, closed, _, _ := rec.snapshot()
	if len(graceful) != 0 {
		t.Errorf("graceful notifier fired %v past the deadline, want none", graceful)
	}
	if len(closed) != 1 {
		t.Errorf("onSessionClose calls = %v, want 1 — local teardown must complete", closed)
	}
	if _, err := entry.session.Encrypt(&message.Header{}, []byte{0x01}); err == nil {
		t.Error("Encrypt after CloseAllGraceful succeeded — keys were not zeroised")
	}
}

// TestClosePeerLost_ForceClosesWithoutCloseSession verifies the peer-loss
// sweep: every session of the lost peer registered before the cutoff is closed
// without a CloseSession on the wire (matter.js NodeSession.ts:412-415
// handlePeerLoss → initiateForceClose), the onSessionClose hook still
// fires per session, a session established after the loss was observed
// survives (SessionManager.ts:825-834), and the reannounce trigger stays
// silent while that survivor keeps the peer connected
// (DeviceAdvertiser.ts:138 hasSessionForPeer).
func TestClosePeerLost_ForceClosesWithoutCloseSession(t *testing.T) {
	t.Parallel()
	m := NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000)) // the stamps the reaper judges
	m.SetClock(clk)
	rec := &closeRecorder{}
	rec.wire(m)

	const (
		fabricIndex datatype.FabricIndex = 2
		localNodeID datatype.NodeID      = 0xB0B
		peerNodeID  datatype.NodeID      = 0xA11
	)
	first, err := openSigmaFresh(m, fabricIndex, localNodeID, peerNodeID, closeParityKeys(1))
	if err != nil {
		t.Fatalf("OpenFromSigma (first): %v", err)
	}
	second, err := openSigmaFresh(m, fabricIndex, localNodeID, peerNodeID, closeParityKeys(2))
	if err != nil {
		t.Fatalf("OpenFromSigma (second): %v", err)
	}
	other, err := openSigmaFresh(m, fabricIndex, localNodeID, 0xBEEF, closeParityKeys(3))
	if err != nil {
		t.Fatalf("OpenFromSigma (other peer): %v", err)
	}
	before := m.RegistrationCount() // the loss is observed after these sessions opened, before the later one
	later, err := openSigmaFresh(m, fabricIndex, localNodeID, peerNodeID, closeParityKeys(4))
	if err != nil {
		t.Fatalf("OpenFromSigma (later): %v", err)
	}

	if n := m.ClosePeerLostBefore(fabricIndex, peerNodeID, before); n != 2 {
		t.Fatalf("ClosePeerLostBefore = %d, want 2 (the sessions held when the loss was observed)", n)
	}
	graceful, closed, _, reannounce := rec.snapshot()
	if len(graceful) != 0 {
		t.Errorf("graceful notifier calls = %v, want none — a lost peer gets no CloseSession", graceful)
	}
	if len(closed) != 2 {
		t.Errorf("onSessionClose calls = %v, want the two lost sessions", closed)
	}
	if reannounce != 0 {
		t.Errorf("reannounce fired %d times, want 0 — the later session keeps the peer connected", reannounce)
	}
	for _, id := range []uint16{uint16(first.sessionID), uint16(second.sessionID)} {
		if _, err := m.Get(datatype.SessionID(id)); err == nil {
			t.Errorf("session %d still live after the peer was lost", id)
		}
	}
	for _, id := range []uint16{uint16(later.sessionID), uint16(other.sessionID)} {
		if _, err := m.Get(datatype.SessionID(id)); err != nil {
			t.Errorf("session %d must survive: %v", id, err)
		}
	}

	// The current count sweeps the rest; with no session left the broadcast resumes.
	if n := m.ClosePeerLostBefore(fabricIndex, peerNodeID, m.RegistrationCount()); n != 1 {
		t.Fatalf("ClosePeerLostBefore(current count) = %d, want 1", n)
	}
	if _, _, _, reannounce := rec.snapshot(); reannounce != 1 {
		t.Errorf("reannounce fired %d times after the last session, want 1", reannounce)
	}
}
