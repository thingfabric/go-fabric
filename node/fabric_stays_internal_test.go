// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
)

// TestFabricThatStaysHasItsSubscriptionsToldAgain: a subscription ends while
// its fabric is flushed to leave, which is told to nobody because the
// session's close follows. The store refuses the removal, the session stays,
// and the host hears of the subscriptions it has left.
func TestFabricThatStaysHasItsSubscriptionsToldAgain(t *testing.T) {
	t.Parallel()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "node.db"), "synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS, cfg.Store = MDNSOff{}, StoreDB{DB: db}
	n := newMDNSTestNode(t, cfg)
	fabric, err := n.st.AddFabric(t.Context(), store.FabricRecord{FabricID: 7, NodeID: 2, RootPublicKey: make([]byte, 65), CompressedID: [8]byte{7}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER refuse_removal BEFORE DELETE ON matter_fabrics BEGIN SELECT RAISE(ABORT, 'test: removal refused'); END`); err != nil {
		t.Fatal(err)
	}
	entry, err := openSigmaFresh(n.sec.sessions, fabric, 2, 3, sigma.SessionKeys{})
	if err != nil {
		t.Fatal(err)
	}
	session := entry.SessionID()
	n.sessionEvents.opened(session)
	subscribe := func() *subscription.Subscription {
		t.Helper()
		sub, err := n.sec.subs.Subscribe(subscription.SubscribeArgs{
			FabricIndex: fabric, PeerNodeID: 3, SessionID: session, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		sub.EndPriming(time.Now())
		return sub
	}
	ending, staying := subscribe(), subscribe()
	var counts []int
	n.Observe(Observers{
		OnSubscriptionsChanged: func(_ context.Context, s SessionInfo) { counts = append(counts, s.Subscriptions) },
		OnSessionClosed:        func(context.Context, SessionInfo) { t.Error("the session closed") },
	})

	n.sec.subs.OnAttributeChanged(im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, Cluster: 6, HasAttribute: true})
	n.sec.subs.SetReportSender(func(_ context.Context, sub *subscription.Subscription, _ subscription.Report) {
		if sub != ending {
			return
		}
		if err := n.sec.subs.Close(sub.ID); err != nil {
			t.Error(err)
		}
		if len(counts) != 0 {
			t.Errorf("told %v during the flush", counts)
		}
	})
	if err := n.RemoveFabric(t.Context(), fabric); err == nil {
		t.Fatal("the store removed the fabric")
	}
	if !ending.IsClosed() || staying.IsClosed() || !slices.Equal(counts, []int{1}) {
		t.Fatalf("subscriptions closed %v and %v, told %v; want the first closed and one count of 1", ending.IsClosed(), staying.IsClosed(), counts)
	}
	if err := n.sec.subs.Close(staying.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(counts, []int{1, 0}) {
		t.Errorf("told %v, want the later end too", counts)
	}
}
