// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/device"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/internal/storeimage"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/tlv"
)

const testPasscode = 20202021

// nodeDB is a node's database with its schemas (node.New).
var nodeDB = storeimage.NewTemplate(storeimage.New(store.Apply), sqlitestore.Apply)

// openDB opens a file-backed SQLite database with the module's opener, as
// the node opens its own file (node/store_path.go), without waiting for the
// disk. A new file has the node's tables already.
func openDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := nodeDB.Create(path); err != nil && !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(path, "synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// minimalConfig is a small configuration New accepts.
func minimalConfig(db *sql.DB) node.Config {
	return node.Config{
		Surface:       surface.Policies{Version: surface.Matter16},
		Commissioning: node.Commissioning{Passcode: testPasscode, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: node.ProductDescription{
			VendorID: 0xFFF1, ProductID: 0x8001,
		},
		BasicInformation: node.BasicInformation{
			VendorName: "go-fabric test", ProductName: "node test", NodeLabel: "test node", SerialNumber: "NODE-TEST-1",
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		},
		Store:  node.StoreDB{DB: db},
		Logger: slog.New(slog.DiscardHandler),
		// A unit test publishes nothing on the network: its advertiser is
		// the no-op one (a test that watches the records sets its own).
		Network: node.Network{Listen: "127.0.0.1:0", PreferIPv4: true, MDNS: node.MDNSAdvertiser{Advertiser: mdns.NewNoop()}},
	}
}

func newNode(t *testing.T, cfg node.Config) *node.Node {
	t.Helper()
	n, err := node.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	return n
}

// plug is a stub bridged OnOffPlugInUnit (0x010A) holding an onoff.Server.
type plug struct {
	key string
	srv *onoff.Server
}

func newPlug(t *testing.T, key string) *plug {
	t.Helper()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	return &plug{key: key, srv: srv}
}

func (p *plug) Spec() endpoint.Spec {
	return endpoint.Spec{
		StableKey:    endpoint.StringKey(p.key),
		DeviceType:   device.OnOffPlugInUnitID,
		FriendlyName: p.key,
		Source:       p,
	}
}

func (p *plug) MatterDeviceType() datatype.DeviceTypeID { return device.OnOffPlugInUnitID }

func (p *plug) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{p.srv}
}

// endpointOf returns the endpoint number the live topology gave key.
func endpointOf(t *testing.T, n *node.Node, key string) (datatype.EndpointNumber, bool) {
	t.Helper()
	topo := n.Bridge().Topology()
	if topo == nil {
		return 0, false
	}
	for _, ep := range topo.Bridged() {
		if ep.SourceKey != nil && ep.SourceKey.String() == key {
			return ep.ID, true
		}
	}
	return 0, false
}

func uintList(v bridgetest.TLV) []uint64 {
	out := make([]uint64, 0, len(v.Children))
	for _, c := range v.Children {
		out = append(out, c.Uint)
	}
	return out
}

// TestNodeServesPASEReadAndSubscription is the facade's end-to-end proof
// that New wires the ports bridge/bridge.go lists: a commissioner
// completes PASE over UDP (the PASE provider and the node's own
// commissioning window, the session lookup, the ACK tracker), reads the
// root (its PartsList too) and a bridged endpoint through the dispatcher,
// then commissions the node and holds a subscription over the CASE session
// that primes the Aggregator's PartsList and reports its change (the
// subscription manager, Reassemble). The subscription rides
// CASE because a controller subscribes only to a commissioned peer
// (matter.js packages/protocol/src/action/client/ClientInteraction.ts:1039-1042
// at 2fc8945be).
func TestNodeServesPASEReadAndSubscription(t *testing.T) {
	t.Parallel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	ctx := context.Background()
	if err := n.Aggregator().Add(ctx, newPlug(t, "plug:1")); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !n.Bridge().CommissioningWindow().IsOpen(context.Background()) {
		t.Fatal("an uncommissioned node did not open its own window")
	}
	plugEP, ok := endpointOf(t, n, "plug:1")
	if !ok {
		t.Fatal("plug:1 not in the topology")
	}

	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	s, err := c.PASE(ctx)
	if err != nil {
		t.Fatalf("PASE: %v", err)
	}

	root, err := s.Read(ctx,
		attr(0, 0x0028, 0x0001), // BasicInformation VendorName
		attr(0, 0x0028, 0x0005), // NodeLabel
		attr(0, 0x001D, 0x0003), // root Descriptor PartsList
	)
	if err != nil {
		t.Fatalf("read root: %v", err)
	}
	if got, _ := root.Value(0, 0x0028, 0x0001); got.String != "go-fabric test" {
		t.Errorf("VendorName %q", got.String)
	}
	if got, _ := root.Value(0, 0x0028, 0x0005); got.String != "test node" {
		t.Errorf("NodeLabel %q", got.String)
	}
	if got, _ := root.Value(0, 0x001D, 0x0003); !slices.Equal(uintList(got), []uint64{1, uint64(plugEP)}) {
		t.Errorf("root PartsList %v, want [1 %d]", uintList(got), plugEP)
	}
	bridged, err := s.Read(ctx, attr(plugEP, onoffdef.ClusterID, onoffdef.AttrOnOff))
	if err != nil {
		t.Fatalf("read bridged: %v", err)
	}
	if v, ok := bridged.Value(plugEP, onoffdef.ClusterID, onoffdef.AttrOnOff); !ok || v.Bool {
		t.Errorf("bridged OnOff %+v (%v), want false", v, ok)
	}

	s.Close()
	// The device accepts the next PBKDFParamRequest once it has handled the
	// CloseSession ([waitNoPASE] has why the test waits for that).
	waitNoPASE(t, n)
	s, err = c.Commission(ctx)
	if err != nil {
		t.Fatalf("Commission: %v", err)
	}
	sub, err := s.Subscribe(ctx, 0, 60, attr(1, 0x001D, 0x0003))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if got, _ := sub.Priming.Value(1, 0x001D, 0x0003); !slices.Equal(uintList(got), []uint64{uint64(plugEP)}) {
		t.Errorf("priming Aggregator PartsList %v", uintList(got))
	}
	if sub.ID == 0 {
		t.Fatal("SubscribeResponse without a SubscriptionID")
	}

	if err := n.Aggregator().Add(ctx, newPlug(t, "plug:2")); err != nil {
		t.Fatalf("Add after Start: %v", err)
	}
	plug2, ok := endpointOf(t, n, "plug:2")
	if !ok {
		t.Fatal("plug:2 not reassembled into the topology")
	}
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		report, err := s.NextReport(deadline)
		if err != nil {
			t.Fatalf("no report after the Aggregator changed: %v", err)
		}
		if v, ok := report.Value(1, 0x001D, 0x0003); ok {
			if got := uintList(v); !slices.Equal(got, []uint64{uint64(plugEP), uint64(plug2)}) {
				t.Errorf("reported PartsList %v", got)
			}
			break
		}
	}
}

