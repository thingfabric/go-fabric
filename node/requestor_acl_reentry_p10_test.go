// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestWebRTCRequestorGrantFabricReentersAggregator: a GrantFabric that
// calls back into the node's Aggregator — here a Remove of another
// endpoint — from the reassembly that asks it returns, and the requestor's
// entry is installed in each granted fabric. The facade asks GrantFabric
// after the reassembly lock is released, so the callback's own reassembly
// takes it.
func TestWebRTCRequestorGrantFabricReentersAggregator(t *testing.T) {
	ctx := context.Background()
	s := newRequestorACLSite(t)
	cfg := s.cfg()
	var n *node.Node
	reenter := false
	removed := make(chan error, 1)
	cfg.WebRTCRequestor = &node.WebRTCRequestorConfig{GrantFabric: func(node.FabricInfo) bool {
		if reenter {
			reenter = false
			removed <- n.Aggregator().Remove(ctx, endpoint.StringKey("other:1"))
		}
		return true
	}}
	n = newNode(t, cfg)
	// other serves no requestor, so before ctl's Add no fabric holds the
	// entry: the assertion at the end pins the ensure after ctl's reassembly.
	other, err := device.NewContactSensor(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("other:1"), Name: "o"})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, other); err != nil {
		t.Fatal(err)
	}
	// The fixture's fabrics carry no CASE identity: Start reports them (ErrStartIncomplete) and runs.
	if err := n.Start(ctx); err != nil && !errors.Is(err, node.ErrStartIncomplete) {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	ctl, err := device.NewCameraController(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("ctl:1"), Name: "ctl"})
	if err != nil {
		t.Fatal(err)
	}
	reenter = true
	done := make(chan error, 1)
	go func() { done <- n.Aggregator().Add(ctx, ctl) }()
	// The test's own deadline, less a margin to name the failure: no
	// window of its own (TestSleepRatchet).
	wait := ctx
	if dl, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		wait, cancel = context.WithDeadline(ctx, dl.Add(-5*time.Second))
		defer cancel()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
	case <-wait.Done():
		t.Fatal("Add did not return: GrantFabric's Aggregator call waits on the reassembly lock the reassembly that asks it holds")
	}
	select {
	case err := <-removed:
		if err != nil {
			t.Errorf("GrantFabric's Remove: %v", err)
		}
	default:
		t.Error("GrantFabric was not asked after ctl's reassembly")
	}
	if got := s.holding(); !slices.Equal(got, s.all) {
		t.Errorf("fabrics %v hold the requestor's entry, want %v", got, s.all)
	}
}

// healableSingleton is a BasicInformation-id server: on a bridged endpoint
// it is a misplaced RootNode singleton, which refuses the assembly in
// every mode (as aggregator_refused_p10_test.go's p10Singleton).
type healableSingleton struct{}

func (healableSingleton) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (healableSingleton) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (healableSingleton) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (h healableSingleton) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0028)
	return d
}

// healablePlug is an OnOff plug whose source serves the misplaced
// singleton until heal.
type healablePlug struct {
	spec endpoint.Spec
	mu   sync.Mutex
	srv  []contract.ClusterServer
}

func (p *healablePlug) Spec() endpoint.Spec { return p.spec }

func (p *healablePlug) MatterDeviceType() datatype.DeviceTypeID {
	return device.OnOffPlugInUnitID
}

func (p *healablePlug) MatterClusterServers() []contract.ClusterServer {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.srv)
}

func (p *healablePlug) heal() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.srv = p.srv[:1]
}

func newHealablePlug(t *testing.T, key string) *healablePlug {
	t.Helper()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	p := &healablePlug{srv: []contract.ClusterServer{srv, healableSingleton{}}}
	p.spec = endpoint.Spec{
		StableKey: endpoint.StringKey(key), DeviceType: device.OnOffPlugInUnitID,
		FriendlyName: key, Source: p,
	}
	return p
}

// TestWebRTCRequestorGrantFabricReentersAfterRefusedReassembly: the ensure
// after a reassembly redone by an empty Batch (reassembleIfBehind) asks
// GrantFabric with the Aggregator's reassembly released. A Batch that adds the requestor
// with an endpoint the bridge refuses serves neither; once the endpoint's
// source is healed, an empty Batch reassembles, GrantFabric's call back
// into the Aggregator returns and every granted fabric holds the
// requestor's entry.
func TestWebRTCRequestorGrantFabricReentersAfterRefusedReassembly(t *testing.T) {
	ctx := context.Background()
	s := newRequestorACLSite(t)
	cfg := s.cfg()
	var n *node.Node
	var mu sync.Mutex
	reenter, asked := false, false
	removed := make(chan error, 1)
	cfg.WebRTCRequestor = &node.WebRTCRequestorConfig{GrantFabric: func(node.FabricInfo) bool {
		mu.Lock()
		asked = true
		r := reenter
		reenter = false
		mu.Unlock()
		if r {
			removed <- n.Aggregator().Remove(ctx, endpoint.StringKey("other:1"))
		}
		return true
	}}
	n = newNode(t, cfg)
	other, err := device.NewContactSensor(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("other:1"), Name: "o"})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, other); err != nil {
		t.Fatal(err)
	}
	// The fixture's fabrics carry no CASE identity: Start reports them (ErrStartIncomplete) and runs.
	if err := n.Start(ctx); err != nil && !errors.Is(err, node.ErrStartIncomplete) {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	ctl, err := device.NewCameraController(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("ctl:1"), Name: "ctl"})
	if err != nil {
		t.Fatal(err)
	}
	bad := newHealablePlug(t, "bad")
	err = n.Aggregator().Batch(ctx, func(b *node.Batch) error {
		if err := b.Add(ctl); err != nil {
			return err
		}
		return b.Add(bad)
	})
	var refusal *endpoint.DeviceTypeConformanceError
	if !errors.As(err, &refusal) {
		t.Fatalf("Batch = %v; the test needs its reassembly refused by the device-type judgement", err)
	}
	mu.Lock()
	if asked {
		t.Fatal("GrantFabric was asked after a refused reassembly")
	}
	reenter = true
	mu.Unlock()
	if got := s.holding(); len(got) != 0 {
		t.Fatalf("fabrics %v hold the requestor's entry before the requestor is served", got)
	}
	bad.heal()
	done := make(chan error, 1)
	go func() { done <- n.Aggregator().Batch(ctx, func(*node.Batch) error { return nil }) }()
	wait := ctx
	if dl, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		wait, cancel = context.WithDeadline(ctx, dl.Add(-5*time.Second))
		defer cancel()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("empty Batch: %v", err)
		}
	case <-wait.Done():
		t.Fatal("the empty Batch did not return: GrantFabric's Aggregator call waits on the reassembly lock")
	}
	select {
	case err := <-removed:
		if err != nil {
			t.Errorf("GrantFabric's Remove: %v", err)
		}
	default:
		t.Error("GrantFabric was not asked after the redone reassembly")
	}
	if got := s.holding(); !slices.Equal(got, s.all) {
		t.Errorf("fabrics %v hold the requestor's entry, want %v", got, s.all)
	}
}
