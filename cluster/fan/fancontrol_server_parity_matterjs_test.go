// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/fan-control/FanControlTest.ts
// at 2fc8945be. matter.js adds the device to a MockServerNode with the state
// it names and starts the node; the Go form is the server built over a
// host fan holding that state (the node validates nothing more of it), and
// the air purifier's OnOff the generated device mounts.
package fan_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/onoff"
	godevice "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/surface"
)

// TestFanControlServerParityMatterJS ports the describe "FanControlServer"
// (FanControlTest.ts:7-37).
func TestFanControlServerParityMatterJS(t *testing.T) {
	t.Parallel()

	// FanControlTest.ts:8-21. FanMode On — deprecated, the comment asks
	// whether a node takes it — on OffLowMedHigh at 50 percent: the server
	// builds and serves the state it was given.
	t.Run("accepts local mode tags", func(t *testing.T) {
		t.Parallel()
		half := uint8(50)
		host := &device{st: fandef.State{FanMode: fandef.FanModeOn, PercentSetting: &half, PercentCurrent: 50}}
		srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: host, Sequence: fandef.FanModeSequenceOffLowMedHigh})
		if err != nil {
			t.Fatalf("building the server: %v", err)
		}
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.AttrFanMode); !ok || v != uint8(fandef.FanModeOn) {
			t.Errorf("FanMode %v, %v, want On", v, ok)
		}
	})

	// FanControlTest.ts:23-36. An air purifier with OnOff mounted and its fan
	// Off: OnOff's default feature set is not OffOnly, so On is accepted and
	// completes.
	t.Run("has not-off-only commands by default", func(t *testing.T) {
		t.Parallel()
		purifier, err := godevice.NewAirPurifier(context.Background(), godevice.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("purifier"), Name: "purifier"},
			// The test's fanModeSequence (FanControlTest.ts:28 at 2fc8945be),
			// which device.New requires.
			onoffdef.Declare{}, fandef.Declare{Initial: fandef.Patch{FanModeSequence: new(fandef.FanModeSequenceOffLowMedHigh)}})
		if err != nil {
			t.Fatal(err)
		}
		srv, _ := purifier.OnOff().Underlying().(*onoff.Server)
		if srv == nil {
			t.Fatal("the air purifier mounted no OnOff")
		}
		if !slices.Contains(srv.MatterDescribe().AcceptedCommands, onoffdef.CmdOn) {
			t.Errorf("AcceptedCommandList %v lacks On", srv.MatterDescribe().AcceptedCommands)
		}
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.CmdOn, nil); err != nil {
			t.Fatalf("On: %v", err)
		}
	})
}
