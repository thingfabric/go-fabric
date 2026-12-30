// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/operational"
)

// TestStopFlushesTheSubscriptionsBeforeTheSessionsEnd: Stop reports what
// every subscription owes before the sessions end, and the sessions' end
// closes the subscriptions without terminating them, so they stay persisted
// for the re-establishment on the next start (ADR 0008). The subscription
// engine is stopped first, as Node.Stop does. Mirrors matter.js's shutdown
// at 2fc8945be: SessionManager.ts:1197-1213 closeAllSessions runs each
// session's closeSubscriptionsForShutdown (NodeSession.ts:404-407, a flush
// through the session, closeForShutdown leaving the subscription not
// terminated, ServerSubscription.ts:792-794) before its initiateForceClose.
func TestStopFlushesTheSubscriptionsBeforeTheSessionsEnd(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		opMgr := operational.NewManager()
		b.AttachSessionRegistry(opMgr)
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		attachSpied(b, mgr)

		var (
			mu         sync.Mutex
			steps      []string
			terminated []uint32
		)
		record := func(step string) {
			mu.Lock()
			steps = append(steps, step)
			mu.Unlock()
		}
		opMgr.OnSessionClose(func(sessionID datatype.SessionID) {
			record("session closed")
			mgr.CloseSession(sessionID)
		})
		b.gate.setPairingSink(func(e pairsignal.Event) {
			if e.Kind == pairsignal.SubscriptionClosed && e.Cause == "terminated" {
				mu.Lock()
				terminated = append(terminated, e.SubscriptionID)
				mu.Unlock()
			}
		})

		fabrics := []uint8{1, 2}
		subIDs := make([]uint32, 0, len(fabrics))
		path := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 0, Cluster: 0x0028, Attribute: 0x0005}
		for i, fabric := range fabrics {
			entry, err := openPaseFresh(opMgr, 0xB0B, datatype.NodeID(0xA10+i), datatype.SessionID(0x4320+i), []byte("stop-flush-shared-secret"))
			if err != nil {
				t.Fatalf("OpenFromPase: %v", err)
			}
			sub, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: datatype.FabricIndex(fabric), PeerNodeID: datatype.NodeID(0xA10 + i), SessionID: entry.SessionID(), MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path}})
			if err != nil {
				t.Fatal(err)
			}
			b.plantTarget(sub.ID, subTarget{sessionID: sub.CurrentSessionID()})
			subIDs = append(subIDs, sub.ID)
		}
		mgr.OnAttributeChanged(path)
		flushed := map[uint32]bool{}
		spyFlush(mgr, func(_ context.Context, sub *subscription.Subscription, _ []im.EventReport, paths []im.ConcreteAttributePath) {
			mu.Lock()
			flushed[sub.ID] = len(paths) > 0
			mu.Unlock()
			record("flush")
		})
		mgr.Stop()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := b.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		for _, id := range subIDs {
			if !flushed[id] {
				t.Errorf("subscription %d was not flushed with its owed attribute at Stop", id)
			}
		}
		want := []string{"flush", "flush", "session closed", "session closed"}
		if !slices.Equal(steps, want) {
			t.Errorf("Stop ran %v, want %v: every flush before the sessions end", steps, want)
		}
		if len(terminated) != 0 {
			t.Errorf("Stop terminated subscriptions %v, want none: a shutdown keeps them for re-establishment", terminated)
		}
	})
}
