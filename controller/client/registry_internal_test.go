// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
)

// The registry harness: a controller with an exchange manager on a socket
// that sends nowhere, a DNS-SD cache that hears nothing, one fabric, a
// peer set and a commissioner — enough to restore, bind and delete nodes
// offline.

type silentConn struct{}

func (silentConn) Send(*net.UDPAddr, []byte) error { return nil }

type silentMDNS struct{ out chan mdns.QueryResponse }

func (silentMDNS) Send([]byte) error                      { return nil }
func (m silentMDNS) Responses() <-chan mdns.QueryResponse { return m.out }
func (silentMDNS) Close() error                           { return nil }

type regHarness struct {
	mgr    *exchange.Manager
	set    *peer.Set
	com    *commissioner.Commissioner
	fabric *commissioner.Fabric
	subs   *interaction.Subscriptions
	clock  *manualClock
	store  *MemoryStore
	logs   *logRecorder
	// mdns carries the DNS-SD responses the discovery cache reads.
	mdns chan mdns.QueryResponse
}

const regFabricID datatype.FabricID = 0x0F0D

func newRegHarness(t *testing.T) *regHarness {
	t.Helper()
	h := &regHarness{clock: &manualClock{clocktest.New(time.UnixMilli(1_900_000_000_000))}, store: &MemoryStore{}, logs: &logRecorder{}}
	mgr, err := exchange.NewManager(silentConn{}, exchange.Config{Version: versiontest.Profile(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	h.mgr = mgr
	h.mdns = make(chan mdns.QueryResponse)
	names := discovery.NewNames(silentMDNS{out: h.mdns}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { _ = names.Close() }) // its resolver goroutine ends with the test (a synctest bubble requires it)
	// The CA issues on the harness's clock: a case in a synctest bubble
	// reads 2000-01-01 UTC on the system clock, and a certificate
	// backdated from there falls before the Matter epoch.
	authority, err := ca.New(context.Background(), ca.Config{Store: &ca.MemoryStore{}, Clock: h.clock})
	if err != nil {
		t.Fatal(err)
	}
	h.fabric, err = commissioner.NewFabric(context.Background(), authority, commissioner.FabricConfig{FabricID: regFabricID, RootNodeID: 112233, VendorID: 0xFFF1, Label: "ours"})
	if err != nil {
		t.Fatal(err)
	}
	h.set, err = peer.NewSet(peer.Context{Exchanges: mgr, Names: names, Fabrics: h.fabric.Lookup, Resumption: &handshake.MemoryResumptionStore{}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	h.subs = interaction.NewSubscriptions(interaction.SubscriptionsConfig{})
	h.com, err = commissioner.New(commissioner.Context{Exchanges: mgr, Peers: h.set, Attestation: attestation.Unchecked(), Subscriptions: h.subs, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = h.subs.Close(context.Background())
		h.com.Close()
		h.set.Close(context.Background())
		_ = mgr.Close(context.Background())
		_ = names.Close()
	})
	return h
}

func (h *regHarness) config() RegistryConfig {
	return RegistryConfig{
		Store: h.store, Commissioner: h.com, Peers: h.set, Exchanges: h.mgr, Fabrics: []*commissioner.Fabric{h.fabric},
		Subscriptions: h.subs, Logger: slog.New(h.logs), Clock: h.clock, Node: Config{Clock: h.clock},
	}
}

func (h *regHarness) registry(t *testing.T, mutate func(*RegistryConfig)) *Registry {
	t.Helper()
	cfg := h.config()
	if mutate != nil {
		mutate(&cfg)
	}
	r, err := NewRegistry(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return r
}

// seed stores a node's record and settings.
func (h *regHarness) seed(t *testing.T, id string, rec Record, s settings) {
	t.Helper()
	values, err := rec.encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveEntries(context.Background(), id, map[store.SettingKey]entryFields{entryRecord: values}); err != nil {
		t.Fatal(err)
	}
	sv, err := s.encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveEntries(context.Background(), id, map[store.SettingKey]entryFields{entrySettings: sv}); err != nil {
		t.Fatal(err)
	}
}

func commissionedRecord(nodeID datatype.NodeID) Record {
	return Record{
		PeerAddress:       &exchange.PeerAddress{FabricIndex: 1, NodeID: nodeID},
		Addresses:         []NetworkAddress{{IP: netip.MustParseAddr("fd00::10"), Port: 5540}},
		DiscoveredAt:      time.UnixMilli(1_800_000_000_000),
		CommissionedAt:    time.UnixMilli(1_800_000_001_000),
		FabricIndexOnPeer: 2,
	}
}

func ids(nodes []*Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID())
	}
	return out
}

// TestRegistryConfig: the dependencies are required.
func TestRegistryConfig(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	for name, mutate := range map[string]func(*RegistryConfig){
		"commissioner": func(c *RegistryConfig) { c.Commissioner = nil },
		"peers":        func(c *RegistryConfig) { c.Peers = nil },
		"exchanges":    func(c *RegistryConfig) { c.Exchanges = nil },
		"fabrics":      func(c *RegistryConfig) { c.Fabrics = nil },
		"nil fabric":   func(c *RegistryConfig) { c.Fabrics = []*commissioner.Fabric{nil} },
	} {
		cfg := h.config()
		mutate(&cfg)
		if _, err := NewRegistry(context.Background(), cfg); !errors.Is(err, ErrConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Defaults: a memory store, the system clock, a discarding logger.
	r, err := NewRegistry(context.Background(), RegistryConfig{Commissioner: h.com, Peers: h.set, Exchanges: h.mgr, Fabrics: []*commissioner.Fabric{h.fabric}})
	if err != nil || r.Size() != 0 {
		t.Fatalf("%v %d", err, r.Size())
	}
	_ = r.Close(t.Context())
	failing := h.config()
	failing.Store = &idsFailingStore{}
	if _, err := NewRegistry(context.Background(), failing); err == nil {
		t.Fatal("a store that cannot list its nodes")
	}
}

type idsFailingStore struct{ MemoryStore }

func (*idsFailingStore) NodeIDs(context.Context) ([]string, error) { return nil, errors.New("down") }

// TestRegistryRestore: every stored node is restored (the restore loop of
// Peers.ts:150-167 at 2fc8945be), here in id order, where matter.js takes
// the order of its stores (knownIds, ClientNodeStores.ts:117-121); a
// commissioned one is bound to its protocol peer from its record (#bindPeer,
// CommissioningClient.ts:810-839); a node that cannot load is logged and
// kept, unavailable; the id counter passes every stored peerN
// (#nextAutomaticId, ClientNodeStores.ts:47-57).
func TestRegistryRestore(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	h.seed(t, "peer1", commissionedRecord(0x10), settings{})
	h.seed(t, "peer3", Record{DeviceIdentifier: "CAFE", DiscoveredAt: time.UnixMilli(1_800_000_000_000)}, settings{})
	h.seed(t, "peer12x", Record{}, settings{}) // the leading digits count: next id past 12
	h.seed(t, "kitchen", Record{}, settings{})
	foreign := commissionedRecord(0x11)
	foreign.PeerAddress.FabricIndex = 9
	h.seed(t, "foreign", foreign, settings{})
	_ = h.store.SaveEntries(context.Background(), "broken", map[store.SettingKey]entryFields{entryRecord: {recHostname: {0xFF}}})

	r := h.registry(t, nil)
	if got := ids(r.Nodes()); !slices.Equal(got, []string{"broken", "foreign", "kitchen", "peer1", "peer12x", "peer3"}) {
		t.Fatalf("restored %v", got)
	}
	for _, id := range []string{"broken", "foreign"} {
		if n := r.Get(id); n.LoadError() == nil || n.IsCommissioned() {
			t.Fatalf("%s: load error %v, commissioned %v", id, n.LoadError(), n.IsCommissioned())
		}
	}
	if !h.logs.has("matter.controller.client.registry.load_failed") {
		t.Fatal("no load_failed")
	}
	addr := exchange.PeerAddress{FabricIndex: 1, NodeID: 0x10}
	p := h.set.Get(addr)
	n := r.Get("peer1")
	if p == nil || n.peer() != p || r.GetByAddress(addr) != n || r.GetByAddress(exchange.PeerAddress{FabricIndex: 1, NodeID: 1}) != nil {
		t.Fatal("peer1 is not bound to its peer")
	}
	d := p.Descriptor()
	if d.OperationalAddress.String() != "[fd00::10]:5540" {
		t.Fatalf("the peer's descriptor %+v", d)
	}
	if got := ids(r.Commissioned()); !slices.Equal(got, []string{"peer1"}) {
		t.Fatalf("commissioned %v", got)
	}
	if r.Get("peer3").peer() != nil || r.Get("nope") != nil || r.Size() != 6 {
		t.Fatal("peer3 is bound")
	}
	if _, err := r.Get("peer3").Read(t.Context(), ReadRequest{}); !errors.Is(err, ErrNotCommissioned) {
		t.Fatalf("an unbound node read: %v", err)
	}
	// ForAddress allocates past peer12.
	n13, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0x20}, "")
	if err != nil || n13.ID() != "peer13" || !n13.IsCommissioned() || n13.peer() == nil || n13.Record().DiscoveredAt.IsZero() {
		t.Fatalf("ForAddress %v %v", n13, err)
	}
	if again, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0x20}, ""); err != nil || again != n13 {
		t.Fatal("ForAddress created a second node")
	}
	if _, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 4, NodeID: 0x20}, ""); !errors.Is(err, ErrForeignFabric) {
		t.Fatalf("a foreign fabric: %v", err)
	}
	if _, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0x21}, "kitchen"); !errors.Is(err, ErrConfig) {
		t.Fatalf("a taken id: %v", err)
	}
	if own, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0x22}, "hall"); err != nil || own.ID() != "hall" {
		t.Fatalf("an own id: %v", err)
	}
	// A restored record keeps its discovery time; a new node takes now.
	if !r.Get("peer3").Record().DiscoveredAt.Equal(time.UnixMilli(1_800_000_000_000)) || !r.Get("kitchen").Record().DiscoveredAt.Equal(h.clock.Now()) {
		t.Fatal("discovery times")
	}
}

