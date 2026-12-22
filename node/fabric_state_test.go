// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/device"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// scopedOnOff is an OnOff server that holds state for the fabrics in held
// ([contract.FabricScopedState]) and records every drop.
type scopedOnOff struct {
	*onoff.Server
	mu      sync.Mutex
	held    []datatype.FabricIndex
	dropped []datatype.FabricIndex
	// refuseDrops refuses that many drops, keeping the state, as a server
	// whose store refused the removal does.
	refuseDrops int
}

var _ contract.FabricScopedState = (*scopedOnOff)(nil)

func (s *scopedOnOff) MatterDropFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuseDrops > 0 {
		s.refuseDrops--
		return errors.New("test: drop refused")
	}
	s.dropped = append(s.dropped, fabricIndex)
	s.held = slices.DeleteFunc(s.held, func(f datatype.FabricIndex) bool { return f == fabricIndex })
	return nil
}

func (s *scopedOnOff) MatterHeldFabrics() []datatype.FabricIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.held)
}

func (s *scopedOnOff) drops() []datatype.FabricIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.dropped)
}

// scopedPlug is a bridged OnOffPlugInUnit whose OnOff server is a
// scopedOnOff.
type scopedPlug struct {
	key string
	srv *scopedOnOff
}

func newScopedPlug(t *testing.T, key string, held ...datatype.FabricIndex) *scopedPlug {
	t.Helper()
	srv, err := onoff.New(onoff.Config{Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	return &scopedPlug{key: key, srv: &scopedOnOff{Server: srv, held: held}}
}

func (p *scopedPlug) Spec() endpoint.Spec {
	return endpoint.Spec{
		StableKey: endpoint.StringKey(p.key), DeviceType: device.OnOffPlugInUnitID, FriendlyName: p.key, Source: p,
	}
}

func (p *scopedPlug) MatterDeviceType() datatype.DeviceTypeID { return device.OnOffPlugInUnitID }

func (p *scopedPlug) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{p.srv}
}

// TestRemoveFabricDropsTheFabricStateOfEveryEndpoint: a fabric's removal
// reaches the removal contract of a bridged endpoint's server
// (decision 37: the node calls it for every server).
func TestRemoveFabricDropsTheFabricStateOfEveryEndpoint(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	p := newScopedPlug(t, "plug:scoped")
	if err := n.Aggregator().Add(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	if _, err := c.Commission(ctx); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	fi := c.FabricIndex()
	if err := n.RemoveFabric(ctx, fi); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	if got := p.srv.drops(); !slices.Contains(got, fi) {
		t.Errorf("bridged server drops %v after RemoveFabric(%d), want %d among them", got, fi, fi)
	}
}

// TestRemoveFabricDropsTheExtensionEntry: a removed fabric's
// AccessControl Extension entry leaves memory and the store
// (review II, R2-P2-fabric-03): another fabric's unfiltered read lists
// none, and a restart on the same store restores none.
func TestRemoveFabricDropsTheExtensionEntry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "node.db")
	n, c, _ := commissioned(t, minimalConfig(openDB(t, path)))
	fi := c.FabricIndex()
	ac := n.Root().AccessControl
	data := []byte{0x17, 0x18} // an anonymous list, then its end
	if _, err := ac.MatterWrite(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fi, FabricFiltered: true}), 0x0001, []acldef.AccessControlExtensionStruct{{Data: data}}); err != nil {
		t.Fatalf("write Extension: %v", err)
	}
	if err := n.RemoveFabric(ctx, fi); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	v, _ := ac.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fi + 1}), 0x0001)
	if got, _ := v.([]acldef.AccessControlExtensionStruct); len(got) != 0 {
		t.Errorf("unfiltered Extension after RemoveFabric(%d) = %+v, want none", fi, got)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	again := newNode(t, minimalConfig(openDB(t, path)))
	if held := again.Root().AccessControl.MatterHeldFabrics(); len(held) != 0 {
		t.Errorf("a restart restores the Extension of fabrics %v, want none", held)
	}
}

// TestStartReconcilesFabricStateAgainstTheTable: state a server holds for
// a fabric index the table does not hold is dropped before the topology
// is served, at start and when an endpoint joins a running node; state of
// a fabric the table holds stays (decision 37, R2-P2-fabric-06).
func TestStartReconcilesFabricStateAgainstTheTable(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "node.db")
	first, c, _ := commissioned(t, minimalConfig(openDB(t, path)))
	fi := c.FabricIndex()
	const stale = 200
	if fi == stale {
		t.Fatalf("the commissioned fabric has the stale index %d", stale)
	}
	if err := first.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	n := newNode(t, minimalConfig(openDB(t, path)))
	atStart := newScopedPlug(t, "plug:start", fi, stale)
	if err := n.Aggregator().Add(ctx, atStart); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := atStart.srv.drops(); !slices.Equal(got, []datatype.FabricIndex{stale}) {
		t.Errorf("drops at start %v, want [%d]", got, stale)
	}
	if held := atStart.srv.MatterHeldFabrics(); !slices.Equal(held, []datatype.FabricIndex{fi}) {
		t.Errorf("held after start %v, want [%d]", held, fi)
	}

	joining := newScopedPlug(t, "plug:joining", stale)
	if err := n.Aggregator().Add(ctx, joining); err != nil {
		t.Fatal(err)
	}
	if got := joining.srv.drops(); !slices.Equal(got, []datatype.FabricIndex{stale}) {
		t.Errorf("drops when the endpoint joined %v, want [%d]", got, stale)
	}
}

