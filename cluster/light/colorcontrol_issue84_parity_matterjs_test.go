// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestIssue84_OneWritePerCommand: a command that moves two attributes
// (MoveToColor x and y, StepColor, MoveToHueAndSaturation) reaches the
// ColorWriter once, with both targets — matter.js starts the two
// transitions inside the command's transaction, so a hook on the
// committed state sees both at once (moveToColorLogic,
// ColorControlServer.ts:857-861; Transitions.start and
// transitionImmediately, Transitions.ts:150-173, :274, :377-380, at
// 2fc8945be). A writer called once per attribute would see the target x
// with the old y first (#84).
func TestIssue84_OneWritePerCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cmd    datatype.CommandID
		fields map[uint8]any
		want   ccdef.Color
	}{
		{
			"MoveToColor", ccdef.CmdMoveToColor,
			map[uint8]any{0: uint64(45914), 1: uint64(19615), 2: uint64(0), 3: uint64(1), 4: uint64(1)},
			ccdef.Color{Mode: light.ColorModeXY, X: 45914, Y: 19615},
		},
		{
			"StepColor", ccdef.CmdStepColor,
			map[uint8]any{0: int64(1000), 1: int64(-2000), 2: uint64(0), 3: uint64(1), 4: uint64(1)},
			ccdef.Color{Mode: light.ColorModeXY, X: 13102 + 1000, Y: 22196 - 2000},
		},
		{
			"MoveToHueAndSaturation", ccdef.CmdMoveToHueAndSaturation,
			map[uint8]any{0: uint64(40), 1: uint64(200), 2: uint64(0), 3: uint64(1), 4: uint64(1)},
			ccdef.Color{Mode: light.ColorModeHueSaturation, Hue: 40, Saturation: 200},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := light.ColorModeHueSaturation
			srv := mustServer(light.New(light.Config{
				Version:  versiontest.Profile(),
				Features: ccdef.FeatureHueSaturation | ccdef.FeatureXy, InitialColorMode: &start,
			}))
			// The device's colour as observed: HS 127/127, which the XY
			// mode switch converts to x 13102, y 22196.
			srv.Set(context.Background(), ccdef.Color{Mode: light.ColorModeHueSaturation, Hue: 127, Saturation: 127})
			dev := &hsDevice{srv: srv}
			srv.SetColorWriter(dev)
			if _, err := invokeWire(context.Background(), srv, tc.cmd, tc.fields); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			writes := dev.writes()
			if len(writes) != 1 {
				t.Fatalf("the writer was driven %d times with %+v, want once with both targets", len(writes), writes)
			}
			w := writes[0]
			var ok bool
			switch tc.want.Mode {
			case light.ColorModeXY:
				ok = w.X == tc.want.X && w.Y == tc.want.Y
			case light.ColorModeHueSaturation:
				ok = w.Hue == tc.want.Hue && w.Saturation == tc.want.Saturation
			case light.ColorModeColorTemperature, light.ColorModeEnhancedHueSaturation:
				t.Fatalf("unexpected want mode %d", tc.want.Mode)
			}
			if w.Mode != tc.want.Mode || !ok {
				t.Errorf("write = %+v, want the mode and both targets of %+v", w, tc.want)
			}
		})
	}
}
