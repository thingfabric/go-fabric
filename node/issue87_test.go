// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

// The seams a bridge host with its own topology assembler and its own
// operator surface needs to adopt node.New (issue #87): a host-assembled
// topology, the UniqueID pin, the session and subscription diagnostics,
// host-initiated fabric removal and LocationCapability.

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// centralKey is a host's composite stable key, the shape a per-central
// assembler uses instead of endpoint.StringKey.
type centralKey struct{ central, device string }

func (k centralKey) String() string { return k.central + "/" + k.device }

// TestHostTopology: with Config.Snapshotter the bridge serves the host's own
// snapshotter — two scopes, each with its own completeness, host key
// types — the facade builds no Aggregator, and the root's and Aggregator's
// PartsList providers still see the host's endpoints.
func TestHostTopology(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	if err := sqlitestore.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	cfg := minimalConfig(db)
	asm, err := endpoint.New(sqlitestore.New(db), endpoint.Config{
		VendorID: cfg.ProductDescription.VendorID, ProductID: cfg.ProductDescription.ProductID,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		calls int
	)
	plugA, plugB := newPlug(t, "a:1"), newPlug(t, "b:1")
	specOf := func(p *plug, key centralKey) endpoint.Spec {
		spec := p.Spec()
		spec.StableKey = key
		return spec
	}
	cfg.Snapshotter = func(ctx context.Context) (*endpoint.Topology, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return asm.Assemble(ctx, []endpoint.Snapshot{
			{Scope: "ccu-a", Endpoints: []endpoint.Spec{specOf(plugA, centralKey{"ccu-a", "plug:1"})}},
			{Scope: "ccu-b", Endpoints: []endpoint.Spec{specOf(plugB, centralKey{"ccu-b", "plug:1"})}},
		})
	}
	n := newNode(t, cfg)
	if n.Aggregator() != nil {
		t.Fatal("a host-assembled node still has an Aggregator")
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	mu.Lock()
	if calls != 1 {
		t.Errorf("snapshotter called %d times by Start, want 1", calls)
	}
	mu.Unlock()
	epA, okA := endpointOf(t, n, "ccu-a/plug:1")
	epB, okB := endpointOf(t, n, "ccu-b/plug:1")
	if !okA || !okB {
		t.Fatalf("host endpoints not in the topology (%v, %v)", okA, okB)
	}
	s := paseSession(t, n)
	report, err := s.Read(ctx, attr(0, 0x001D, 0x0003), attr(1, 0x001D, 0x0003))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	want := []uint64{uint64(epA), uint64(epB)}
	slices.Sort(want)
	if got, _ := report.Value(0, 0x001D, 0x0003); !slices.Equal(uintList(got), append([]uint64{1}, want...)) {
		t.Errorf("root PartsList %v, want [1 %v]", uintList(got), want)
	}
	if got, _ := report.Value(1, 0x001D, 0x0003); !slices.Equal(uintList(got), want) {
		t.Errorf("Aggregator PartsList %v, want %v", uintList(got), want)
	}
	// The host drives reassembly itself, through the bridge.
	if err := n.Bridge().Reassemble(ctx); err != nil {
		t.Fatalf("Reassemble: %v", err)
	}
	mu.Lock()
	if calls != 2 {
		t.Errorf("snapshotter called %d times after Reassemble, want 2", calls)
	}
	mu.Unlock()
}

// TestUniqueIDPinned: the first boot of a store derives UniqueID and pins
// it under store.SettingUniqueID; a later boot with another NodeLabel
// serves the pinned value, as matter.js serves the uniqueId it created
// once (BasicInformationServer.ts:89-91); a host's own pin is served
// verbatim; a pin over 32 bytes is refused.
func TestUniqueIDPinned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	cfg := minimalConfig(db)
	readUniqueID := func(n *node.Node) string {
		v, ok := n.Root().BasicInformation.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bidef.AttrUniqueId)
		if !ok {
			t.Fatal("UniqueID not served")
		}
		s, _ := v.(string)
		return s
	}
	n1 := newNode(t, cfg)
	first := readUniqueID(n1)
	pd, bi := cfg.ProductDescription, cfg.BasicInformation
	if want := mattercore.DeriveUniqueID(pd.VendorID, pd.ProductID, bi.NodeLabel, bi.SerialNumber); first != want {
		t.Errorf("first boot UniqueID %q, want the derived %q", first, want)
	}
	if stored, ok, err := n1.Store().GetSetting(ctx, store.SettingUniqueID); err != nil || !ok || stored != first {
		t.Errorf("stored %q (%v, %v), want %q", stored, ok, err, first)
	}
	if err := n1.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	cfg.BasicInformation.NodeLabel = "renamed node"
	n2 := newNode(t, cfg)
	if got := readUniqueID(n2); got != first {
		t.Errorf("after a label edit UniqueID %q, want the pinned %q", got, first)
	}
	if err := n2.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	cfg.BasicInformation.UniqueID = "host-pinned-0123456789abcdef"
	n3 := newNode(t, cfg)
	if got := readUniqueID(n3); got != cfg.BasicInformation.UniqueID {
		t.Errorf("host pin served as %q", got)
	}

	cfg.BasicInformation.UniqueID = "123456789012345678901234567890123"
	if err := cfg.Validate(); !errors.Is(err, node.ErrInvalidConfig) {
		t.Errorf("a 33-byte UniqueID passed Validate: %v", err)
	}
}

