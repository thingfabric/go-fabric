// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"bytes"
	"context"
	"net"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/route"
)

var (
	missedPeer = exchange.PeerAddress{FabricIndex: 1, NodeID: 0xD1}
	missedAddr = &net.UDPAddr{IP: net.ParseIP("fd00::10"), Port: 5540}
)

// missedCheckIn is a started node without a session, bound to the signals of
// a peer of the harness's set and of its ICD client, as [Node.observePeer]
// binds them.
type missedCheckIn struct {
	t *testing.T
	n *Node
	h *regHarness
	// added gets a value for each session the peer took, once the node has
	// heard of it.
	added chan struct{}
}

func newMissedCheckIn(t *testing.T) *missedCheckIn {
	t.Helper()
	m := &missedCheckIn{t: t, h: newRegHarness(t), added: make(chan struct{}, 1)}
	m.n, _, _ = testNode(t, &MemoryStore{})
	p, err := m.h.set.AddKnownPeer(peer.Descriptor{Address: missedPeer, OperationalAddress: missedAddr})
	if err != nil {
		t.Fatal(err)
	}
	m.n.icd = newICDClient(m.n, icdEnv{})
	m.n.mu.Lock()
	m.n.started, m.n.boundPeer = true, p
	m.n.mu.Unlock()
	t.Cleanup(m.n.observePeer())
	t.Cleanup(p.OnSessionAdded(func(*exchange.Session) { m.added <- struct{}{} }))
	return m
}

// session gives the peer a session and returns once the node has heard of it.
func (m *missedCheckIn) session() {
	m.t.Helper()
	key := bytes.Repeat([]byte{0x11}, 16)
	s, err := m.h.mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID: 0x0101, Route: route.FromUDPAddr(missedAddr), FabricIndex: missedPeer.FabricIndex,
		Channel:        channel.Config{EncryptKey: key, DecryptKey: key, LocalNodeID: 1, PeerNodeID: missedPeer.NodeID, PeerSessionID: 0x7101},
		PeerParameters: exchange.PeerParameters(nil),
	})
	if err != nil {
		m.t.Fatal(err)
	}
	m.h.set.Adopt(s)
	<-m.added
}

func latched(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.likelyOffline
}

// TestMissedCheckInTakesNoLockOfTheNode: the ICD client signals a miss while
// it commits a registration, so the signal returns though the node's lock is
// held; the node waits for its peer once the lock is free.
func TestMissedCheckInTakesNoLockOfTheNode(t *testing.T) {
	t.Parallel()
	n := newMissedCheckIn(t).n
	waiting := make(chan struct{}, 1)
	n.OnConnectionStateChanged(func(_ context.Context, s ConnectionState) {
		if s == WaitingForDeviceDiscovery {
			waiting <- struct{}{}
		}
	})
	n.mu.Lock()
	n.icd.emitSignal(&n.icd.on.checkInMiss, "check_in_missed") // hangs here if it waits for the lock
	n.mu.Unlock()
	<-waiting
}

// TestMissedCheckInOvertaken: what happened between the miss and the reaction
// to it counts more. A session the peer took meanwhile leaves the state to the
// session, and a miss from before a Stop says nothing about the node started
// again. A session from before the miss changes nothing.
func TestMissedCheckInOvertaken(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, meanwhile func(m *missedCheckIn, stop context.CancelFunc)
		want              bool
	}{
		"nothing": {want: true},
		"a session before the miss": {
			before: func(m *missedCheckIn, _ context.CancelFunc) { m.session() },
			want:   true,
		},
		"a session meanwhile": {meanwhile: func(m *missedCheckIn, _ context.CancelFunc) { m.session() }},
		"a Stop meanwhile": {meanwhile: func(m *missedCheckIn, _ context.CancelFunc) {
			m.n.mu.Lock()
			m.n.started = false
			m.n.mu.Unlock()
		}},
		"a Stop and a Start meanwhile": {meanwhile: func(_ *missedCheckIn, stop context.CancelFunc) { stop() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMissedCheckIn(t)
			run, stop := context.WithCancel(t.Context())
			defer stop()
			if tc.before != nil {
				tc.before(m, stop)
			}
			added := m.n.sessionsAdded.Load()
			if tc.meanwhile != nil {
				tc.meanwhile(m, stop)
			}
			m.n.checkInMissed(run, added)
			if got := latched(m.n); got != tc.want {
				t.Errorf("likely offline %v, want %v", got, tc.want)
			}
		})
	}
}