// TestStartStopIdempotent: Start twice is one start (matter.js Node.start,
// Node.ts:114-130), Stop twice one stop, and a stopped node does not
// start again, where matter.js's does
// (BD-Matter-Bridge-StartDuringStopRefused).
func TestStartStopIdempotent(t *testing.T) {
	t.Parallel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	ctx := context.Background()
	for range 2 {
		if err := n.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
	}
	for range 2 {
		if err := n.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	}
	if err := n.Start(ctx); !errors.Is(err, node.ErrStopped) {
		t.Errorf("Start after Stop: %v", err)
	}
}

// TestStopWithoutStart: Stop of a node that never started returns no error.
func TestStopWithoutStart(t *testing.T) {
	t.Parallel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	if err := n.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestRunStopsWithTheContext: Run starts the node and stops it when its
// context ends. matter.js's `run` (Node.ts:183-186) starts the node and
// waits until it is closed; it takes no context.
func TestRunStopsWithTheContext(t *testing.T) {
	t.Parallel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Run(ctx) }()
	waitLive(t, "the running node's topology", func() bool { return n.Bridge().Topology() != nil })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
	if err := n.Start(context.Background()); !errors.Is(err, node.ErrStopped) {
		t.Errorf("Start after Run: %v", err)
	}
}

// TestAggregatorAcrossRestart: Add before and after Start, Remove and
// Forget on a complete set, and a restart on the same database. An
// endpoint kept across the restart keeps its number
// (BD-Matter-EndpointID-Persistent); one removed keeps its reservation
// across the restart and gets its number back, as a closed matter.js
// endpoint does (deactivateDescendant,
// packages/node/src/node/server/ServerEndpointInitializer.ts:67-69 at
// 2fc8945be); one forgotten and added again gets a fresh one, as
// the allocator never reissues a released number
// (BD-Matter-EndpointNumber-Monotonic).
//
// matter.js's delete() erases the endpoint's storage
// (packages/node/src/endpoint/Endpoint.ts:961-966).
func TestAggregatorAcrossRestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "node.db")
	ctx := context.Background()

	n := newNode(t, minimalConfig(openDB(t, path)))
	a, b, c := newPlug(t, "plug:a"), newPlug(t, "plug:b"), newPlug(t, "plug:c")
	if err := n.Aggregator().Add(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, c); err != nil {
		t.Fatal(err)
	}
	idA, okA := endpointOf(t, n, "plug:a")
	idB, okB := endpointOf(t, n, "plug:b")
	idC, okC := endpointOf(t, n, "plug:c")
	if !okA || !okB || !okC || idA == idB || idB == idC {
		t.Fatalf("endpoints a=%d (%v) b=%d (%v) c=%d (%v)", idA, okA, idB, okB, idC, okC)
	}
	if got := len(n.Aggregator().Endpoints()); got != 3 {
		t.Errorf("Endpoints() has %d entries", got)
	}
	if err := n.Aggregator().Remove(ctx, endpoint.StringKey("plug:a")); err != nil {
		t.Fatal(err)
	}
	if _, ok := endpointOf(t, n, "plug:a"); ok {
		t.Error("removed endpoint still in the topology")
	}
	if err := n.Aggregator().Forget(ctx, endpoint.StringKey("plug:c")); err != nil {
		t.Fatal(err)
	}
	if _, ok := endpointOf(t, n, "plug:c"); ok {
		t.Error("forgotten endpoint still in the topology")
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	m := newNode(t, minimalConfig(openDB(t, path)))
	if err := m.Aggregator().Add(ctx, newPlug(t, "plug:b")); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// A set without plug:a: its reservation outlives the restart.
	if err := m.Aggregator().Add(ctx, newPlug(t, "plug:a")); err != nil {
		t.Fatal(err)
	}
	if err := m.Aggregator().Add(ctx, newPlug(t, "plug:c")); err != nil {
		t.Fatal(err)
	}
	if got, _ := endpointOf(t, m, "plug:b"); got != idB {
		t.Errorf("plug:b endpoint %d after the restart, want %d", got, idB)
	}
	if got, _ := endpointOf(t, m, "plug:a"); got != idA {
		t.Errorf("re-added plug:a endpoint %d, want its reserved number %d", got, idA)
	}
	if got, _ := endpointOf(t, m, "plug:c"); got == idC || got == 0 {
		t.Errorf("re-added plug:c endpoint %d, want a fresh number (was %d)", got, idC)
	}
}

