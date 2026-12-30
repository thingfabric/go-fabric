// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// TestFabricLeavingFlushesTheInvokingSession: the flush of a fabric that
// is leaving reaches the subscriptions of the session that carries
// RemoveFabric too — the controller removing its own fabric hears the
// Leave event — and the command's turn on that session is handed on
// before, so the answer to the flushed report is not queued behind the
// command. matter.js's leave closes every session's subscriptions with a
// flush, the invoking one included (Fabric.ts:456-466 at 2fc8945be: one
// session after another, :459-463, each one's shutdown logic awaited at
// Session.ts:313).
func TestFabricLeavingFlushesTheInvokingSession(t *testing.T) {
	t.Parallel()
	const invoking, other uint16 = 41, 42
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	attachSpied(b, mgr)
	path := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 0, Cluster: 0x0028, Attribute: 0x0005}
	subs := map[uint16]uint32{}
	for _, sid := range []uint16{invoking, other} {
		sub, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: datatype.NodeID(sid), SessionID: datatype.SessionID(sid), MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path}})
		if err != nil {
			t.Fatal(err)
		}
		subs[sid] = sub.ID
	}
	mgr.OnAttributeChanged(path)

	var mu sync.Mutex
	released := false
	flushed := map[uint32]bool{}
	turnReleasedFirst := true
	spyFlush(mgr, func(_ context.Context, sub *subscription.Subscription, _ []im.EventReport, _ []im.ConcreteAttributePath) {
		mu.Lock()
		defer mu.Unlock()
		flushed[sub.ID] = true
		if sub.CurrentSessionID() == datatype.SessionID(invoking) && !released {
			turnReleasedFirst = false
		}
	})
	ctx := sessionturn.With(context.Background(), func() {
		mu.Lock()
		released = true
		mu.Unlock()
	})
	ctx = mattercore.WithInvokeSessionID(ctx, datatype.SessionID(invoking))
	b.EmitFabricLeavingContext(ctx, 1)

	mu.Lock()
	defer mu.Unlock()
	if !flushed[subs[other]] {
		t.Error("the other session's subscription was not flushed")
	}
	if !flushed[subs[invoking]] {
		t.Fatal("the invoking session's subscription was not flushed: its controller never hears the Leave event")
	}
	if !turnReleasedFirst {
		t.Error("the invoking session's subscription was flushed while the command held the session's turn")
	}
}

// TestFabricLeavingKeepsTheTurnWithoutSubscriptions: the leaving flush
// hands the invoking session's turn on only when that session has a
// subscription to flush; a session without one, or a removal outside a
// command, keeps it.
func TestFabricLeavingKeepsTheTurnWithoutSubscriptions(t *testing.T) {
	t.Parallel()
	const invoking, other uint16 = 41, 42
	for _, c := range []struct {
		name    string
		session uint16
	}{{"invoking session without subscriptions", invoking}, {"outside a command", 0}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			attachSpied(b, mgr)
			path := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 0, Cluster: 0x0028, Attribute: 0x0005}
			if _, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: datatype.NodeID(other), SessionID: datatype.SessionID(other), MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path}}); err != nil {
				t.Fatal(err)
			}
			var released atomic.Bool
			ctx := sessionturn.With(context.Background(), func() { released.Store(true) })
			if c.session != 0 {
				ctx = mattercore.WithInvokeSessionID(ctx, datatype.SessionID(c.session))
			}
			b.EmitFabricLeavingContext(ctx, 1)
			if released.Load() {
				t.Fatal("the turn was handed on although the invoking session had nothing to flush")
			}
		})
	}
}
