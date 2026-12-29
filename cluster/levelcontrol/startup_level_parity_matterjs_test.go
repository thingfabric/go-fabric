// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"testing"

	gddef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
)

// TestParityMatterJS_StartUpCurrentLevel: the held server with Lighting
// applies StartUpCurrentLevel at start-up — 0 is MinLevel, null keeps
// CurrentLevel, any other value is the level — except after a software
// update and on a bridged endpoint, one row per branch of matter.js
// packages/node/src/behaviors/level-control/LevelControlServer.ts:221-245
// at 2fc8945be (initializeLighting). LevelControlServerTest.ts :1412-1424
// and :1452-1482 cover the rows but three, which follow the code: the value over
// a null level, the bridged endpoint and the server without Lighting.
func TestParityMatterJS_StartUpCurrentLevel(t *testing.T) {
	t.Parallel()
	u8 := func(v uint8) *uint8 { return &v }
	const softwareUpdate, powerOn = gddef.BootReasonSoftwareUpdateCompleted, gddef.BootReasonPowerOnReboot
	for _, c := range []struct {
		name     string
		features lvldef.Feature
		current  *uint8
		startUp  *uint8
		bridged  bool
		boot     gddef.BootReasonEnum
		want     any
	}{
		{"0 is MinLevel", lvldef.FeatureLighting, u8(200), u8(0), false, 0, uint8(1)},
		{"null keeps CurrentLevel", lvldef.FeatureLighting, u8(200), nil, false, 0, uint8(200)},
		{"a value is the level", lvldef.FeatureLighting, u8(200), u8(77), false, powerOn, uint8(77)},
		{"a value over a null level", lvldef.FeatureLighting, nil, u8(77), false, 0, uint8(77)},
		{"not after a software update", lvldef.FeatureLighting, u8(200), u8(77), false, softwareUpdate, uint8(200)},
		{"not under an Aggregator", lvldef.FeatureLighting, u8(200), u8(77), true, 0, uint8(200)},
		{"not without Lighting", 0, u8(200), u8(77), false, 0, uint8(200)},
	} {
		srv, err := levelcontrol.New(levelcontrol.HeldConfig{
			Version:  versiontest.Profile(),
			Features: c.features, CurrentLevel: c.current, StartUpCurrentLevel: c.startUp, Bridged: c.bridged, BootReason: c.boot,
		})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrCurrentLevel); v != c.want {
			t.Errorf("%s: CurrentLevel %v, want %v", c.name, v, c.want)
		}
		if c.features&lvldef.FeatureLighting != 0 {
			want := any(nil)
			if c.startUp != nil {
				want = *c.startUp
			}
			if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrStartUpCurrentLevel); v != want {
				t.Errorf("%s: StartUpCurrentLevel %v, want %v", c.name, v, want)
			}
		}
	}
}