// TestLocationCapability: GeneralCommissioning LocationCapability and the
// RegulatoryConfig the node starts with are the configured value,
// IndoorOutdoor when unset as matter.js's model default
// (general-commissioning.element.ts:31-38 at effbe2151); IndoorOnly states
// Indoor; an undefined enum value, or IndoorOnly beside another value, is
// refused.
func TestLocationCapability(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set        gencommdef.RegulatoryLocationTypeEnum
		indoorOnly bool
		want       gencommdef.RegulatoryLocationTypeEnum
	}{
		"default":        {0, false, gencommdef.RegulatoryLocationTypeIndoorOutdoor},
		"indoor only":    {0, true, gencommdef.RegulatoryLocationTypeIndoor},
		"outdoor":        {gencommdef.RegulatoryLocationTypeOutdoor, false, gencommdef.RegulatoryLocationTypeOutdoor},
		"indoor outdoor": {gencommdef.RegulatoryLocationTypeIndoorOutdoor, false, gencommdef.RegulatoryLocationTypeIndoorOutdoor},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
			cfg.Commissioning.LocationCapability, cfg.Commissioning.IndoorOnly = tc.set, tc.indoorOnly
			n := newNode(t, cfg)
			for _, attr := range []uint32{uint32(gencommdef.AttrLocationCapability), uint32(gencommdef.AttrRegulatoryConfig)} {
				v, ok := n.Root().GeneralCommissioning.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attr))
				if got, _ := v.(gencommdef.RegulatoryLocationTypeEnum); !ok || got != tc.want {
					t.Errorf("attribute 0x%04X %v (%v), want %d", attr, v, ok, tc.want)
				}
			}
		})
	}
	for name, set := range map[string]func(*node.Commissioning){
		"an undefined value": func(c *node.Commissioning) { c.LocationCapability = gencommdef.RegulatoryLocationTypeIndoorOutdoor + 1 },
		"IndoorOnly beside Outdoor": func(c *node.Commissioning) {
			c.LocationCapability, c.IndoorOnly = gencommdef.RegulatoryLocationTypeOutdoor, true
		},
		"IndoorOnly beside IndoorOutdoor": func(c *node.Commissioning) {
			c.LocationCapability, c.IndoorOnly = gencommdef.RegulatoryLocationTypeIndoorOutdoor, true
		},
	} {
		cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
		set(&cfg.Commissioning)
		if err := cfg.Validate(); !errors.Is(err, node.ErrInvalidConfig) {
			t.Errorf("%s passed Validate: %v", name, err)
		}
	}
}

