// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"fmt"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
)

// TestReachRecorderAddressesPerNode: a node's contacted addresses are
// bounded, an address another node tried later names that node, and a
// forgotten node's addresses name nothing.
func TestReachRecorderAddressesPerNode(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	rec := &reachRecorder{clk: clk, log: slog.New(slog.DiscardHandler), started: clk.Now(), nodes: map[string]*nodeReach{}}
	addr := func(i int) netip.AddrPort { return netip.MustParseAddrPort(fmt.Sprintf("[fd00::%x]:5540", i)) }
	// SLAAC rotation: many addresses for node 1.
	for i := range 3 * reachNodeAddrs {
		clk.Set(clk.Now().Add(time.Second))
		rec.contact(exchangeseam.ContactAttempt{FabricIndex: 1, NodeID: 1, Addr: addr(i)})
	}
	one := nodeHex(1)
	if n := len(rec.nodes[one].addrs); n != reachNodeAddrs {
		t.Fatalf("node 1 remembers %d addresses, want %d", n, reachNodeAddrs)
	}
	if got := rec.nodeOfAddrLocked(addr(0).Addr()); got != "" {
		t.Fatalf("a rotated-out address names %q", got)
	}
	last := addr(3*reachNodeAddrs - 1)
	if got := rec.nodeOfAddrLocked(last.Addr()); got != one {
		t.Fatalf("the newest address names %q, want %q", got, one)
	}
	// Node 2 takes node 1's address over.
	clk.Set(clk.Now().Add(time.Second))
	rec.contact(exchangeseam.ContactAttempt{FabricIndex: 1, NodeID: 2, Addr: last})
	if got := rec.nodeOfAddrLocked(last.Addr()); got != nodeHex(2) {
		t.Fatalf("a reassigned address names %q, want node 2", got)
	}
	rec.mu.Lock()
	delete(rec.nodes, nodeHex(2))
	rec.mu.Unlock()
	if got := rec.nodeOfAddrLocked(last.Addr()); got != one {
		t.Fatalf("after node 2 is forgotten the address names %q, want node 1", got)
	}
}