// TestStartDropsAnExtensionWhoseFabricIsGone: an Extension entry stored
// for a fabric the table does not hold — a run that stopped between the
// store's removal and the fan-out — is dropped from memory and from its
// setting at start (R2-P2-fabric-06, findings-store design note 5).
func TestStartDropsAnExtensionWhoseFabricIsGone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "node.db")
	const key = "access_control.extension.7"
	seed := newNode(t, minimalConfig(openDB(t, path)))
	if err := seed.Store().SetSetting(ctx, store.Setting(key), "1718"); err != nil {
		t.Fatal(err)
	}
	if err := seed.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	n := newNode(t, minimalConfig(openDB(t, path)))
	if held := n.Root().AccessControl.MatterHeldFabrics(); !slices.Equal(held, []datatype.FabricIndex{7}) {
		t.Fatalf("restored Extension fabrics %v, want [7]", held)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if held := n.Root().AccessControl.MatterHeldFabrics(); len(held) != 0 {
		t.Errorf("Extension fabrics after start %v, want none", held)
	}
	if v, found, err := n.Store().GetSetting(ctx, store.Setting(key)); err != nil || (found && v != "") {
		t.Errorf("setting %s after start = %q (found %v, err %v), want cleared", key, v, found, err)
	}
}

// TestRemoveFabricReachesTheAggregatorsServers: the removal contract runs
// on a server mounted on the Aggregator too, which the bridge's own
// removal observers skip (R2-P2-fabric-04), and the start reconciles it.
func TestRemoveFabricReachesTheAggregatorsServers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	srv, err := onoff.New(onoff.Config{Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	const stale = 200
	agg := &scopedOnOff{Server: srv, held: []datatype.FabricIndex{stale}}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.AggregatorServers = []contract.ClusterServer{agg}
	n, c, _ := commissioned(t, cfg)
	fi := c.FabricIndex()
	// The start's reconcile, then the commissioned fabric's add, which
	// clears its index before announcing it (R2-P5-port-13).
	if got := agg.drops(); !slices.Equal(got, []datatype.FabricIndex{stale, fi}) {
		t.Fatalf("drops at start and add %v, want [%d %d]", got, stale, fi)
	}
	if err := n.RemoveFabric(ctx, fi); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	if got := agg.drops(); !slices.Equal(got, []datatype.FabricIndex{stale, fi, fi}) {
		t.Errorf("drops after RemoveFabric(%d) %v, want [%d %d %d]", fi, got, stale, fi, fi)
	}
}

// TestReusedFabricIndexStartsWithoutTheRemovedFabricsState pins review II
// R2-P5-port-13: a fabric index handed out again does not inherit state a
// server kept for the removed fabric of that index — here a drop the
// server refused at the removal — because the node drops every server's
// state for the index before it announces the new fabric.
func TestReusedFabricIndexStartsWithoutTheRemovedFabricsState(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "node.db")
	db := openDB(t, path)
	n := newNode(t, minimalConfig(db))
	p := newScopedPlug(t, "plug:reused")
	if err := n.Aggregator().Add(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	if _, err := c.Commission(ctx); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	fi := c.FabricIndex()
	p.srv.mu.Lock()
	p.srv.held = []datatype.FabricIndex{fi}
	p.srv.refuseDrops = 1
	p.srv.mu.Unlock()
	if err := n.RemoveFabric(ctx, fi); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	if held := p.srv.MatterHeldFabrics(); !slices.Equal(held, []datatype.FabricIndex{fi}) {
		t.Fatalf("held after the refused drop %v, want [%d]", held, fi)
	}
	// The counter hands out the removed fabric's index again.
	if err := store.New(db).SetMetadataCounter(ctx, "next_fabric_index", uint64(fi)); err != nil {
		t.Fatal(err)
	}
	var (
		mu      sync.Mutex
		atAdded [][]datatype.FabricIndex
	)
	n.Observe(node.Observers{OnFabricAdded: func(_ context.Context, info node.FabricInfo) {
		mu.Lock()
		atAdded = append(atAdded, p.srv.MatterHeldFabrics())
		mu.Unlock()
	}})
	waitLive(t, "the window to reopen", func() bool { return n.Window().Open })
	opts := commissionerOptions()
	opts.FabricID, opts.Seed = testFabricID+1, 8
	again := bridgetest.Dial(t, n.Bridge().LocalAddr(), opts)
	if _, err := again.Commission(ctx); err != nil {
		t.Fatalf("Commission again: %v", err)
	}
	if again.FabricIndex() != fi {
		t.Fatalf("the second fabric took index %d, want the reused %d", again.FabricIndex(), fi)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(atAdded) != 1 || slices.Contains(atAdded[0], fi) {
		t.Fatalf("held when the reused index was announced %v; want the removed fabric's state gone", atAdded)
	}
}