// TestAggregatorRefusals: a missing or duplicate key, an unknown removal.
func TestAggregatorRefusals(t *testing.T) {
	t.Parallel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	ctx := context.Background()
	agg := n.Aggregator()
	if err := agg.Add(ctx, keyless{}); !errors.Is(err, node.ErrNoStableKey) {
		t.Errorf("keyless Add: %v", err)
	}
	if err := agg.Add(ctx, newPlug(t, "p")); err != nil {
		t.Fatal(err)
	}
	if err := agg.Add(ctx, newPlug(t, "p")); !errors.Is(err, node.ErrDuplicateKey) {
		t.Errorf("duplicate Add: %v", err)
	}
	if err := agg.Remove(ctx, endpoint.StringKey("q")); !errors.Is(err, node.ErrUnknownKey) {
		t.Errorf("unknown Remove: %v", err)
	}
	if err := agg.Remove(ctx, nil); !errors.Is(err, node.ErrNoStableKey) {
		t.Errorf("nil Remove: %v", err)
	}
	if err := agg.Remove(ctx, endpoint.StringKey("p")); err != nil {
		t.Errorf("Remove before Start: %v", err)
	}
	if err := agg.IncreaseConfigurationVersions(context.Background(), endpoint.StringKey("p")); !errors.Is(err, node.ErrNotStarted) {
		t.Errorf("IncreaseConfigurationVersions before Start: %v, want ErrNotStarted", err)
	}
}

type keyless struct{}

func (keyless) Spec() endpoint.Spec { return endpoint.Spec{} }

