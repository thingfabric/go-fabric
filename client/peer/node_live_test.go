// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/mdns"
)

// liveStagger is the stagger between two addresses of the live test,
// short against its 20 s bound: an attempted address the cache withdraws
// costs the test no more than it.
const liveStagger = 500 * time.Millisecond

// TestConnectLiveThroughMulticast: the node advertises its operational
// record with the module's mDNS responder on the host's multicast; the
// peer's process finds it through a real DNS-SD cache and establishes
// CASE. Skipped where the host gives no multicast.
//
// A real multicast cache does not hold the node's address set still: the
// host's records arrive per interface, and under load an address the
// process is attempting was measured leaving the set and coming back
// within a second (an attempt at fe80::…%llw0 aborted "because address is
// expired"). The process then waits DelayBeforeNextAddress (matter.js's
// 45 s, PeerConnection.ts:244-262 at effbe2151) from that attempt before it
// starts the next address, past the 20 s bound, so the test gives the
// stagger liveStagger: it proves discovery and CASE over real multicast,
// not the stagger, which the injected-record tests hold.
func TestConnectLiveThroughMulticast(t *testing.T) {
	if testing.Short() {
		t.Skip("multicast; skipped under -short")
	}
	z := mdns.NewResponder()
	defer func() { _ = z.Close() }()
	_, _, fabric := commissioned(t, z, "[::]:0")
	names, err := discovery.Open(nil)
	if err != nil {
		t.Skipf("no multicast here: %v", err)
	}
	ls := newLiveSet(t, names, fabric, "[::]:0", func(c *peer.Context) {
		c.Timing = &peer.Timing{DelayBeforeNextAddress: liveStagger}
	})
	p, err := ls.set.For(testAddr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := p.Connect(ctx, peer.ConnectOptions{})
	if err != nil {
		if len(p.Service().Addresses()) == 0 {
			t.Skipf("the node's operational record was not seen: multicast unavailable here (%v)", err)
		}
		t.Fatalf("Connect: %v (addresses %v)", err, p.Service().Addresses())
	}
	if s.PeerNodeID() != testNode {
		t.Fatalf("session to 0x%X", s.PeerNodeID())
	}
	readOnce(t, ls.mgr, s)
}
