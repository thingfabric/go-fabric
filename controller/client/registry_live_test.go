// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/device"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// liveRegistry is the AK harness without its commissioning: a node.Node
// with one plug, and the controller — exchange manager, DNS-SD cache with
// the node's operational record injected, one fabric labelled "live",
// peer set, subscription registry, commissioner — whose client nodes a
// Registry on a SQLite store holds.
type liveRegistry struct {
	lv     *live
	db     *sql.DB
	store  *sqlstore.Store
	mgr    *exchange.Manager
	set    *peer.Set
	com    *commissioner.Commissioner
	fabric *commissioner.Fabric
	subs   *interaction.Subscriptions
	clock  *fakeClock
	hooks  *liveRegHooks
}

// liveRegHooks records what the registry's nodes report.
type liveRegHooks struct {
	mu      sync.Mutex
	alive   int
	startUp int
	changed chan struct{}
}

// observe registers the recorder on every node of r.
func (h *liveRegHooks) observe(r *client.Registry) {
	r.OnNodeSubscriptionAlive(func(context.Context, *client.Node) {
		h.mu.Lock()
		h.alive++
		h.mu.Unlock()
	})
	r.OnNodeEvent(func(_ context.Context, _ *client.Node, e client.RecordedEvent) {
		if e.Path.Cluster == basicinfo.ClusterID && e.Path.Event == basicinfo.EventStartUp {
			h.mu.Lock()
			h.startUp++
			h.mu.Unlock()
		}
	})
	r.OnNodeChanged(func(context.Context, *client.Node) {
		select {
		case h.changed <- struct{}{}:
		default:
		}
	})
}

func (h *liveRegHooks) count(f *int) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return *f
}

