// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestNodeIDIsClaimedForTheCommissioning: the node id a commissioning
// determines is held from then until the commissioning returns, so a
// second commissioning with the same explicit node id is ErrNodeIDConflict
// before the first has added its peer — before, both passed and two
// devices got a NOC for one node id. A drawn id skips a held one; the
// release frees the id.
func TestNodeIDIsClaimedForTheCommissioning(t *testing.T) {
	t.Parallel()
	mgr, err := exchange.NewManager(refusingConn{}, exchange.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFabric(context.Background(), faCA(t), FabricConfig{FabricID: 1, RootNodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	set, err := peer.NewSet(peer.Context{Exchanges: mgr, Names: discovery.NewNames(newFakeMDNS(), discard()), Fabrics: f.Lookup})
	if err != nil {
		t.Fatal(err)
	}
	c := &Commissioner{cfg: Context{Peers: set, Rand: rand.Reader}}

	const id = 0x42
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Go(func() { _, results[i] = c.determineAddress(f, id) })
	}
	wg.Wait()
	won := 0
	for _, err := range results {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrNodeIDConflict):
			t.Fatal(err)
		}
	}
	if won != 1 {
		t.Fatalf("%d commissionings hold node id %#x, want 1", won, id)
	}
	if err := c.assertNodeID(f, id); !errors.Is(err, ErrNodeIDConflict) {
		t.Fatalf("the early check while the id is held: %v, want ErrNodeIDConflict", err)
	}
	c.releaseAddress(f.AddressOf(id))
	if _, err := c.determineAddress(f, id); err != nil {
		t.Fatalf("after the release: %v", err)
	}
}

// TestNodeIDOfTheControllerIsNoDevices: neither the id the fabric's
// controller has itself nor one outside the operational range goes to a
// device, whether it is requested before PASE or claimed after it.
func TestNodeIDOfTheControllerIsNoDevices(t *testing.T) {
	t.Parallel()
	mgr, err := exchange.NewManager(refusingConn{}, exchange.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFabric(context.Background(), faCA(t), FabricConfig{FabricID: 1, RootNodeID: 0x77})
	if err != nil {
		t.Fatal(err)
	}
	set, err := peer.NewSet(peer.Context{Exchanges: mgr, Names: discovery.NewNames(newFakeMDNS(), discard()), Fabrics: f.Lookup})
	if err != nil {
		t.Fatal(err)
	}
	c := &Commissioner{cfg: Context{Peers: set, Rand: rand.Reader}}
	if _, err := c.Commission(context.Background(), Options{Fabric: f, NodeID: 0x77}); !errors.Is(err, ErrNodeIDConflict) {
		t.Errorf("Commission with the controller's node id: %v, want ErrNodeIDConflict before PASE", err)
	}
	if _, err := c.determineAddress(f, 0x77); !errors.Is(err, ErrNodeIDConflict) {
		t.Errorf("the controller's node id claimed after PASE: %v, want ErrNodeIDConflict", err)
	}
	const group = 0xFFFF_FFFF_FFFF_0001
	if _, err := c.determineAddress(f, group); !errors.Is(err, ErrCommissioning) {
		t.Errorf("a group's node id claimed after PASE: %v, want ErrCommissioning", err)
	}
}
