// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
)

// TestNewestSessionForPeer_OrdersByLastPeerActivity pins the order a
// peer's sessions are offered for reuse in: the session the peer sent on
// last wins, not the highest id, and this node's own sends do not move
// it. matter.js newestSession (Peer.ts:572-592 at effbe2151) takes the
// highest activeTimestamp, which moves on a received message only
// (Session.ts:142-148).
func TestNewestSessionForPeer_OrdersByLastPeerActivity(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m := NewManager()
	m.SetClock(clk)
	const (
		fabric = uint8(1)
		local  = uint64(0xB0B)
		peer   = uint64(0xA11CE)
	)
	older, err := openSigmaFresh(m, datatype.FabricIndex(fabric), datatype.NodeID(local), datatype.NodeID(peer), lifecycleKeys(0x10))
	if err != nil {
		t.Fatalf("OpenFromSigma: %v", err)
	}
	clk.Advance(time.Second)
	newer, err := openSigmaFresh(m, datatype.FabricIndex(fabric), datatype.NodeID(local), datatype.NodeID(peer), lifecycleKeys(0x30))
	if err != nil {
		t.Fatalf("OpenFromSigma: %v", err)
	}
	if older.sessionID == newer.sessionID {
		t.Fatal("two sessions share an id")
	}
	// Opened last, newer is the newest so far.
	if id, ok := m.NewestSessionForPeer(datatype.FabricIndex(fabric), datatype.NodeID(peer), nil); !ok || id != newer.sessionID {
		t.Fatalf("NewestSessionForPeer = %d, %v; want the session opened last (%d)", id, ok, newer.sessionID)
	}
	// The peer sends on the older session: that one is now the newest,
	// whatever its id.
	clk.Advance(time.Second)
	older.MarkActiveRx()
	if id, ok := m.NewestSessionForPeer(datatype.FabricIndex(fabric), datatype.NodeID(peer), nil); !ok || id != older.sessionID {
		t.Fatalf("NewestSessionForPeer = %d, %v; want the session the peer sent on last (%d)", id, ok, older.sessionID)
	}
	if got, want := older.LastPeerActivity(), clk.Now(); !got.Equal(want) {
		t.Errorf("LastPeerActivity = %v, want %v", got, want)
	}
	// Our own send on newer does not move the peer's activity.
	clk.Advance(time.Second)
	newer.MarkActiveTx()
	if id, _ := m.NewestSessionForPeer(datatype.FabricIndex(fabric), datatype.NodeID(peer), nil); id != older.sessionID {
		t.Fatalf("a send of ours moved the order: NewestSessionForPeer = %d, want %d", id, older.sessionID)
	}
	// usable filters: refusing the newest yields the next.
	id, ok := m.NewestSessionForPeer(datatype.FabricIndex(fabric), datatype.NodeID(peer), func(id datatype.SessionID) bool { return id != older.sessionID })
	if !ok || id != newer.sessionID {
		t.Fatalf("NewestSessionForPeer with the newest refused = %d, %v; want %d", id, ok, newer.sessionID)
	}
	if _, ok := m.NewestSessionForPeer(datatype.FabricIndex(fabric), datatype.NodeID(peer), func(datatype.SessionID) bool { return false }); ok {
		t.Error("NewestSessionForPeer reported a session usable refused")
	}
	if _, ok := m.NewestSessionForPeer(datatype.FabricIndex(fabric+1), datatype.NodeID(peer), nil); ok {
		t.Error("NewestSessionForPeer crossed fabrics")
	}
	// usable is asked newest first and not again after its first true,
	// whose id is the one returned (bridge livePeerLink keeps what that
	// call found).
	var asked []uint16
	id, ok = m.NewestSessionForPeer(datatype.FabricIndex(fabric), datatype.NodeID(peer), func(id datatype.SessionID) bool {
		asked = append(asked, uint16(id))
		return true
	})
	if !ok || id != older.sessionID || len(asked) != 1 || datatype.SessionID(asked[0]) != older.sessionID {
		t.Fatalf("NewestSessionForPeer = %d, %v after asking %v; want %d after asking it alone", id, ok, asked, older.sessionID)
	}
}
