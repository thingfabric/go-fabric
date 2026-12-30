// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// countingScenes is an onoff.Scenes that counts the invalidations.
type countingScenes struct {
	mu          sync.Mutex
	invalidated int
}

func (c *countingScenes) MakeAllFabricSceneInfoEntriesInvalid() {
	c.mu.Lock()
	c.invalidated++
	c.mu.Unlock()
}

func (c *countingScenes) StoreGlobalScene(context.Context, datatype.FabricIndex)  {}
func (c *countingScenes) RecallGlobalScene(context.Context, datatype.FabricIndex) {}

func (c *countingScenes) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.invalidated
}

// TestParityMatterJS_ColorControlInvalidatesScenes: with the endpoint's
// scenes port the ColorControl server invalidates the current scene from
// MoveToSaturation, MoveToHueAndSaturation, MoveToColor,
// EnhancedMoveToHueAndSaturation and ColorLoopSet, after the ExecuteIfOff
// gate, and not from MoveToHue, EnhancedMoveToHue, MoveToColorTemperature and
// StopMoveStep, and takes the invalidation over from the endpoint layer —
// matter.js
// packages/node/src/behaviors/color-control/ColorControlServer.ts:664,
// :792, :839, :1110, :1175 at 2fc8945be (the calls of #invalidateScenes).
func TestParityMatterJS_ColorControlInvalidatesScenes(t *testing.T) {
	t.Parallel()
	invalidating := map[datatype.CommandID]any{
		ccdef.CmdMoveToSaturation:               ccdef.MoveToSaturationRequest{Saturation: 9},
		ccdef.CmdMoveToHueAndSaturation:         ccdef.MoveToHueAndSaturationRequest{Hue: 9, Saturation: 9},
		ccdef.CmdMoveToColor:                    ccdef.MoveToColorRequest{ColorX: 9, ColorY: 9},
		ccdef.CmdEnhancedMoveToHueAndSaturation: ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 9, Saturation: 9},
		ccdef.CmdColorLoopSet:                   ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateTime, Time: 5},
	}
	other := map[datatype.CommandID]any{
		ccdef.CmdMoveToHue:              ccdef.MoveToHueRequest{Hue: 9},
		ccdef.CmdEnhancedMoveToHue:      ccdef.EnhancedMoveToHueRequest{EnhancedHue: 9},
		ccdef.CmdMoveToColorTemperature: ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300},
		ccdef.CmdStopMoveStep:           ccdef.StopMoveStepRequest{},
	}
	for _, on := range []bool{true, false} {
		sc := &countingScenes{}
		srv := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: allColorFeatures, OnOff: &onOff{on: on}}))
		if srv.MatterInvalidatesScenes() {
			t.Fatal("invalidates scenes without a scenes port")
		}
		srv.SetScenes(sc)
		if !srv.MatterInvalidatesScenes() {
			t.Fatal("does not invalidate scenes with a scenes port")
		}
		for cmd, fields := range invalidating {
			before := sc.count()
			invoke(t, srv, cmd, fields)
			want := before
			if on {
				want++
			}
			if got := sc.count(); got != want {
				t.Errorf("on=%v command 0x%02X: %d invalidations, want %d", on, cmd, got-before, want-before)
			}
		}
		for cmd, fields := range other {
			before := sc.count()
			invoke(t, srv, cmd, fields)
			if got := sc.count(); got != before {
				t.Errorf("on=%v command 0x%02X invalidated the scene", on, cmd)
			}
		}
	}
}
