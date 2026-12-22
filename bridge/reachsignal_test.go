// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestMarkPeerCancel: the subscriptions a teardown may end are named
// peer-cancel before it runs, and the mark is taken back from each one
// it left alive.
func TestMarkPeerCancel(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	var (
		mu     sync.Mutex
		ending = map[uint32]string{}
	)
	b.gate.setPairingSink(func(e pairsignal.Event) {
		if e.Kind == pairsignal.SubscriptionEnding {
			mu.Lock()
			ending[e.SubscriptionID] = e.Cause
			mu.Unlock()
		}
	})
	m := subscription.NewManager(subscription.Config{}, nil)
	b.AttachSubscriptionManager(m)
	sub := func(peer datatype.NodeID, session datatype.SessionID) uint32 {
		s, err := m.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: peer, SessionID: session, MaxIntervalCeiling: 60})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	gone, kept := sub(0xA, 1), sub(0xB, 2)
	undo := b.markPeerCancel(m, func(subscription.Info) bool { return true })
	if err := m.Close(gone); err != nil {
		t.Fatal(err)
	}
	undo()
	mu.Lock()
	defer mu.Unlock()
	if ending[gone] != "peer-cancel" || ending[kept] != "" {
		t.Fatalf("ending %v: want %d peer-cancel and %d's mark taken back", ending, gone, kept)
	}
	if _, ok := ending[kept]; !ok {
		t.Fatalf("ending %v: the survivor %d was never marked", ending, kept)
	}
}

// TestMarkPeerCancelWithoutRecorder does nothing without a recorder, and
// an adapter without a handshake resolved no fabric.
func TestMarkPeerCancelWithoutRecorder(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	m := subscription.NewManager(subscription.Config{}, nil)
	b.markPeerCancel(m, func(subscription.Info) bool { t.Fatal("a snapshot was taken without a recorder"); return false })()
	if fi := NewCaseAdapter(CaseConfig{}).resolvedFabric(); fi != 0 {
		t.Fatalf("an adapter without a handshake resolved fabric %d", fi)
	}
}
