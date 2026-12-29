// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package exchange

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
)

// newFabricSession registers a CASE-like session with peer node 0x2222 on
// fabric index 1.
func newFabricSession(t *testing.T, m *Manager, id uint16) *Session {
	t.Helper()
	s, err := m.NewSecureSession(SecureSessionConfig{
		ID:    datatype.SessionID(id),
		Route: peerAddr,
		Channel: channel.Config{
			EncryptKey: keyI2R, DecryptKey: keyR2I,
			LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: datatype.SessionID(0x7000 + id),
		},
		PeerParameters: PeerParameters(nil),
		FabricIndex:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// lossRecorder counts PeerLost calls per session.
type lossRecorder struct {
	mu   sync.Mutex
	seen map[*Session]int
}

func (r *lossRecorder) hook(s *Session, _ error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[*Session]int{}
	}
	r.seen[s]++
}

func (r *lossRecorder) count(s *Session) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[s]
}

// TestSessionHandlePeerLoss: the session is marked lost, the hook runs
// once, every exchange ends with the cause, and the session closes without
// a CloseSession (handlePeerLoss, NodeSession.ts:419-422;
// a lost peer gets no gracefulClose, NodeSession.ts:492-503).
func TestSessionHandlePeerLoss(t *testing.T) {
	t.Parallel()
	var rec lossRecorder
	m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile(), PeerLost: rec.hook})
	s := newFabricSession(t, m, 0x0331)
	if s.FabricIndex() != 1 {
		t.Fatalf("FabricIndex = %d", s.FabricIndex())
	}
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	cause := errors.New("gone")
	next := make(chan error, 1)
	go func() {
		_, err := x.Next(context.Background(), ReceiveOptions{Timeout: time.Hour})
		next <- err
	}()
	s.HandlePeerLoss(cause)
	s.HandlePeerLoss(cause)
	if err := waitErr(t, next); !errors.Is(err, cause) {
		t.Fatalf("Next = %v, want the cause", err)
	}
	select {
	case <-s.Closing():
	default:
		t.Fatal("Closing not closed")
	}
	if !s.IsPeerLost() || !s.IsClosed() || rec.count(s) != 1 || m.Session(0x0331) != nil {
		t.Fatalf("lost %v closed %v hook %d", s.IsPeerLost(), s.IsClosed(), rec.count(s))
	}
	m.CloseSession(context.Background(), s)
	conn.none(t)
}

// TestExchangePeerLossClosesThePeersSessions: a send that shows the peer
// gone loses every session of the peer created before the exchange; the
// session of the failing exchange closes once that exchange does
// (ExchangeManager.ts:630-653, Session.ts:331-344, NodeSession.ts:445-460).
func TestExchangePeerLossClosesThePeersSessions(t *testing.T) {
	t.Parallel()
	var rec lossRecorder
	m, conn, clock := newTestManager(t, Config{Version: versiontest.Profile(), PeerLost: rec.hook})
	sibling := newFabricSession(t, m, 0x0351)
	s := newFabricSession(t, m, 0x0352)
	clock.Advance(time.Second)
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	clock.Advance(time.Second)
	later := newFabricSession(t, m, 0x0353)
	done := sendAsync(x, im.OpcodeReadRequest, nil, SendOptions{})
	conn.nextOn(t, x)
	clock.Advance(time.Hour)
	clock.Advance(time.Hour)
	if err := waitErr(t, done); !errors.Is(err, ErrTransient) {
		t.Fatal(err)
	}
	if !sibling.IsPeerLost() || !sibling.IsClosed() || !s.IsPeerLost() || later.IsPeerLost() {
		t.Fatalf("sibling lost %v closed %v, own lost %v, later lost %v", sibling.IsPeerLost(), sibling.IsClosed(), s.IsPeerLost(), later.IsPeerLost())
	}
	if s.IsClosed() {
		t.Fatal("the session closed before its failing exchange did")
	}
	x.Close() // the unacknowledged message keeps it open for its retransmission window
	clock.Advance(time.Hour)
	<-x.Done()
	if !s.IsClosed() || rec.count(s) != 1 || rec.count(sibling) != 1 {
		t.Fatalf("closed %v, hooks %d/%d", s.IsClosed(), rec.count(s), rec.count(sibling))
	}
}

// TestExchangePeerLossLosesItsOwnSessionAtTheSameInstant: the session an
// exchange runs on is lost when the exchange shows the peer gone, even
// when the clock did not move between the session's creation and the
// exchange's — the session precedes its exchange whatever the clock's
// resolution, so the asOf cutoff (SessionManager.ts:840-842) cannot spare
// it. A session created later at that instant is still kept.
func TestExchangePeerLossLosesItsOwnSessionAtTheSameInstant(t *testing.T) {
	t.Parallel()
	var rec lossRecorder
	m, conn, clock := newTestManager(t, Config{Version: versiontest.Profile(), PeerLost: rec.hook})
	s := newFabricSession(t, m, 0x0361)
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	later := newFabricSession(t, m, 0x0362)
	if now := clock.Now(); !s.CreatedAt().Equal(now) || !later.CreatedAt().Equal(now) {
		t.Fatalf("the clock moved: session %v, exchange %v, later %v", s.CreatedAt(), now, later.CreatedAt())
	}
	done := sendAsync(x, im.OpcodeReadRequest, nil, SendOptions{})
	conn.nextOn(t, x)
	clock.Advance(time.Hour)
	clock.Advance(time.Hour)
	if err := waitErr(t, done); !errors.Is(err, ErrTransient) {
		t.Fatal(err)
	}
	if !s.IsPeerLost() || rec.count(s) != 1 {
		t.Fatalf("the failing exchange's own session: lost %v, hooks %d; want it lost", s.IsPeerLost(), rec.count(s))
	}
	if later.IsPeerLost() {
		t.Fatal("a session created at the exchange's instant, after it, was lost")
	}
}

// TestInitiateRefusedOnPeerLostSession: once the peer is lost, a session
// whose close waits for the spared exchange takes no new exchange —
// Initiate returns ErrSessionClosed, as connectedhomeip's NewContext
// refuses an inactive session (ExchangeMgr.cpp:115-129 at 043d5633) — and
// the deferred close still runs when the spared exchange ends, without a
// CloseSession (BD-Matter-InitiateRefusedOnPeerLostSession).
func TestInitiateRefusedOnPeerLostSession(t *testing.T) {
	t.Parallel()
	var rec lossRecorder
	m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile(), PeerLost: rec.hook})
	s := newFabricSession(t, m, 0x0371)
	spared, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s.handlePeerLoss(errors.New("gone"), spared)
	if !s.IsPeerLost() || !s.IsClosing() || s.IsClosed() {
		t.Fatalf("lost %v closing %v closed %v, want lost and closing, not closed", s.IsPeerLost(), s.IsClosing(), s.IsClosed())
	}
	if x, err := m.Initiate(s, im.InteractionModelProtocolID, Options{}); !errors.Is(err, ErrSessionClosed) || x != nil {
		t.Fatalf("Initiate on a lost session: exchange %v, err %v; want ErrSessionClosed", x != nil, err)
	}
	spared.Close()
	<-spared.Done()
	if !s.IsClosed() || rec.count(s) != 1 || m.Session(0x0371) != nil {
		t.Fatalf("closed %v, hook %d", s.IsClosed(), rec.count(s))
	}
	conn.none(t)
}
