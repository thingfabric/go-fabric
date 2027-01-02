// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestReachRecorderAddressesPerNode: a node's contacted addresses are
// bounded, an address another node tried later names that node, and a
// forgotten node's addresses name nothing.
func TestReachRecorderAddressesPerNode(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	rec := newReachRecorder(&Controller{clock: clk, log: slog.New(slog.DiscardHandler)})
	for id := range datatype.NodeID(3) {
		rec.peerAdded(client.PeerAddress{FabricIndex: 1, NodeID: id})
	}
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

// TestReachCutBoundOnTheConfiguredClock: the bound of the offline report the
// recorder cuts on its own runs on Config.Clock.
func TestReachCutBoundOnTheConfiguredClock(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	c := &Controller{clock: clk, log: log, reports: newReportKeeper(memstore.New(), log)}
	c.reach = newReachRecorder(c)
	c.reach.peerAdded(client.PeerAddress{FabricIndex: 1, NodeID: 1})
	under := make(chan context.Context)
	c.reports.AddSource(diagreport.KindReachability, func(ctx context.Context, _ *diagreport.Report) []diagreport.Section {
		under <- ctx
		<-ctx.Done()
		return nil
	})
	c.reach.cutOnce(nodeHex(1), cutOffline)
	passBound(<-under, t, clk, 4*reachProbeLimit)
	c.reach.wg.Wait()
}

// TestLinksRunOnTheConfiguredClock: the link operation takes its clock from
// Config.Clock.
func TestLinksRunOnTheConfiguredClock(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	field := reflect.ValueOf((&Controller{clock: clk}).Links()).Elem().FieldByName("clk")
	if field.Elem().Kind() != reflect.Pointer || field.Elem().Pointer() != reflect.ValueOf(clk).Pointer() {
		t.Errorf("the operator's clock is %v, want the controller's", field)
	}
}

// TestReachRefusalAfterTheOfflineReport: a node that is offline, its report made,
// and then answers that it shares no fabric gets a second report, which names
// the refusal; one more refusal of the same episode makes none.
func TestReachRefusalAfterTheOfflineReport(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	c := &Controller{clock: clk, log: log, reports: newReportKeeper(memstore.New(), log)}
	c.reach = newReachRecorder(c)
	c.reach.peerAdded(client.PeerAddress{FabricIndex: 1, NodeID: 1})
	at := netip.MustParseAddrPort("[fd00::1]:5540")
	c.reach.contact(exchangeseam.ContactAttempt{FabricIndex: 1, NodeID: 1, Addr: at})
	refuse := func() {
		c.reach.message(exchangeseam.MessageEvent{
			At: clk.Now(), ProtocolID: scProtocolID, Opcode: scStatusReport, HasStatus: true,
			StatusProtocol: scProtocolID, StatusCode: scNoSharedRoot, PeerAddr: at,
		})
	}
	for i, s := range []struct {
		name string
		do   func()
		want int
	}{
		{"the node is offline", func() { c.reach.cutOnce(nodeHex(1), cutOffline) }, 1},
		{"the node refuses", refuse, 2},
		{"it refuses again", refuse, 2},
		{"it is offline still", func() { c.reach.cutOnce(nodeHex(1), cutOffline) }, 2},
	} {
		s.do()
		c.reach.wg.Wait()
		if got := len(c.reports.Summaries(diagreport.KindReachability)); got != s.want {
			t.Fatalf("step %d, %s: %d reports, want %d", i, s.name, got, s.want)
		}
	}
}

// TestReachRecorderKeepsNothingOfRemovedNodes: nodes removed one after the
// other, each under an id of its own, leave nothing in the recorder, and what
// still arrives of any of them starts no record: while the peer closes, and
// when its record appears in DNS-SD long after. The same id commissioned
// again is recorded.
func TestReachRecorderKeepsNothingOfRemovedNodes(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	c := &Controller{clock: clk, log: slog.New(slog.DiscardHandler)}
	rec := newReachRecorder(c)
	late := func(id datatype.NodeID) {
		t.Helper()
		addr := client.PeerAddress{FabricIndex: 1, NodeID: id}
		rec.record(nodeHex(id), "node._matter._tcp.local", true)
		rec.caseUnresponsive(addr)
		rec.contact(exchangeseam.ContactAttempt{FabricIndex: 1, NodeID: uint64(id), Addr: netip.MustParseAddrPort("[fd00::1]:5540")})
		rec.cutOnce(nodeHex(id), cutLeft)
		if rec.nodes[nodeHex(id)] != nil {
			t.Fatalf("an event of the removed node %d started a record", id)
		}
	}
	const removed = 300
	for id := range datatype.NodeID(removed) {
		addr := client.PeerAddress{FabricIndex: 1, NodeID: id}
		rec.peerAdded(addr)
		rec.caseUnresponsive(addr)
		if rec.nodes[nodeHex(id)] == nil {
			t.Fatalf("node %d has no record", id)
		}
		rec.mu.Lock()
		rec.dropLocked(nodeHex(id))
		rec.mu.Unlock()
		late(id) // its peer is closing
		rec.peerRemoved(addr)
	}
	for id := range datatype.NodeID(removed) {
		late(id)
	}
	if n := len(rec.nodes) + len(rec.peers) + len(rec.gone) + len(rec.local); n != 0 {
		t.Errorf("the recorder holds %d entries of removed nodes", n)
	}
	// A commissioning that fails leaves no record either.
	again := client.PeerAddress{FabricIndex: 1, NodeID: 1}
	rec.peerAdded(again)
	rec.caseUnresponsive(again)
	rec.peerRemoved(again)
	if rec.nodes[nodeHex(1)] != nil {
		t.Error("the record of a node that was not commissioned stays")
	}
	rec.peerAdded(again)
	rec.caseUnresponsive(again)
	if rec.nodes[nodeHex(1)] == nil {
		t.Error("an id commissioned again is not recorded")
	}
	// A node the registry holds is recorded without a peer.
	rec.holds = func(node string) bool { return node == nodeHex(7) }
	rec.record(nodeHex(7), "node._matter._tcp.local", true)
	if rec.nodes[nodeHex(7)] == nil {
		t.Error("a node of the registry without a peer is not recorded")
	}
}
