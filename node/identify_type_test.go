// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// aggregatorIdentify records the Aggregator's Identify commands.
type aggregatorIdentify struct {
	mu    sync.Mutex
	times []uint16
}

func (h *aggregatorIdentify) MatterIdentify(_ context.Context, identifyTime uint16) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.times = append(h.times, identifyTime)
	return nil
}

func (*aggregatorIdentify) MatterTriggerEffect(context.Context, uint8, uint8) error { return nil }

// TestIdentifyTypeThroughTheFacade: the IdentifyType the host states
// reaches every endpoint of the facade — a bridged device through its
// identifydef.Declare's Initial, the Aggregator through
// node.Config.AggregatorIdentify, with its handler — and an endpoint that
// states none serves None, matter.js's default (IdentifyServer.ts:36-39 at
// 2fc8945be).
func TestIdentifyTypeThroughTheFacade(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	lit, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("lit")},
		identifydef.Declare{Initial: identifydef.Patch{IdentifyType: new(identifydef.IdentifyTypeLightOutput)}})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("plain")})
	if err != nil {
		t.Fatal(err)
	}
	h := &aggregatorIdentify{}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{lit, plain},
		Configure: func(cfg *node.Config) {
			cfg.AggregatorIdentify = node.AggregatorIdentify{Type: identifydef.IdentifyTypeAudibleBeep, Handler: h}
		},
	}})
	n := pair.Device.Node()
	ctx := observeContext(t)
	litEP, _ := lit.EndpointNumber()
	plainEP, _ := plain.EndpointNumber()
	for _, tc := range []struct {
		name string
		ep   datatype.EndpointNumber
		want identifydef.IdentifyTypeEnum
	}{
		{"the Aggregator", 1, identifydef.IdentifyTypeAudibleBeep},
		{"a device that states LightOutput", litEP, identifydef.IdentifyTypeLightOutput},
		{"a device that states none", plainEP, identifydef.IdentifyTypeNone},
	} {
		v, err := n.ReadAttribute(ctx, tc.ep, identifydef.ClusterID, identifydef.AttrIdentifyType)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got, ok := v.Value.(uint8); !ok || identifydef.IdentifyTypeEnum(got) != tc.want {
			t.Errorf("%s: IdentifyType = %#v, want %d", tc.name, v.Value, tc.want)
		}
	}
	if _, err := fabrictest.Invoke(ctx, pair, cmdPath(1, identifydef.ClusterID, identifydef.CmdIdentify).Endpoint, spec.CustomRequest{Cluster: cmdPath(1, identifydef.ClusterID, identifydef.CmdIdentify).Cluster, Command: cmdPath(1, identifydef.ClusterID, identifydef.CmdIdentify).Command, Fields: identifydef.IdentifyRequest{IdentifyTime: 3}}); err != nil {
		t.Fatalf("Identify on the Aggregator: %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.times) == 0 || h.times[0] != 3 {
		t.Fatalf("the Aggregator's handler saw %v, want the Identify for 3 s first", h.times)
	}
}

// TestAggregatorIdentifyTypeOutsideTheEnumIsRefused: Config.Validate holds
// AggregatorIdentify.Type to IdentifyTypeEnum.
func TestAggregatorIdentifyTypeOutsideTheEnumIsRefused(t *testing.T) {
	t.Parallel()
	cfg := node.Config{Surface: surface.Policies{Version: surface.Matter16}, AggregatorIdentify: node.AggregatorIdentify{Type: identifydef.IdentifyTypeActuator + 1}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted an AggregatorIdentify.Type outside IdentifyTypeEnum")
	}
}
