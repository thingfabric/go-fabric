// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/operational"
)

// TestFabricLeavingEndsWithinItsBudget: the last reports of a leaving
// fabric hold its removal no longer than the budget, also when a report is
// stuck in a send that no context ends.
func TestFabricLeavingEndsWithinItsBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		if err := b.AttachSubscriptionManager(mgr); err != nil {
			t.Fatal(err)
		}
		path := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 0, Cluster: 0x0028, Attribute: 0x0005}
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: 7, SessionID: 7, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path}}); err != nil {
			t.Fatal(err)
		}
		mgr.OnAttributeChanged(path)
		taken := make(chan struct{})
		mgr.SetReportSender(func(context.Context, *subscription.Subscription, subscription.Report) { <-taken })

		began := time.Now()
		b.EmitFabricLeavingContext(context.Background(), 1)
		if took := time.Since(began); took != fabricLeavingBudget {
			t.Errorf("the leaving step took %v, want its budget of %v", took, fabricLeavingBudget)
		}
		close(taken)
	})
}

// stuckConn is a connection whose peer stopped reading: a send ends only
// with the test.
type stuckConn struct {
	fakeConn
	end chan struct{}
}

func (c *stuckConn) Send([]byte) error { <-c.end; return nil }

// TestFabricRemovalDoesNotWaitForAStuckConnection: the CloseSession
// farewells of a removed fabric whose peers stopped reading their
// connections do not hold the close of its sessions.
func TestFabricRemovalDoesNotWaitForAStuckConnection(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		dev := startResumeDevice(t, newTestNet(), newMemSubscriptionStore(), nil)
		end := make(chan struct{})
		defer close(end)
		const sessions = 12
		for i := range datatype.SessionID(sessions) {
			sid := 0x1801 + i
			if _, err := openAt(dev.sessions, sid, false, resumeFabricIndex, datatype.NodeID(resumeDeviceNode), datatype.NodeID(resumeCtrlNode)+datatype.NodeID(i), sid+0x100, nil, peerLossKeys(t)); err != nil {
				t.Fatal(err)
			}
			dev.br.routes.storePeer(sid, dev.br.routeFor(&stuckConn{end: end}))
		}

		began := time.Now()
		dev.br.EmitFabricRemoved(context.Background(), resumeFabricIndex)
		if took, most := time.Since(began), fabricLeavingBudget+farewellSendTimeout; took > most {
			t.Errorf("closing the removed fabric's sessions took %v, want at most %v", took, most)
		}
		if left := dev.sessions.Sessions(); len(left) != 0 {
			t.Errorf("%d sessions of the removed fabric are still open", len(left))
		}
	})
}

// TestChunkStatusResponseTimeoutIsBoundedForEveryPeer: the wait for a
// peer's StatusResponse stops growing with the intervals the peer states at
// [maxPeerWaitInterval].
func TestChunkStatusResponseTimeoutIsBoundedForEveryPeer(t *testing.T) {
	t.Parallel()
	bound := func(interval time.Duration, active bool) time.Duration {
		b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.AttachSessionLookup(scheduledPeer(operational.PeerSchedule{Idle: interval, Active: interval, Threshold: 4 * time.Second, PeerActive: active})); err != nil {
			t.Fatal(err)
		}
		return b.chunkStatusResponseTimeout(nil, 1)
	}
	for _, active := range []bool{true, false} {
		longest := bound(maxPeerWaitInterval, active)
		if got := bound(0xFFFFFFFF*time.Millisecond, active); got != longest {
			t.Errorf("peer active %t: the largest interval a peer can state is waited for %v, want %v", active, got, longest)
		}
		if got := bound(maxPeerWaitInterval-time.Second, active); got >= longest {
			t.Errorf("peer active %t: an interval below the bound gives %v, want less than %v", active, got, longest)
		}
	}
}