// TestPersistedLabelAndConfigurationVersion: a NodeLabel the store holds
// for a bridged endpoint is served after a start, and a raised
// ConfigurationVersion is persisted and served after a restart
// (node/persist.go).
func TestPersistedLabelAndConfigurationVersion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "node.db")
	ctx := context.Background()
	n := newNode(t, minimalConfig(openDB(t, path)))
	if err := n.Store().SetSetting(ctx, store.Setting("bridged_node_label.plug:1"), "Kitchen"); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, newPlug(t, "plug:1")); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ep, _ := endpointOf(t, n, "plug:1")
	if label := n.Bridge().Topology().FindByID(ep).NodeLabel(); label != "Kitchen" {
		t.Errorf("bridged NodeLabel %q", label)
	}
	before := n.Bridge().Topology().FindByID(ep).ConfigurationVersion()
	if err := n.Aggregator().IncreaseConfigurationVersions(ctx, endpoint.StringKey("plug:1")); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().IncreaseConfigurationVersions(ctx, endpoint.StringKey("nope")); !errors.Is(err, node.ErrUnknownKey) {
		t.Errorf("unknown key: %v", err)
	}
	raised := n.Bridge().Topology().FindByID(ep).ConfigurationVersion()
	if raised == before {
		t.Fatalf("ConfigurationVersion %v not raised", raised)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	m := newNode(t, minimalConfig(openDB(t, path)))
	if err := m.Aggregator().Add(ctx, newPlug(t, "plug:1")); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.Bridge().Topology().FindByID(ep).ConfigurationVersion(); got != raised {
		t.Errorf("ConfigurationVersion %v after the restart, want %v", got, raised)
	}
}

// readAttr reads one attribute of the root or the Aggregator off the live
// topology's attached cluster set.
func readAttr(t *testing.T, topo *endpoint.Topology, ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) any {
	t.Helper()
	e := topo.FindByID(ep)
	if e == nil {
		t.Fatalf("endpoint %d missing", ep)
	}
	for _, srv := range e.AttachedClusterServers() {
		if srv.MatterDescribe().ID == cluster {
			v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
			return v
		}
	}
	t.Fatalf("endpoint %d has no cluster 0x%04X", ep, cluster)
	return nil
}

// TestPairingCodes: the codes of the configured passcode.
func TestPairingCodes(t *testing.T) {
	t.Parallel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	p, err := n.SetupPayload()
	qr, manual := p.QR, p.Manual
	if err != nil {
		t.Fatal(err)
	}
	if len(qr) < 4 || qr[:3] != "MT:" || len(manual) != 11 {
		t.Errorf("qr %q manual %q", qr, manual)
	}
	if fabrics, err := n.FabricInfos(context.Background()); err != nil || len(fabrics) != 0 {
		t.Errorf("fabrics %v %v", fabrics, err)
	}
	if n.Root().BasicInformation == nil || len(n.Root().Servers()) == 0 {
		t.Error("root servers missing")
	}
}

// TestConfigValidate: Config.Validate and New refuse the values out of range
// and the missing parts listed with ErrInvalidConfig, and Validate accepts
// minimalConfig.
func TestConfigValidate(t *testing.T) {
	t.Parallel()
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	cases := []struct {
		name string
		mod  func(*node.Config)
	}{
		{"discriminator", func(c *node.Config) { c.Commissioning.Discriminator = 0x1000 }},
		{"passcode trivial", func(c *node.Config) { c.Commissioning.Passcode = 11111111 }},
		{"passcode range", func(c *node.Config) { c.Commissioning.Passcode = 99999999 }},
		{"iterations low", func(c *node.Config) { c.Commissioning.PBKDFIterations = 999 }},
		{"iterations high", func(c *node.Config) { c.Commissioning.PBKDFIterations = 100001 }},
		{"salt short", func(c *node.Config) { c.Commissioning.Salt = []byte("short") }},
		{"vendor", func(c *node.Config) { c.ProductDescription.VendorID = 0 }},
		{"store", func(c *node.Config) { c.Store = nil }},
		{"ota dir", func(c *node.Config) { c.OTA = &node.OTAConfig{Applier: newInPlaceOTAApplier()} }},
		{"ota applier", func(c *node.Config) { c.OTA = &node.OTAConfig{Dir: "x"} }},
	}
	for _, c := range cases {
		cfg := minimalConfig(db)
		c.mod(&cfg)
		if err := cfg.Validate(); !errors.Is(err, node.ErrInvalidConfig) {
			t.Errorf("%s: %v", c.name, err)
		}
		if _, err := node.New(context.Background(), cfg); !errors.Is(err, node.ErrInvalidConfig) {
			t.Errorf("%s: New accepted it (%v)", c.name, err)
		}
	}
	cfg := minimalConfig(db)
	if err := cfg.Validate(); err != nil {
		t.Errorf("minimal config: %v", err)
	}
}

