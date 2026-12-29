// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/wrapseam"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// origins records the origins of the OnOff changes a callback saw.
type origins struct {
	mu   sync.Mutex
	seen []contract.Origin
}

func (o *origins) add(c contract.Change) {
	if !slices.Contains(c.Attributes, onoffdef.AttrOnOff) && !slices.Contains(c.Attributes, onoffdef.AttrOnTime) &&
		!slices.Contains(c.Attributes, lvldef.AttrOnLevel) {
		return
	}
	o.mu.Lock()
	o.seen = append(o.seen, c.Origin)
	o.mu.Unlock()
}

func (o *origins) get() []contract.Origin {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.seen)
}

// TestOnChangedReportsTheOrigin: the typed OnChanged and Device.OnChanged
// report a controller's write, a command and the host's Set each with its
// origin, inline — the callback ran before the controller's request
// returned (matter.js hands each $Changed observer the session of the
// change, Datasource.ts:1702-1708 at 2fc8945be).
func TestOnChangedReportsTheOrigin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	light, err := device.NewDimmableLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), Name: "Lamp"})
	if err != nil {
		t.Fatal(err)
	}
	typed, untyped, level := &origins{}, &origins{}, &origins{}
	light.OnOff().OnChanged(func(_ context.Context, _ onoffdef.State, c contract.Change) { typed.add(c) })
	light.OnChanged(onoffdef.ClusterID, func(_ context.Context, c contract.Change) { untyped.add(c) })
	light.LevelControl().OnChanged(func(_ context.Context, _ lvldef.State, c contract.Change) { level.add(c) })
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}}})
	ep, _ := light.EndpointNumber()

	// A controller's write, a command, the host's Set.
	if err := fabrictest.Write(ctx, pair, attrPath(ep, onoffdef.ClusterID, onoffdef.AttrOnTime), uintValue(9)); err != nil {
		t.Fatal(err)
	}
	if got := typed.get(); len(got) != 1 {
		t.Fatalf("after the write returned the callback ran %d times, want once (inline)", len(got))
	}
	on := im.ConcreteCommandPath{Endpoint: ep, Cluster: onoffdef.ClusterID, Command: onoffdef.CmdOn}
	if _, err := fabrictest.Invoke(ctx, pair, on.Endpoint, spec.CustomRequest{Cluster: on.Cluster, Command: on.Command}); err != nil {
		t.Fatal(err)
	}
	if got := typed.get(); len(got) != 2 {
		t.Fatalf("after the command returned the callback ran %d times, want twice (inline)", len(got))
	}
	if err := pair.Device.Act(func(*node.Node) error {
		return light.OnOff().Set(context.Background(), onoffdef.Patch{OnOff: new(false)})
	}); err != nil {
		t.Fatal(err)
	}
	want := []contract.Origin{contract.OriginControllerWrite, contract.OriginCommand, contract.OriginHostSet}
	if got := typed.get(); !slices.Equal(got, want) {
		t.Errorf("typed OnChanged origins %v, want %v", got, want)
	}
	if got := untyped.get(); !slices.Equal(got, want) {
		t.Errorf("Device.OnChanged origins %v, want %v", got, want)
	}
	// The kit's LevelControl: a write and the host's Set.
	if err := fabrictest.Write(ctx, pair, attrPath(ep, lvldef.ClusterID, lvldef.AttrOnLevel), uintValue(10)); err != nil {
		t.Fatal(err)
	}
	if err := pair.Device.Act(func(*node.Node) error {
		return light.LevelControl().Set(context.Background(), lvldef.Patch{OnLevel: new(spec.ValueOf(uint8(20)))})
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := level.get(), []contract.Origin{contract.OriginControllerWrite, contract.OriginHostSet}; !slices.Equal(got, want) {
		t.Errorf("LevelControl origins %v, want %v", got, want)
	}
}

// TestOnChangedAsyncDrainsAtStop: the asynchronous variants queue on the
// device's goroutine, in order, and the node's Stop returns once every
// queued callback ran (ADR 0026 principle 5).
func TestOnChangedAsyncDrainsAtStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), Name: "Lamp"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var typed, untyped []bool
	light.OnOff().OnChangedAsync(func(_ context.Context, s onoffdef.State, _ contract.Change) {
		mu.Lock()
		typed = append(typed, s.OnOff)
		mu.Unlock()
	})
	light.OnChangedAsync(onoffdef.ClusterID, func(_ context.Context, c contract.Change) {
		mu.Lock()
		untyped = append(untyped, c.Origin == contract.OriginHostSet)
		mu.Unlock()
	})
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}}})
	for _, on := range []bool{true, false, true} {
		if err := light.OnOff().Set(context.Background(), onoffdef.Patch{OnOff: new(on)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := pair.Device.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(typed, []bool{true, false, true}) || !slices.Equal(untyped, []bool{true, true, true}) {
		t.Errorf("after Stop the queue delivered %v and %v, want every change in order", typed, untyped)
	}
	// A server wrapped outside a device has no queue: it delivers nothing.
	wrapseam.Wrap[onoffdef.Server](light.Server(onoffdef.ClusterID)).OnChangedAsync(func(context.Context, onoffdef.State, contract.Change) {
		t.Error("OnChangedAsync without the device's queue delivered")
	})
	if err := light.OnOff().Set(context.Background(), onoffdef.Patch{OnOff: new(true)}); err != nil {
		t.Fatal(err)
	}
}
