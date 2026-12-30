// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/BitmapWriteValidationTest.ts at
// 2fc8945be: a write of WindowCovering.Mode, which defines the four low bits
// — a reserved bit refused with CONSTRAINT_ERROR, a defined bit accepted,
// on a covering with lift and tilt and on one with tilt only.
//
// matter.js writes on a MockServerNode as administrator; the port writes
// over the wire from a commissioned fabrictest pair. The covering is a
// bridged endpoint below the Aggregator, where matter.js has endpoint 1.
package node_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

func TestBitmapWriteValidationParity(t *testing.T) {
	t.Parallel()

	// TestWindowCoveringDevice: Lift, Tilt, PositionAwareLift,
	// PositionAwareTilt, TiltBlindLift, InteriorVenetianBlind.
	liftTilt := cover.Config{
		Version:  versiontest.Profile(),
		Features: cover.ServedLiftTiltFeatures, Type: uint8(wcdef.TypeTiltBlindLift),
		EndProductType: uint8(wcdef.EndProductTypeInteriorVenetianBlind),
	}
	// TiltOnlyWindowCoveringDevice.
	tiltOnly := cover.Config{
		Version:  versiontest.Profile(),
		Features: cover.ServedTiltFeatures, Type: uint8(wcdef.TypeTiltBlindTiltOnly),
		EndProductType: uint8(wcdef.EndProductTypeTiltOnlyInteriorBlind),
	}

	for _, c := range []struct {
		name  string
		cfg   cover.Config
		value uint64
		want  contract.Status
	}{
		{"rejects a reserved bit with ConstraintError", liftTilt, 0x10, contract.StatusConstraintError},
		{"accepts a defined bit", liftTilt, 0x01, contract.StatusSuccess},
		// The write is taken: only ConfigStatus's LiftMovementReversed bit
		// needs the Lift feature. ConfigStatus itself is not read here.
		{"accepts the motor direction bit on a covering with no lift", tiltOnly, 0x01, contract.StatusSuccess},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site := quietSite(t)
			wc, err := device.NewWindowCovering(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("cover:1"), Name: "cover"},
				wcdef.Declare{HostServer: mustServer(cover.New(c.cfg))})
			if err != nil {
				t.Fatal(err)
			}
			p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{wc}}})
			ep, _ := p.Device.EndpointOf("cover:1")
			m := &mockPair{site: site, pair: p}
			mode := attrPath(ep, wcdef.ClusterID, wcdef.AttrMode)
			got := writeStatuses(parityCtx(t), t, m, interaction.WriteRequest{Path: mode, Value: uintVal(c.value)})
			assertWriteStatuses(t, got, []interaction.WriteStatus{{Path: mode, Status: c.want}})
		})
	}
}