// TestEmptyNodeLabelIsTheProductName: a node configured without a
// NodeLabel starts and serves its ProductName as the NodeLabel. Mirrors
// matter.js BasicInformationServer.ts:68 at 2fc8945be —
// setDefault("nodeLabel", state.productName).
func TestEmptyNodeLabelIsTheProductName(t *testing.T) {
	t.Parallel()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.BasicInformation.NodeLabel = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	n := newNode(t, cfg)
	v, ok := n.Root().BasicInformation.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005)
	if s, _ := v.(tlv.BoundedString); !ok || s.Value != cfg.BasicInformation.ProductName {
		t.Errorf("NodeLabel (%#v, %v), want the ProductName %q", v, ok, cfg.BasicInformation.ProductName)
	}
}

// TestOTARequestorMounted: Config.OTA mounts the requestor on the root, and
// the root's DeviceTypeList answers a read.
func TestOTARequestorMounted(t *testing.T) {
	t.Parallel()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.OTA = &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota"), Applier: newInPlaceOTAApplier()}
	n := newNode(t, cfg)
	if n.Root().OTARequestor == nil {
		t.Fatal("no OTA requestor")
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	dt := readAttr(t, n.Bridge().Topology(), 0, 0x001D, 0x0000)
	if dt == nil {
		t.Error("root DeviceTypeList empty")
	}
}

// TestStoredNumbersSurviveAbsence: a stored endpoint absent from a
// running node's set keeps its number, however many assemblies run
// without it, as matter.js keeps every stored number until the store is
// erased (packages/node/src/storage/server/ServerEndpointStores.ts:33-61
// load, :109-130 assignNumber at 2fc8945be).
func TestStoredNumbersSurviveAbsence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "node.db")
	n := newNode(t, minimalConfig(openDB(t, path)))
	for _, k := range []string{"plug:a", "plug:b"} {
		if err := n.Aggregator().Add(ctx, newPlug(t, k)); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	idA, _ := endpointOf(t, n, "plug:a")
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	m := newNode(t, minimalConfig(openDB(t, path)))
	if err := m.Aggregator().Add(ctx, newPlug(t, "plug:b")); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Aggregator().Add(ctx, newPlug(t, "plug:c")); err != nil {
		t.Fatal(err) // a second assembly without plug:a
	}
	if err := m.Aggregator().Add(ctx, newPlug(t, "plug:a")); err != nil {
		t.Fatal(err)
	}
	if got, _ := endpointOf(t, m, "plug:a"); got != idA {
		t.Errorf("plug:a endpoint %d, want its stored %d", got, idA)
	}
}