// TestRemoveFabricFromHost: Node.RemoveFabric removes a commissioned
// fabric as the RemoveFabric command does — the store no longer lists it,
// the operational record is withdrawn, the node's own window reopens, the
// host's OnFabricRemoved observer runs with the fabric's identity — and an
// unknown index is store.ErrFabricNotFound.
func TestRemoveFabricFromHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adv := mdns.NewNoop()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}
	var (
		mu       sync.Mutex
		removed  []node.FabricInfo
		recAtObs bool
	)
	cfg.Observers.OnFabricRemoved = func(_ context.Context, info node.FabricInfo) {
		mu.Lock()
		defer mu.Unlock()
		removed = append(removed, info)
		recAtObs = hasOperationalRecord(adv)
	}
	n, c, _ := commissioned(t, cfg)
	if !hasOperationalRecord(adv) {
		t.Fatal("no operational record after commissioning")
	}
	if n.Bridge().CommissioningWindow().IsOpen(context.Background()) {
		t.Fatal("the window is still open after commissioning")
	}

	if err := n.RemoveFabric(ctx, c.FabricIndex()); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	fabrics, err := n.FabricInfos(ctx)
	if err != nil || len(fabrics) != 0 {
		t.Errorf("fabrics after removal %v (%v), want none", fabrics, err)
	}
	if hasOperationalRecord(adv) {
		t.Error("the operational record is still published")
	}
	// The own window reopens once the node is idle (no fail-safe, no
	// session left), as matter.js #resetWhenIdle waits.
	waitRecord(t, adv, "own window after the last fabric", func(_, mode uint64, ok bool) bool { return ok && mode == 1 })
	if !n.Bridge().CommissioningWindow().IsOpen(context.Background()) {
		t.Error("the node's own window did not reopen")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(removed) != 1 {
		t.Fatalf("OnFabricRemoved ran %d times, want 1", len(removed))
	}
	if info := removed[0]; info.FabricIndex != c.FabricIndex() || info.FabricID != testFabricID || info.NodeID != testNodeID || info.CompressedFabricID != c.CompressedFabricID() {
		t.Errorf("OnFabricRemoved %+v, want index %d fabric 0x%X node 0x%X", info, c.FabricIndex(), testFabricID, testNodeID)
	}
	if recAtObs {
		t.Error("OnFabricRemoved ran before the facade withdrew the operational record")
	}

	if err := n.RemoveFabric(ctx, c.FabricIndex()); !errors.Is(err, store.ErrFabricNotFound) {
		t.Errorf("removing it again: %v, want store.ErrFabricNotFound", err)
	}
}

// TestSessionAndSubscriptionDiagnostics: Node.Sessions lists the PASE
// session a commissioner holds, then the CASE session of the fabric it
// commissioned, and Node.Subscriptions counts the subscription riding on
// that CASE session — a controller subscribes over CASE only, matter.js
// ClientInteraction.subscribe refusing a peer without a peer address
// (packages/protocol/src/action/client/ClientInteraction.ts:1039-1042 at
// effbe2151).
func TestSessionAndSubscriptionDiagnostics(t *testing.T) {
	// Not parallel: its second connection (PASE closed, then Commission over
	// a fresh discovery) lost the node under the package's parallel live
	// tests twice on CI on 2026-10-14 ("Could not connect to device").
	ctx := context.Background()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	// The node's debug log is kept and printed only when the test fails:
	// its second connection failed on CI with nothing at INFO to explain
	// why the bridge answered no PBKDFParamRequest.
	cfg.Logger = keptDebugLog(t, "node log")
	n := newNode(t, cfg)
	if got := n.Sessions().Sessions(); len(got) != 0 {
		t.Errorf("sessions before any peer: %+v", got)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	pase, err := c.PASE(ctx)
	if err != nil {
		t.Fatalf("PASE: %v", err)
	}
	sessions := n.Sessions().Sessions()
	if len(sessions) != 1 || !sessions[0].IsPASE || sessions[0].FabricIndex != 0 {
		t.Fatalf("sessions after PASE %+v, want one PASE session on fabric 0", sessions)
	}
	pase.Close()
	// The device accepts the next PBKDFParamRequest once the PASE session
	// is gone (matter.js PaseServer.ts:82-92 at effbe2151: no new PASE
	// while one exists and is not closing). Its CloseSession and the
	// commissioner's next request travel on separate handler goroutines
	// here, where matter.js handles them in order on one thread; the test
	// waits for the close to land before it connects again (brief CG §3).
	waitNoPASE(t, n)
	s, err := c.Commission(ctx)
	if err != nil {
		t.Fatalf("Commission: %v", err)
	}
	waitCASESession(t, n, c.FabricIndex())
	var operational []datatype.SessionID
	for _, e := range n.Sessions().Sessions() {
		if !e.IsPASE && e.FabricIndex == c.FabricIndex() {
			operational = append(operational, e.SessionID)
		}
	}
	if len(operational) != 1 {
		t.Fatalf("sessions after commissioning %+v, want one CASE session on fabric %d", n.Sessions().Sessions(), c.FabricIndex())
	}
	if _, err := s.Subscribe(ctx, 0, 60, attr(0, 0x001D, 0x0003)); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if n.Subscriptions().Active() != 1 {
		t.Errorf("active subscriptions %d, want 1", n.Subscriptions().Active())
	}
	if got := n.Subscriptions().CountBySession(); got[operational[0]] != 1 {
		t.Errorf("subscriptions by session %v, want one on session %d", got, operational[0])
	}
}

// waitNoPASE waits, on the wall clock bridgetest runs on, until the node's
// session table holds no PASE session.
func waitNoPASE(t *testing.T, n *node.Node) {
	t.Helper()
	waitLive(t, "no PASE session after its CloseSession", func() bool {
		for _, e := range n.Sessions().Sessions() {
			if e.IsPASE {
				return false
			}
		}
		return true
	})
}

// waitCASESession waits until n lists a CASE session on fabricIndex. The
// device completes its side of CASE after the Success that lets the
// bridgetest commissioner return, and Sessions lists no session still
// establishing (operational.Manager.Sessions); the commissioner dials an
// address and holds no device handle to wait inside Commission, as
// fabrictest's Controller.Commission does.
func waitCASESession(t *testing.T, n *node.Node, fabricIndex datatype.FabricIndex) {
	t.Helper()
	waitLive(t, "a CASE session on the commissioned fabric", func() bool {
		for _, e := range n.Sessions().Sessions() {
			if !e.IsPASE && e.FabricIndex == fabricIndex {
				return true
			}
		}
		return false
	})
}

// TestHostGroups: a host that assembles its own topology hands the facade
// the group manager its assembler mounts the Groups servers over
// (Config.Groups, issue #89); the facade runs on it and Node.Groups
// returns it. Without one the facade builds its own, which Node.Groups
// returns for a host binding its assembler after New.
func TestHostGroups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	if err := store.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	gm, err := groups.NewManager(store.New(db), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	cfg := minimalConfig(db)
	cfg.Groups = gm
	n := newNode(t, cfg)
	if n.Groups() != gm {
		t.Fatal("the facade did not run on the host's group manager")
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	own := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "own.db"))))
	if own.Groups() == nil {
		t.Fatal("no group manager without Config.Groups")
	}
}

