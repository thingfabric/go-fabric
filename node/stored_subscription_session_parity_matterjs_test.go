// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

// A port of the cases of matter.js
// packages/node/test/behavior/system/subscriptions/SubscriptionsServerTest.ts
// at 2fc8945be on a session that ends while the node runs: "drops the stored
// subscription when the peer closes its session while the node keeps running"
// (:97-110), "drops every stored subscription of a session the peer closes"
// (:112-128) and "drops the stored subscription when the node closes the
// session while it keeps running" (:130-142); and what a stop keeps beside them.

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
)

// storedSubscriptionIDs are the ids of n's stored subscriptions.
func storedSubscriptionIDs(t *testing.T, n *node.Node) []uint32 {
	t.Helper()
	rows, err := n.Store().LoadServerSubscriptions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uint32, 0, len(rows))
	for _, row := range rows {
		rec, err := subscription.UnmarshalPeerSubscription(row)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, rec.SubscriptionID)
	}
	slices.Sort(ids)
	return ids
}

func TestStoredSubscriptionsOfAClosedSessionParityMatterJS(t *testing.T) {
	peerCloses := func(ctx context.Context, p *fabrictest.Pair) error {
		pr := fabrictestseam.PairOf(p).Peer()
		for _, s := range pr.Sessions() {
			pr.Exchanges().CloseSession(ctx, s)
		}
		return nil
	}
	nodeCloses := func(_ context.Context, p *fabrictest.Pair) error {
		sessions := p.Device.Node().Sessions()
		for _, s := range sessions.Sessions() {
			if err := sessions.Close(s.SessionID); err != nil {
				return err
			}
		}
		return nil
	}
	for _, tc := range []struct {
		name          string
		subscriptions int
		end           func(context.Context, *fabrictest.Pair) error
	}{
		{"drops the stored subscription when the peer closes its session while the node keeps running", 1, peerCloses},
		{"drops every stored subscription of a session the peer closes", 2, peerCloses},
		{"drops the stored subscription when the node closes the session while it keeps running", 1, nodeCloses},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := parityCtx(t)
			site := fabrictest.NewSite(t, fabrictest.Options{})
			p := site.CommissionedPair(fabrictest.PairOptions{})
			for range tc.subscriptions {
				watchLabel(t, p)
			}
			n := p.Device.Node()
			if err := site.Eventually(ctx, "the stored subscriptions", func() bool { return len(storedSubscriptionIDs(t, n)) == tc.subscriptions }); err != nil {
				t.Fatal(err)
			}
			if err := site.Run(ctx, func(ctx context.Context) error { return tc.end(ctx, p) }); err != nil {
				t.Fatal(err)
			}
			if err := site.Eventually(ctx, "the end of the subscriptions", func() bool { return n.Subscriptions().Active() == 0 }); err != nil {
				t.Fatal(err)
			}
			if err := site.Eventually(ctx, "the stored subscriptions to go", func() bool { return len(storedSubscriptionIDs(t, n)) == 0 }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestStopKeepsTheStoredSubscriptionOfAClientSession: a stop closes the
// session the device opened before the bridge's, and the subscription on it
// stays stored as one on a session of the bridge does.
func TestStopKeepsTheStoredSubscriptionOfAClientSession(t *testing.T) {
	site, p, ctlAddr := controllerOnClientSession(t)
	watchLabel(t, p)
	sub := deviceSubscription(t, p.Device)
	if !onClientStack(p.Device, ctlAddr, sub.SessionID) {
		t.Fatalf("subscription %+v is not on the device's own session", sub)
	}
	ctx := parityCtx(t)
	n := p.Device.Node()
	if err := site.Eventually(ctx, "the stored subscription", func() bool { return len(storedSubscriptionIDs(t, n)) == 1 }); err != nil {
		t.Fatal(err)
	}
	if err := site.Run(ctx, p.Device.Stop); err != nil {
		t.Fatal(err)
	}
	if got := storedSubscriptionIDs(t, n); !slices.Equal(got, []uint32{sub.ID}) {
		t.Fatalf("stored after the stop: %v, want [%d]", got, sub.ID)
	}
}