// TestBootReason: the node reports the configured BootReason, Unspecified
// when unset as matter.js's (GeneralDiagnosticsServer.ts:417-420 at
// 2fc8945be); a start into the version the node's OTA requestor recorded as
// the update in progress is SoftwareUpdateCompleted, which keeps a lighting
// OnOff server from applying StartUpOnOff (OnOffServer.ts:33-39, :325-330).
func TestBootReason(t *testing.T) {
	t.Parallel()
	startUpApplied := func(t *testing.T, n *node.Node) bool {
		t.Helper()
		srv, err := onoff.New(onoff.Config{
			Version:  versiontest.Profile(),
			Features: onoffdef.FeatureLighting, BootReason: n.BootReason,
			Initial: onoffdef.Patch{StartUpOnOff: new(spec.ValueOf(onoffdef.StartUpOnOffOn))},
		})
		if err != nil {
			t.Fatal(err)
		}
		return srv.OnOff()
	}
	t.Run("unset is Unspecified", func(t *testing.T) {
		t.Parallel()
		n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
		if got := n.BootReason(); got != gendiagdef.BootReasonUnspecified {
			t.Errorf("BootReason %d, want Unspecified", got)
		}
		if !startUpApplied(t, n) {
			t.Error("StartUpOnOff not applied")
		}
	})
	t.Run("the host's value", func(t *testing.T) {
		t.Parallel()
		cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
		cfg.BootReason = gendiagdef.BootReasonSoftwareReset
		if got := newNode(t, cfg).BootReason(); got != gendiagdef.BootReasonSoftwareReset {
			t.Errorf("BootReason %d, want SoftwareReset", got)
		}
		cfg.BootReason = gendiagdef.BootReasonSoftwareReset + 1
		if err := cfg.Validate(); !errors.Is(err, node.ErrInvalidConfig) {
			t.Errorf("BootReason 7 passed Validate: %v", err)
		}
	})
	for name, tc := range map[string]struct {
		recorded uint32
		want     gendiagdef.BootReasonEnum
	}{
		"a start into the recorded update": {1, gendiagdef.BootReasonSoftwareUpdateCompleted},
		"a start that did not reach it":    {2, gendiagdef.BootReasonPowerOnReboot},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "node.db")
			cfg := minimalConfig(openDB(t, path))
			cfg.OTA = &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota"), Applier: newInPlaceOTAApplier()}
			cfg.BootReason = gendiagdef.BootReasonPowerOnReboot
			n := newNode(t, cfg)
			state := fmt.Sprintf(`{"activeOtaProviders":[],"updateInProgressDetails":{"newSoftwareVersion":%d}}`, tc.recorded)
			if err := n.Store().SaveOTARequestorState(t.Context(), []byte(state)); err != nil {
				t.Fatal(err)
			}
			if err := n.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			cfg.Store = withStore(cfg.Store, func(f *storeFields) { f.DB = openDB(t, path) })
			m := newNode(t, cfg) // SoftwareVersion 1 runs
			if got := m.BootReason(); got != tc.want {
				t.Errorf("BootReason %d, want %d", got, tc.want)
			}
			if got, want := startUpApplied(t, m), tc.want != gendiagdef.BootReasonSoftwareUpdateCompleted; got != want {
				t.Errorf("StartUpOnOff applied %v, want %v", got, want)
			}
		})
	}
}

// TestLocales: Config.Locales are the root LocalizationConfiguration's
// SupportedLocales and the first is its ActiveLocale; nil serves en-US
// alone.
func TestLocales(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		locales   []string
		active    string
		supported []string
	}{
		"default": {nil, "en-US", []string{"en-US"}},
		"host's":  {[]string{"en-US", "de-DE"}, "en-US", []string{"en-US", "de-DE"}},
	} {
		cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
		cfg.Locales = tc.locales
		n := newNode(t, cfg)
		var found bool
		for _, srv := range n.Root().Servers() {
			if srv.MatterDescribe().ID != 0x002B {
				continue
			}
			found = true
			if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != tc.active {
				t.Errorf("%s: ActiveLocale %v, want %s", name, v, tc.active)
			}
			if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001); !slices.Equal(v.([]string), tc.supported) {
				t.Errorf("%s: SupportedLocales %v, want %v", name, v, tc.supported)
			}
		}
		if !found {
			t.Errorf("%s: no LocalizationConfiguration on the root", name)
		}
	}
}

