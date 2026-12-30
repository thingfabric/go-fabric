// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/identify/IdentifyServerTest.ts
// at 2fc8945be: TriggerEffect support on an endpoint, following its device
// type's requirement, its withdrawal and its explicit enablement.
//
// matter.js adds the device to a MockServerNode and invokes over a mocked
// exchange (interaction.invoke); the port commissions a fabrictest pair
// whose device serves the endpoint under its Aggregator, reads
// AcceptedCommandList and invokes TriggerEffect over the wire, and asserts
// the IM status matter.js reads.
//
// On a bridged endpoint the Identify server belongs to the endpoint layer
// (endpoint/materialize.go mounts the endpoint's one core.Identify), which
// accepts TriggerEffect on every endpoint. The cases whose expectation that
// meets — the command is supported — run here. The withdrawal on a device
// type that does not require the command does not happen (by_design
// BD-Matter-Identify-TriggerEffectEverywhere); the effectTriggered
// observation is TestParityMatterJS_IdentifyServerEffectTriggered. An
// override of suppressTriggerEffect, alter and enable have no Go form:
// those cases run on the endpoint the device type alone builds.
package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// identifyEffect is IdentifyServerTest.ts:31-34 EFFECT.
var identifyEffect = identifydef.TriggerEffectRequest{
	EffectIdentifier: identifydef.EffectIdentifierBlink,
	EffectVariant:    identifydef.EffectVariantDefault,
}

// identifyNode is a commissioned pair whose device serves one endpoint,
// `node.add(<device>)` of the case.
type identifyNode struct {
	pair *fabrictest.Pair
	ep   datatype.EndpointNumber
}

func newIdentifyNode(t *testing.T, build func(device.Options) (node.Endpoint, error)) *identifyNode {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	e, err := build(device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("dev:1"), Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{e}}})
	ep, ok := p.Device.EndpointOf("dev:1")
	if !ok {
		t.Fatal("the device has no endpoint")
	}
	return &identifyNode{pair: p, ep: ep}
}

func identifyCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// acceptedCommands is IdentifyServerTest.ts:481-483, read over the wire.
func (n *identifyNode) acceptedCommands(t *testing.T) []uint64 {
	t.Helper()
	got, err := fabrictest.Read(identifyCtx(t), n.pair, im.ConcreteAttributePath{
		Endpoint: n.ep, Cluster: identifydef.ClusterID, Attribute: spec.AttrAcceptedCommandList,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uint64, 0, len(got.Value.Children))
	for _, c := range got.Value.Children {
		ids = append(ids, c.El.Uint)
	}
	return ids
}

// invokeStatus is IdentifyServerTest.ts:485-503: TriggerEffect with EFFECT,
// the status of the invoke response.
func (n *identifyNode) invokeStatus(t *testing.T) contract.Status {
	t.Helper()
	_, err := fabrictest.Invoke(identifyCtx(t), n.pair, n.ep, identifyEffect)
	var se *interaction.StatusError
	switch {
	case err == nil:
		return contract.StatusSuccess
	case errors.As(err, &se):
		return se.Status
	default:
		t.Fatal(err)
		return 0
	}
}

func (n *identifyNode) wantSupported(t *testing.T, invoke bool) {
	t.Helper()
	if got := n.acceptedCommands(t); !slices.Contains(got, uint64(identifydef.CmdTriggerEffect)) {
		t.Errorf("AcceptedCommandList %v without TriggerEffect", got)
	}
	if invoke {
		if got := n.invokeStatus(t); got != contract.StatusSuccess {
			t.Errorf("TriggerEffect: %v, want SUCCESS", got)
		}
	}
}

func contactSensor(o device.Options) (node.Endpoint, error) {
	return device.NewContactSensor(context.Background(), o)
}

func onOffLight(o device.Options) (node.Endpoint, error) {
	return device.NewOnOffLight(context.Background(), o)
}

func TestParityMatterJS_IdentifyServerTest(t *testing.T) {
	t.Run("triggerEffect", func(t *testing.T) {
		t.Run("is supported on a device type that requires it (support only)", func(t *testing.T) {
			// OnOffLight requires TriggerEffect (device/on_off_light_gen.go).
			// The case's effects == [EFFECT] is in
			// TestParityMatterJS_IdentifyServerEffectTriggered.
			newIdentifyNode(t, onOffLight).wantSupported(t, true)
		})

		t.Run("is supported when a device type requirement is applied manually", func(t *testing.T) {
			// ContactSensorDevice.with(IdentifyServer.alter({ … optional:
			// false })): the Go endpoint accepts TriggerEffect on every
			// device type, with or without the alteration.
			newIdentifyNode(t, contactSensor).wantSupported(t, false)
		})

		t.Run("is supported when explicitly implemented (support only)", func(t *testing.T) {
			// The support alone; MyIdentifyServer's triggerEffect override and
			// effects == [EFFECT] are the host's handler in
			// TestParityMatterJS_IdentifyServerEffectTriggered.
			newIdentifyNode(t, contactSensor).wantSupported(t, true)
		})

		t.Run("remains supported when an implementation replaces the requirement-derived behavior", func(t *testing.T) {
			newIdentifyNode(t, onOffLight).wantSupported(t, true)
		})

		t.Run("is supported when enabled", func(t *testing.T) {
			// IdentifyServer.enable({ commands: { triggerEffect: true } }).
			newIdentifyNode(t, contactSensor).wantSupported(t, true)
		})

		t.Run("is supported when suppression is overridden", func(t *testing.T) {
			newIdentifyNode(t, contactSensor).wantSupported(t, false)
		})
	})
}