// TestLastFabricReopenWaitsForTheFailSafe: with a fail-safe armed when the
// last fabric goes, the own window stays closed until the fail-safe ends —
// matter.js #resetWhenIdle waits for it (CommissioningServer.ts:184-189),
// since a commissioning under it may still add a fabric. The fail-safe is
// a commissioner's armed over PASE: one the removed fabric armed itself
// expires with the fabric (review II, R2-P3-admin-06), and its own window
// then reopens at once (TestFailSafeOfTheLastFabricEndsWithIt).
func TestLastFabricReopenWaitsForTheFailSafe(t *testing.T) {
	ctx := context.Background()
	adv := mdns.NewNoop()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}
	n, c, _ := commissioned(t, cfg)
	if err := node.FailSafeOf(n.Root()).ArmFailSafeFor(ctx, 60, 0); err != nil {
		t.Fatalf("arm the fail-safe over PASE: %v", err)
	}
	// The pending reopen's checks: two that found no session and the
	// fail-safe armed are two decisions the fail-safe alone kept the
	// window closed by (before review II, phase 5 a fixed 1 s sleep stood
	// here, R2-P5-tassert-12).
	held := make(chan struct{}, 64)
	node.OnReopenCheck(n, func(armed bool, sessions int) {
		if armed && sessions == 0 {
			select {
			case held <- struct{}{}:
			default:
			}
		}
	})
	if err := n.RemoveFabric(ctx, c.FabricIndex()); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for range 2 {
		select {
		case <-held:
		case <-wait.Done():
			if n.Bridge().CommissioningWindow().IsOpen(context.Background()) {
				t.Fatal("the own window reopened while a fail-safe was armed")
			}
			t.Fatal("the pending reopen never checked the node with the fail-safe armed and no session")
		}
		if n.Bridge().CommissioningWindow().IsOpen(context.Background()) {
			t.Fatal("the own window reopened while a fail-safe was armed")
		}
	}
	node.FailSafeOf(n.Root()).ExpireFailSafe(ctx)
	waitRecord(t, adv, "own window after the fail-safe ended", func(_, mode uint64, ok bool) bool { return ok && mode == 1 })
}

// TestFailSafeOfTheLastFabricEndsWithIt: a fail-safe the last fabric armed
// over CASE expires with the fabric (review II, R2-P3-admin-06), so the own
// window reopens without waiting for it.
func TestFailSafeOfTheLastFabricEndsWithIt(t *testing.T) {
	ctx := context.Background()
	adv := mdns.NewNoop()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}
	n, c, s := commissioned(t, cfg)
	if _, err := s.Invoke(ctx, im.ConcreteCommandPath{Endpoint: 0, Cluster: gencommdef.ClusterID, Command: gencommdef.CmdArmFailSafe},
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60}.EncodeTLV); err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}
	if err := n.RemoveFabric(ctx, c.FabricIndex()); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	if n.Root().GeneralCommissioning.FailSafeArmed() {
		t.Fatal("the fail-safe the removed fabric armed is still armed")
	}
	waitRecord(t, adv, "own window after the last fabric's removal", func(_, mode uint64, ok bool) bool { return ok && mode == 1 })
}
