// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
)

// TestSessionMigratedClosesThePeersSubscriptions: when the address monitor
// moved a peer's session to another address, the controller closes that
// peer's subscriptions so they are re-established (PeerAddressMonitor.ts:246
// at 2fc8945be, interaction.subscriptions.closeForPeer); another peer's
// subscriptions stay open.
func TestSessionMigratedClosesThePeersSubscriptions(t *testing.T) {
	t.Parallel()
	site, _, c, a := sitePair(t, fabrictest.Topology{}, nil)
	devB := site.AddDevice(fabrictest.Topology{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var b *client.Node
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		b, err = c.Pair(ctx, controller.ByCode(manualCode(t, devB)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	}); err != nil {
		t.Fatalf("Pair: %v", err)
	}
	peerA, _ := a.PeerAddress()
	peerB, _ := b.PeerAddress()
	subsOf := func(p exchange.PeerAddress) []*interaction.Subscription {
		var out []*interaction.Subscription
		for _, s := range controller.PeerSubscriptions(c) {
			if s.Peer() == p {
				out = append(out, s)
			}
		}
		return out
	}
	var subsA, subsB []*interaction.Subscription
	if err := site.Eventually(ctx, "both peers' subscriptions", func() bool {
		subsA, subsB = subsOf(peerA), subsOf(peerB)
		return len(subsA) > 0 && len(subsB) > 0
	}); err != nil {
		t.Fatal(err)
	}

	controller.SessionMigrated(c, peerA)

	for _, s := range subsA {
		select {
		case <-s.Done():
		default:
			t.Fatalf("A's subscription %d stayed open after A's session migrated", s.ID())
		}
	}
	for _, s := range subsB {
		select {
		case <-s.Done():
			t.Fatalf("B's subscription %d closed after A's session migrated", s.ID())
		default:
		}
	}
}