func newLiveRegistryHarness(t *testing.T) *liveRegistry {
	t.Helper()
	lr := &liveRegistry{lv: &live{dbPath: filepath.Join(t.TempDir(), "node.db")}, clock: newFakeClock(), hooks: &liveRegHooks{changed: make(chan struct{}, 1024)}}
	lv := lr.lv
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	lv.addr = l.LocalAddr()
	lv.node, lv.srv = liveNodeAt(t, lv.dbPath, func() *net.UDPAddr { return lv.addr })
	lr.mgr, err = exchange.NewManager(l, exchange.Config{Version: versiontest.Profile(), Logger: discardLog()})
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.ServeOrdered(serveCtx, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) { lr.mgr.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	conn := &fakeMDNS{out: make(chan mdns.QueryResponse, 64)}
	names := discovery.NewNames(conn, discardLog())
	authority, err := ca.New(context.Background(), ca.Config{Store: &ca.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	lr.fabric, err = commissioner.NewFabric(context.Background(), authority, commissioner.FabricConfig{FabricID: liveFabricID, RootNodeID: liveController, VendorID: 0xFFF1, Label: "live"})
	if err != nil {
		t.Fatal(err)
	}
	resumption := &handshake.MemoryResumptionStore{}
	lr.set, err = peer.NewSet(peer.Context{Exchanges: lr.mgr, Names: names, Fabrics: lr.fabric.Lookup, Resumption: resumption, Logger: discardLog(), Interfaces: []string{"held0"}})
	if err != nil {
		t.Fatal(err)
	}
	lr.subs = interaction.NewSubscriptions(interaction.SubscriptionsConfig{Logger: discardLog()})
	lv.reg = lr.subs
	lr.com, err = commissioner.New(commissioner.Context{
		Exchanges: lr.mgr, Peers: lr.set, Attestation: attestation.TestStore(), Logger: discardLog(),
		Subscriptions: lr.subs, Fabrics: []*commissioner.Fabric{lr.fabric}, Resumption: resumption,
	})
	if err != nil {
		t.Fatal(err)
	}
	lr.db, err = store.OpenSQLite(filepath.Join(t.TempDir(), "controller.db"), "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlstore.Apply(context.Background(), lr.db, nil); err != nil {
		t.Fatal(err)
	}
	lr.store = sqlstore.New(lr.db)
	t.Cleanup(func() {
		_ = lr.subs.Close(context.Background())
		lr.com.Close()
		lr.set.Close(context.Background())
		_ = lr.mgr.Close(context.Background())
		stop()
		<-served
		_ = names.Close()
		_ = lr.db.Close()
	})
	nodeAddr, err := net.ResolveUDPAddr("udp", lv.node.Bridge().LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	op := discovery.OperationalQName(lr.fabric.Identity.CompressedFabricID, liveNode)
	hdr := func(name string, typ uint16) dns.RR_Header {
		return dns.RR_Header{Name: dns.Fqdn(name), Rrtype: typ, Class: dns.ClassINET | 0x8000, Ttl: 120}
	}
	msg := new(dns.Msg)
	msg.Response = true
	msg.Answer = []dns.RR{
		&dns.SRV{Hdr: hdr(op, dns.TypeSRV), Target: "live-node.local.", Port: uint16(nodeAddr.Port)}, //nolint:gosec // a test port
		&dns.TXT{Hdr: hdr(op, dns.TypeTXT), Txt: []string{"SII=500", "SAI=300"}},
		&dns.A{Hdr: hdr("live-node.local", dns.TypeA), A: net.ParseIP("127.0.0.1").To4()},
	}
	b, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	conn.out <- mdns.QueryResponse{Msg: b}
	for _, ep := range lv.node.Bridge().Topology().Bridged() {
		if ep.SourceKey != nil && ep.SourceKey.String() == "plug:1" {
			lv.plugEP = uint16(ep.ID)
		}
	}
	if lv.plugEP == 0 {
		t.Fatal("the plug has no endpoint")
	}
	return lr
}

func (lr *liveRegistry) registry(t *testing.T) *client.Registry {
	t.Helper()
	r, err := client.NewRegistry(context.Background(), client.RegistryConfig{
		Store: lr.store, Commissioner: lr.com, Peers: lr.set, Exchanges: lr.mgr, Fabrics: []*commissioner.Fabric{lr.fabric},
		Subscriptions: lr.subs, AutoStart: true, Logger: discardLog(), Clock: lr.clock,
		Node: client.Config{Logger: discardLog(), Rand: func() float64 { return 0 }},
	})
	if err != nil {
		t.Fatal(err)
	}
	lr.hooks.observe(r)
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return r
}

// ownFabricLabel reads OperationalCredentials.Fabrics through the node
// (fabric-filtered: our entry) and returns its label.
func ownFabricLabel(ctx context.Context, t *testing.T, n *client.Node) string {
	t.Helper()
	rep, err := n.Read(ctx, client.ReadRequest{
		Attributes:           []im.ConcreteAttributePath{attrPath(0, opCreds, opCredsFabrics)},
		IncludeKnownVersions: true,
	})
	if err != nil {
		t.Fatalf("reading Fabrics: %v", err)
	}
	v, ok := rep.Value(0, opCreds, opCredsFabrics)
	if !ok || len(v.Children) != 1 {
		t.Fatalf("Fabrics %+v", v)
	}
	for _, f := range v.Children {
		for _, c := range f.Children {
			if c.El.Tag.Number == 5 {
				s, _ := spec.DecodeString(c)
				return s
			}
		}
	}
	t.Fatal("no label")
	return ""
}

func (lr *liveRegistry) waitAlive(t *testing.T, after int) {
	t.Helper()
	waitUntil60(t, "a SubscriptionAlive", func() bool { return lr.hooks.count(&lr.hooks.alive) > after })
}

// waitUntil60 polls cond on the wall clock: the live tests run a real
// node and controller on UDP loopback sockets (udp.New on 127.0.0.1),
// whose reads no synctest bubble holds and no site paces. It is the
// package's one poll.
func waitUntil60(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func onOffOf(n *client.Node, ep datatype.EndpointNumber) any {
	e := n.Endpoint(ep)
	if e == nil {
		return nil
	}
	c := e.Cluster(onoffdef.ClusterID)
	if c == nil {
		return nil
	}
	v, _ := c.Decoded(onoffdef.AttrOnOff)
	return v
}

// TestLiveRegistry: the registry over a commissioned node.Node, on a
// SQLite store — a device found and commissioned through the registry
// (Peers.forDescriptor, CommissioningClient.commission), the fabric label
// reconciled once per start (NetworkClient.#reconcileFabricLabel), the
// registry restored from the database and auto-started (Peers.initialize,
// #nodeOnline), the device's restart answered by the startUp reaction
// (Peers.#onStartUp), the node decommissioned (ClientNode.decommission),
// and a commissionable node culled (#cullExpiredNodesAndAddresses).
func TestLiveRegistry(t *testing.T) {
	t.Parallel()
	lr := newLiveRegistryHarness(t)
	lv := lr.lv
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	r := lr.registry(t)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Found and commissioned.
	nodeAddr := netip.MustParseAddrPort(lv.node.Bridge().LocalAddr())
	n, err := r.ForDevice(ctx, discovery.Device{InstanceID: "live", Addresses: []discovery.Address{{IP: nodeAddr.Addr(), Port: nodeAddr.Port()}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := n.Record(); n.ID() != "peer1" || n.IsCommissioned() || len(rec.Addresses) != 1 || rec.DiscoveredAt.IsZero() {
		t.Fatalf("found %s %+v", n.ID(), rec)
	}
	if err := r.Commission(ctx, n, client.CommissionOptions{Options: commissioner.Options{
		Passcode: testPasscode, NodeID: liveNode, OnAttestationFailure: attestation.Policy{On: attestation.Accept},
	}}); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	addr := exchange.PeerAddress{FabricIndex: lr.fabric.FabricIndex, NodeID: liveNode}
	rec := n.Record()
	if rec.PeerAddress == nil || *rec.PeerAddress != addr || rec.CommissionedAt.IsZero() || rec.FabricIndexOnPeer == 0 || len(rec.Addresses) != 1 {
		t.Fatalf("record after commissioning %+v", rec)
	}
	waitUntil60(t, "Connected", func() bool { return n.ConnectionState() == client.Connected })
	if !n.Seeded() || !slices.Equal(ids(r.Commissioned()), []string{"peer1"}) {
		t.Fatal("not seeded, or not the commissioned node")
	}
	if got, _ := lr.store.NodeIDs(context.Background()); !slices.Equal(got, []string{"peer1"}) {
		t.Fatalf("stored %v", got)
	}
	t.Logf("record: fabric index on peer %d, addresses %v", rec.FabricIndexOnPeer, rec.Addresses)
	// A record's link-local address on another interface than the controller is
	// held to (peer.Context.Interfaces) is not pinged; the device's own is.
	foreign := netip.MustParseAddrPort("[fe80::9%other0]:5540")
	restore := client.WithRecordAddress(n, foreign)
	if _, err := n.PingAddress(ctx, foreign); !errors.Is(err, client.ErrConfig) || !strings.Contains(err.Error(), "not held to") {
		t.Errorf("ping of %s: %v, want ErrConfig for its interface", foreign, err)
	}
	restore()
	if _, err := n.PingAddress(ctx, nodeAddr); err != nil {
		t.Errorf("ping of the device's address: %v", err)
	}

	// 2. The fabric label: the commissioner set "live"; after the first
	// SubscriptionAlive there is nothing to reconcile. Renamed, and the node
	// restarted: the next SubscriptionAlive pushes "renamed".
	lr.waitAlive(t, 0)
	client.WaitRegistry(r)
	if got := ownFabricLabel(ctx, t, n); got != "live" {
		t.Fatalf("the device's label %q", got)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lr.fabric.SetLabel(ctx, "renamed"); err != nil {
		t.Fatal(err)
	}
	alive := lr.hooks.count(&lr.hooks.alive)
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	lr.waitAlive(t, alive)
	client.WaitRegistry(r)
	if got := ownFabricLabel(ctx, t, n); got != "renamed" {
		t.Fatalf("the device's label after the reconciliation %q", got)
	}
	fabrics, err := lv.node.FabricInfos(ctx)
	if err != nil || len(fabrics) != 1 || fabrics[0].Label != "renamed" {
		t.Fatalf("the device's store: %+v %v", fabrics, err)
	}

	// 3. Restored from the database: bound to its peer, its image from the
	// cache; AutoStart resumes the subscription.
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	r2 := lr.registry(t)
	n2 := r2.Get("peer1")
	if n2 == nil || n2 == n || !n2.IsCommissioned() || n2.Record().FabricIndexOnPeer != rec.FabricIndexOnPeer {
		t.Fatal("peer1 not restored")
	}
	p := lr.set.Get(addr)
	if p == nil || p.Descriptor().OperationalAddress == nil || p.Descriptor().OperationalAddress.String() != n2.Record().Addresses[0].String() {
		t.Fatal("the restored node's peer")
	}
	if len(n2.Endpoints()) < 3 || onOffOf(n2, datatype.EndpointNumber(lv.plugEP)) == nil || n2.SubscriptionActive() {
		t.Fatalf("the restored image %v", tree(n2))
	}
	if err := r2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitUntil60(t, "the resumed subscription", n2.SubscriptionActive)
	lv.srv.Set(context.Background(), true)
	waitUntil60(t, "OnOff true", func() bool { return onOffOf(n2, datatype.EndpointNumber(lv.plugEP)) == true })

	// 4. The device restarts: its StartUp arrives over the subscription it
	// resumes, and the sessions from before the restart are given up.
	before := lr.mgr.SessionsFor(addr)
	startUps := lr.hooks.count(&lr.hooks.startUp)
	if err := lv.node.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	for _, s := range before {
		t.Logf("after the device's stop: session lost %v closed %v", s.IsPeerLost(), s.IsClosed())
	}
	lv.node, lv.srv = liveNodeAt(t, lv.dbPath, func() *net.UDPAddr { return lv.addr })
	waitUntil60(t, "the StartUp event", func() bool { return lr.hooks.count(&lr.hooks.startUp) > startUps })
	client.WaitRegistry(r2)
	after := lr.mgr.SessionsFor(addr)
	for _, s := range before {
		if slices.Contains(after, s) {
			t.Fatalf("a session from before the restart survived: %d before, %d after", len(before), len(after))
		}
	}
	t.Logf("sessions: %d before the restart, %d after", len(before), len(after))
	lv.srv.Set(context.Background(), false)
	waitUntil60(t, "OnOff false after the restart", func() bool { return onOffOf(n2, datatype.EndpointNumber(lv.plugEP)) == false })

	// 5. Decommissioned: the device's fabric is gone, so are the node, its
	// stored data and its protocol peer.
	if err := r2.Decommission(ctx, n2); err != nil {
		t.Fatalf("Decommission: %v", err)
	}
	if fabrics, err := lv.node.FabricInfos(ctx); err != nil || len(fabrics) != 0 {
		t.Fatalf("the device's fabrics after the decommission %+v %v", fabrics, err)
	}
	if len(r2.Commissioned()) != 0 || r2.Size() != 0 || lr.set.Get(addr) != nil {
		t.Fatal("the node or its peer outlived the decommission")
	}
	if got, _ := lr.store.NodeIDs(context.Background()); len(got) != 0 {
		t.Fatalf("stored %v", got)
	}

	// 6. A commissionable node the scanner does not see again is culled
	// once its lifespan ends: DefaultTTL, the Go scanner carrying no TTL.
	gone, err := r2.ForDevice(ctx, discovery.Device{InstanceID: "gone", Addresses: []discovery.Address{{IP: netip.MustParseAddr("127.0.0.1"), Port: 9}}}, "")
	if err != nil || gone.ID() != "peer2" {
		t.Fatalf("ForDevice %v %v", gone, err)
	}
	lr.clock.Advance(client.DefaultTTL - client.ExpirationInterval)
	if r2.Get("peer2") == nil {
		t.Fatal("culled before its lifespan ended")
	}
	lr.clock.Advance(2 * client.ExpirationInterval)
	if r2.Get("peer2") != nil || r2.Size() != 0 {
		t.Fatal("not culled")
	}
}

// TestLiveDecommissionWithoutAnAnswer: the device has left the fabric, and the
// controller's context ended before it answered. The command went out, so the
// node is noted as one whose removal is unfinished.
func TestLiveDecommissionWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	lr := newLiveRegistryHarness(t)
	lv := lr.lv
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	r := lr.registry(t)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	at := netip.MustParseAddrPort(lv.node.Bridge().LocalAddr())
	n, err := r.ForDevice(ctx, discovery.Device{InstanceID: "live", Addresses: []discovery.Address{{IP: at.Addr(), Port: at.Port()}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Commission(ctx, n, client.CommissionOptions{Options: commissioner.Options{
		Passcode: testPasscode, NodeID: liveNode, OnAttestationFailure: attestation.Policy{On: attestation.Accept},
	}, AutoSubscribe: client.AutoSubscribeOff}); err != nil { // a subscription would report the Leave, which confirms the removal
		t.Fatalf("Commission: %v", err)
	}
	asked, giveUp := context.WithCancel(ctx)
	defer giveUp()
	ended := make(chan struct{})
	// The device answers after this hook, so not before the controller gave up.
	lv.node.Observe(node.Observers{OnFabricRemoved: func(context.Context, node.FabricInfo) {
		giveUp()
		<-ended
	}})
	err = r.Decommission(asked, n)
	close(ended)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Decommission = %v, want the end of its context", err)
	}
	if !n.IsCommissioned() || !n.DecommissionUnfinished() {
		t.Errorf("commissioned %v, unfinished %v; want both", n.IsCommissioned(), n.DecommissionUnfinished())
	}
}

func ids(nodes []*client.Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID())
	}
	return out
}

// The registry's live harness: a node.Node with one bridged plug in
// process on a loopback socket and the system clock, and the controller
// parts the harness wires around it. (TestLiveClientNode runs on a
// fabrictest pair instead, live_test.go.)

const (
	liveFabricID     datatype.FabricID = 0x0000_0000_0000_0F0D
	liveController   datatype.NodeID   = 112233
	liveNode         datatype.NodeID   = 0x0000_0000_0000_4323
	liveDiscriminate uint16            = 3840
	testPasscode     uint32            = 20202021
)

// plug is a bridged OnOffPlugInUnit holding an onoff.Server.
type plug struct{ srv *onoff.Server }

func (p *plug) Spec() endpoint.Spec {
	return endpoint.Spec{
		StableKey: endpoint.StringKey("plug:1"), DeviceType: device.OnOffPlugInUnitID, FriendlyName: "plug", Source: p,
	}
}

func (p *plug) MatterDeviceType() datatype.DeviceTypeID { return device.OnOffPlugInUnitID }

func (p *plug) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{p.srv}
}

// fakeMDNS is an mDNS socket that sends nowhere and receives what the test
// injects.
type fakeMDNS struct{ out chan mdns.QueryResponse }

func (f *fakeMDNS) Send([]byte) error                    { return nil }
func (f *fakeMDNS) Responses() <-chan mdns.QueryResponse { return f.out }
func (f *fakeMDNS) Close() error                         { return nil }

type resolverFunc func(ctx context.Context, cfid [8]byte, nodeID datatype.NodeID) ([]*net.UDPAddr, error)

func (f resolverFunc) ResolveOperational(ctx context.Context, cfid [8]byte, nodeID datatype.NodeID) (bridge.OperationalInstance, error) {
	addrs, err := f(ctx, cfid, nodeID)
	return bridge.OperationalInstance{Addresses: addrs}, err
}

func discardLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// liveNodeAt builds a node with one plug on the database at path, the
// controller's address as its operational resolver's answer.
func liveNodeAt(t *testing.T, path string, controllerAddr func() *net.UDPAddr) (*node.Node, *onoff.Server) {
	t.Helper()
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	n, err := node.New(context.Background(), node.Config{
		Surface:            surface.Policies{Version: surface.Matter16},
		Network:            node.Network{Listen: "127.0.0.1:0", PreferIPv4: true, MDNS: node.MDNSAdvertiser{Advertiser: mdns.NewNoop()}},
		Commissioning:      node.Commissioning{Passcode: testPasscode, Discriminator: liveDiscriminate, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
		BasicInformation: node.BasicInformation{
			VendorName: "go-fabric test", ProductName: "client live test", NodeLabel: "live node", SerialNumber: "CL-1",
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		},
		Store:  node.StoreDB{DB: db},
		Logger: discardLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(context.Background(), &plug{srv: srv}); err != nil {
		t.Fatal(err)
	}
	n.Bridge().AttachOperationalResolver(resolverFunc(func(context.Context, [8]byte, datatype.NodeID) ([]*net.UDPAddr, error) {
		return []*net.UDPAddr{controllerAddr()}, nil
	}))
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	return n, srv
}

// live is the registry harness's node: one plug, on a loopback socket.
type live struct {
	node   *node.Node
	srv    *onoff.Server
	dbPath string
	addr   *net.UDPAddr
	reg    *interaction.Subscriptions
	plugEP uint16
}