// TestAggregatorConcurrentAdds: devices added from many goroutines at
// once all end in the topology — reassembly is serialised, so an older
// snapshot never installs after a newer one.
func TestAggregatorConcurrentAdds(t *testing.T) {
	ctx := context.Background()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	const count = 16
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.Aggregator().Add(ctx, newPlug(t, fmt.Sprintf("plug:%02d", i))); err != nil {
				t.Errorf("Add %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	for i := range count {
		if _, ok := endpointOf(t, n, fmt.Sprintf("plug:%02d", i)); !ok {
			t.Errorf("plug:%02d missing from the topology after concurrent adds", i)
		}
	}
}

// TestStartFailureLeavesTheNodeStartable: a Start that fails — its UDP
// port held by another socket — leaves the node startable, as matter.js's
// Node.start does (packages/node/src/node/Node.ts:114-130 at 2fc8945be:
// the target state back to "offline", the error rethrown): the store New
// opened stays usable, the Aggregator takes a device, and once the port
// is free the second Start succeeds; an explicit Stop then makes a later
// Start ErrStopped.
func TestStartFailureLeavesTheNodeStartable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	held, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: filepath.Join(t.TempDir(), "n.db")}
	cfg.Network.Listen = held.LocalAddr().String()
	n := newNode(t, cfg)
	if err := n.Start(ctx); err == nil {
		_ = held.Close()
		t.Fatal("Start on a held port succeeded")
	}
	if n.LocalAddr() != "" {
		t.Errorf("a failed Start left the listener at %s", n.LocalAddr())
	}
	if err := n.Aggregator().Add(ctx, newPlug(t, "after-failure")); err != nil {
		t.Errorf("Add after a failed Start: %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("the second Start: %v", err)
	}
	if n.LocalAddr() == "" {
		t.Error("the second Start bound no listener")
	}
	if fabrics, err := n.FabricInfos(ctx); err != nil || len(fabrics) != 0 {
		t.Errorf("the store after the retry: %v, %v", fabrics, err)
	}
	if err := n.Start(ctx); err != nil {
		t.Errorf("Start of a started node: %v, want nil (idempotent)", err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); !errors.Is(err, node.ErrStopped) {
		t.Errorf("Start after Stop: %v, want ErrStopped", err)
	}
	if err := n.Aggregator().Add(ctx, newPlug(t, "late")); !errors.Is(err, node.ErrStopped) {
		t.Errorf("Add after Stop: %v, want ErrStopped", err)
	}
}

// TestAggregatorAfterStop: an Add, a Remove and a RetirePartition on a
// stopped node answer ErrStopped, as Start does.
func TestAggregatorAfterStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db"))))
	if err := n.Aggregator().Add(ctx, newPlug(t, "p")); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	agg := n.Aggregator()
	if err := agg.Add(ctx, newPlug(t, "q")); !errors.Is(err, node.ErrStopped) {
		t.Errorf("Add after Stop: %v, want ErrStopped", err)
	}
	if err := agg.Remove(ctx, endpoint.StringKey("p")); !errors.Is(err, node.ErrStopped) {
		t.Errorf("Remove after Stop: %v, want ErrStopped", err)
	}
	if err := agg.RetirePartition(ctx, "gone"); !errors.Is(err, node.ErrStopped) {
		t.Errorf("RetirePartition after Stop: %v, want ErrStopped", err)
	}
}

// TestNetworkInterfacesFollowTheRootNetworkAndTheAdvertiser: every entry of
// GeneralDiagnostics NetworkInterfaces carries the root's network type —
// Ethernet, WiFi for a Wi-Fi node: matter.js's fallback for an interface
// the platform gives no type (GeneralDiagnosticsServer.ts:527, :477-494 at
// 2fc8945be), which every entry takes here, the module having no platform
// mapping (matter.js's Node.js platform types every interface Ethernet
// unless configured, NodeJsNetwork.ts:195-202) — and IsOperational holds
// for the interfaces the node's advertiser is restricted to, every
// interface without a restriction (GeneralDiagnosticsServer.ts:496-503). Read over the host's own
// interfaces.
func TestNetworkInterfacesFollowTheRootNetworkAndTheAdvertiser(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, n *node.Node) spec.List[gendiagdef.NetworkInterface] {
		t.Helper()
		v, ok := n.Root().GeneralDiagnostics.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
		if !ok {
			t.Fatal("NetworkInterfaces is not served")
		}
		return v.(spec.List[gendiagdef.NetworkInterface])
	}
	t.Run("an Ethernet node without a restriction", func(t *testing.T) {
		t.Parallel()
		n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
		for _, e := range read(t, n) {
			if e.Type != gendiagdef.InterfaceTypeEthernet || !e.IsOperational {
				t.Errorf("%s: InterfaceType %d, IsOperational %v; want Ethernet, operational", e.Name, e.Type, e.IsOperational)
			}
		}
	})
	t.Run("a Wi-Fi node advertising on an interface the host lacks", func(t *testing.T) {
		t.Parallel()
		cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
		cfg.Network.WiFi = &node.WiFi{Reporter: wifiLink{}}
		cfg.Network.MDNS = node.MDNSResponder{Interfaces: []string{"gf-absent0"}} // the node's own advertiser
		n := newNode(t, cfg)
		for _, e := range read(t, n) {
			if e.Type != gendiagdef.InterfaceTypeWiFi || e.IsOperational {
				t.Errorf("%s: InterfaceType %d, IsOperational %v; want WiFi, not operational", e.Name, e.Type, e.IsOperational)
			}
		}
	})
}