// TestRegistryAutoStart: Peers.#nodeOnline starts the commissioned,
// enabled nodes only; #nodeOffline stops them.
func TestRegistryAutoStart(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	h.seed(t, "peer1", commissionedRecord(0x10), settings{})
	h.seed(t, "peer2", commissionedRecord(0x11), settings{disabled: true})
	h.seed(t, "peer3", Record{}, settings{})
	r := h.registry(t, func(c *RegistryConfig) { c.AutoStart = true })
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !r.Get("peer1").isStarted() || r.Get("peer2").isStarted() || r.Get("peer3").isStarted() {
		t.Fatal("the wrong nodes started")
	}
	if err := r.Stop(t.Context()); err != nil || r.Get("peer1").isStarted() {
		t.Fatalf("Stop: %v", err)
	}
	// Without AutoStart nothing starts.
	manual := newRegHarness(t)
	manual.seed(t, "peer1", commissionedRecord(0x10), settings{})
	mr := manual.registry(t, nil)
	_ = mr.Start(t.Context())
	if mr.Get("peer1").isStarted() {
		t.Fatal("started without AutoStart")
	}
	// A node that fails to start is logged; the others start.
	failing := newRegHarness(t)
	failing.seed(t, "peer1", commissionedRecord(0x10), settings{})
	failing.seed(t, "peer2", commissionedRecord(0x11), settings{})
	fr := failing.registry(t, func(c *RegistryConfig) { c.AutoStart = true })
	_ = fr.Get("peer1").Close(t.Context())
	_ = fr.Start(t.Context())
	if !failing.logs.has("matter.controller.client.registry.start_failed") || !fr.Get("peer2").isStarted() {
		t.Fatal("a failing start stopped the loop")
	}
	if err := r.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(t.Context()); err != nil {
		t.Fatal("Close is not idempotent")
	}
	if err := r.Start(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Start after Close: %v", err)
	}
	if _, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0x30}, ""); !errors.Is(err, ErrClosed) {
		t.Fatalf("ForAddress after Close: %v", err)
	}
	// The store keeps the nodes across Close.
	if ids, _ := h.store.NodeIDs(context.Background()); len(ids) != 3 {
		t.Fatalf("stored %v", ids)
	}
}

