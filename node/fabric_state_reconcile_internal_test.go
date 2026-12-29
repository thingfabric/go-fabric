// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"slices"
	"sync"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/device"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/store"
)

// joiningOnOff is an OnOff server that holds state for the fabrics in
// held ([contract.FabricScopedState]); whenever the node hands it the
// fail-safe port — after the reconcile, before the topology is published —
// it runs during, once.
type joiningOnOff struct {
	*onoff.Server
	mu     sync.Mutex
	held   []datatype.FabricIndex
	during func()
}

func (s *joiningOnOff) MatterDropFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = slices.DeleteFunc(s.held, func(f datatype.FabricIndex) bool { return f == fabricIndex })
	return nil
}

func (s *joiningOnOff) MatterHeldFabrics() []datatype.FabricIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.held)
}

func (*joiningOnOff) OnFailSafeExpired(_ context.Context, _ datatype.FabricIndex)       {}
func (*joiningOnOff) OnCommissioningComplete(_ context.Context, _ datatype.FabricIndex) {}

func (s *joiningOnOff) AttachFailSafe(func() (datatype.FabricIndex, bool), func(uint64)) {
	s.mu.Lock()
	during := s.during
	s.during = nil
	s.mu.Unlock()
	if during != nil {
		during()
	}
}

type joiningPlug struct{ srv *joiningOnOff }

func (p *joiningPlug) MatterDeviceType() datatype.DeviceTypeID {
	return device.OnOffPlugInUnitID
}

func (p *joiningPlug) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{p.srv}
}

// TestReconcileCatchesARemovalBeforeThePublish: a fabric removed after the
// reconcile read the table, but before the node published the new topology —
// so the removal's fan-out walked the topology before it — is dropped from
// the joining endpoint all the same.
func TestReconcileCatchesARemovalBeforeThePublish(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	n := newMDNSTestNode(t, cfg)
	fi, err := n.st.AddFabric(ctx, store.FabricRecord{FabricID: 0x0D03, NodeID: 0x0D04, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65), CompressedID: [8]byte{3}})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	joining := &joiningOnOff{Server: srv, held: []datatype.FabricIndex{fi}}
	// The removal as fabricRemoved runs it: the row first, then the
	// fan-out over the topology the node published last.
	joining.during = func() {
		if err := n.st.RemoveFabric(ctx, fi); err != nil {
			t.Error(err)
		}
		n.dropFabricState(ctx, fi)
	}
	asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	inner := func(ctx context.Context) (*endpoint.Topology, error) {
		return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
			StableKey: endpoint.StringKey("plug:joining"), DeviceType: device.OnOffPlugInUnitID,
			FriendlyName: "Joining", Source: &joiningPlug{srv: joining},
		}}}})
	}
	if _, err := n.observeTopology(inner)(ctx); err != nil {
		t.Fatalf("observeTopology: %v", err)
	}
	if held := joining.MatterHeldFabrics(); len(held) != 0 {
		t.Fatalf("the joining endpoint still holds fabrics %v after the removal of %d", held, fi)
	}
}

// TestRemovalReachesTheServedTopologyAfterARefusedSnapshot: a snapshot the
// bridge refuses after the node observed it leaves the bridge serving the
// topology it had; a fabric removed then is dropped from the served
// endpoints all the same.
func TestRemovalReachesTheServedTopologyAfterARefusedSnapshot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	cfg.DeviceTypeValidation = endpoint.DeviceTypeValidationOff
	newPlug := func() *joiningOnOff {
		srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
		if err != nil {
			t.Fatal(err)
		}
		return &joiningOnOff{Server: srv}
	}
	served, refused := newPlug(), newPlug()
	asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu     sync.Mutex
		second bool
	)
	cfg.Snapshotter = func(ctx context.Context) (*endpoint.Topology, error) {
		mu.Lock()
		key, srv := "plug:served", served
		if second {
			key, srv = "plug:refused", refused
		}
		mu.Unlock()
		return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
			StableKey: endpoint.StringKey(key), DeviceType: device.OnOffPlugInUnitID,
			FriendlyName: key, Source: &joiningPlug{srv: srv},
		}}}})
	}
	n := newMDNSTestNode(t, cfg)
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	fi, err := n.st.AddFabric(ctx, store.FabricRecord{FabricID: 0x0D05, NodeID: 0x0D06, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65), CompressedID: [8]byte{5}})
	if err != nil {
		t.Fatal(err)
	}
	served.mu.Lock()
	served.held = []datatype.FabricIndex{fi}
	served.mu.Unlock()

	// The next snapshot is refused: strict judgement, and its plug lacks
	// what its device type requires.
	n.Bridge().SetDeviceTypeValidation(endpoint.DeviceTypeValidationStrict)
	mu.Lock()
	second = true
	mu.Unlock()
	if err := n.Bridge().Reassemble(ctx); err == nil {
		t.Fatal("Reassemble installed the second snapshot; the test needs it refused")
	}

	// The removal as fabricRemoved runs it: the row first, then the fan-out.
	if err := n.st.RemoveFabric(ctx, fi); err != nil {
		t.Fatal(err)
	}
	n.dropFabricState(ctx, fi)
	if held := served.MatterHeldFabrics(); len(held) != 0 {
		t.Fatalf("the served endpoint still holds fabrics %v after the removal of %d", held, fi)
	}
}
