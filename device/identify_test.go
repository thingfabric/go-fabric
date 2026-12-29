// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestIdentifyReachesTheHost: a bridged light's declared HandleIdentify
// gets the controller's Identify, and the assembler's server then counts
// IdentifyTime; a handler installed at run time through Device.Identify
// gets TriggerEffect; a handler's StatusError refuses the command and
// leaves IdentifyTime alone. A declaration with OnWrite is refused.
func TestIdentifyReachesTheHost(t *testing.T) {
	t.Parallel()
	if _, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("x")},
		identifydef.Declare{OnWrite: func(context.Context, identifydef.State, datatype.AttributeID) error { return nil }}); !errors.Is(err, device.ErrConfiguration) {
		t.Fatalf("an Identify OnWrite: %v, want ErrConfiguration", err)
	}
	var mu sync.Mutex
	var times []uint16
	var effects [][2]uint8
	refuse := false
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light"), Name: "light"},
		identifydef.Declare{HandleIdentify: func(_ context.Context, req identifydef.IdentifyRequest) (struct{}, error) {
			mu.Lock()
			defer mu.Unlock()
			if refuse {
				return struct{}{}, contract.StatusError{Status: contract.StatusBusy}
			}
			times = append(times, req.IdentifyTime)
			return struct{}{}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	if err := light.Identify().HandleTriggerEffect(func(_ context.Context, req identifydef.TriggerEffectRequest) (struct{}, error) {
		mu.Lock()
		defer mu.Unlock()
		effects = append(effects, [2]uint8{uint8(req.EffectIdentifier), uint8(req.EffectVariant)})
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}}})
	ep, _ := light.EndpointNumber()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	identifyTime := func() uint16 {
		v, err := fabrictest.Read(ctx, pair, client.AttributeAt(ep, identifydef.ClusterID, identifydef.AttrIdentifyTime))
		if err != nil {
			t.Fatal(err)
		}
		return uint16(v.Value.El.Uint) //nolint:gosec // a uint16 attribute
	}
	if _, err := fabrictest.Invoke(ctx, pair, ep, identifydef.IdentifyRequest{IdentifyTime: 30}); err != nil {
		t.Fatal(err)
	}
	if got := identifyTime(); got == 0 || got > 30 {
		t.Fatalf("IdentifyTime %d after Identify(30)", got)
	}
	mu.Lock()
	refuse = true
	mu.Unlock()
	_, err = fabrictest.Invoke(ctx, pair, ep, identifydef.IdentifyRequest{IdentifyTime: 0})
	var se *client.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusBusy {
		t.Fatalf("a refused Identify: %v, want BUSY", err)
	}
	if got := identifyTime(); got == 0 {
		t.Fatal("a refused Identify(0) stopped the identification")
	}
	mu.Lock()
	refuse = false
	mu.Unlock()
	// An effect other than FinishEffect and StopEffect while identifying
	// stops the identification first (HandleIdentify with 0), as matter.js
	// IdentifyServer.ts:triggerEffect at 2fc8945be.
	if _, err := fabrictest.Invoke(ctx, pair, ep, identifydef.TriggerEffectRequest{EffectIdentifier: identifydef.EffectIdentifierBlink, EffectVariant: identifydef.EffectVariantDefault}); err != nil {
		t.Fatal(err)
	}
	if got := identifyTime(); got != 0 {
		t.Fatalf("IdentifyTime %d after TriggerEffect(Blink) while identifying, want 0", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(times) != 2 || times[0] != 30 || times[1] != 0 {
		t.Fatalf("HandleIdentify got %v, want [30 0]", times)
	}
	if len(effects) != 1 || effects[0] != [2]uint8{uint8(identifydef.EffectIdentifierBlink), uint8(identifydef.EffectVariantDefault)} {
		t.Fatalf("HandleTriggerEffect got %v", effects)
	}
}