// TestRegistryErase: erase deletes every node (Peers.ts:513-532 at
// 2fc8945be): store, registry and protocol peer. The node whose deletion
// fails is not covered here.
func TestRegistryErase(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	h.seed(t, "peer1", commissionedRecord(0x10), settings{})
	h.seed(t, "peer2", Record{}, settings{})
	r := h.registry(t, nil)
	r.Erase(t.Context())
	if r.Size() != 0 || h.set.Get(exchange.PeerAddress{FabricIndex: 1, NodeID: 0x10}) != nil {
		t.Fatal("Erase left nodes")
	}
	if ids, _ := h.store.NodeIDs(context.Background()); len(ids) != 0 {
		t.Fatalf("stored %v", ids)
	}
}

// TestRegistryBuildsWholeNodes (go-fabric#169): a node exists only as a
// registry's, so every node it builds — restored and new — has its owner,
// the registry's image quota and an ICD client; the template's fields
// reach it and the per-node ones are the registry's.
func TestRegistryBuildsWholeNodes(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	h.seed(t, "peer1", commissionedRecord(0x10), settings{})
	const quota = 4096
	r := h.registry(t, func(cfg *RegistryConfig) {
		cfg.MaxImageBytesPerNode = quota
		cfg.Node.EventHistory = 7
	})
	fresh, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0x20}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []*Node{r.Get("peer1"), fresh} {
		if n.owner != r || n.icd == nil {
			t.Fatalf("node %q: owner %p (registry %p), ICD client %v", n.ID(), n.owner, r, n.icd)
		}
		if got := n.s.quota(); got != quota {
			t.Fatalf("node %q: image quota %d, want %d", n.ID(), got, quota)
		}
		if n.cfg.EventHistory != 7 || n.cfg.Store != Store(h.store) {
			t.Fatalf("node %q: event history %d, store %T", n.ID(), n.cfg.EventHistory, n.cfg.Store)
		}
	}
}
