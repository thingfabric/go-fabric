// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// Cases of matter.js's ColorControlServerTest.ts and
// ColorControlScenesTest.ts that the commits be3ce5dec, 71a4454e0,
// c4c7702ff and b5524e573 added (at 2fc8945be), ported by meaning. The
// light is matter.js's colorLightState: physical
// colour temperature 153..370, On, ExecuteIfOff set.

// lightIn is a light with every colour feature in mode, its colour set by
// cfg.
func lightIn(t *testing.T, managed bool, mode ccdef.EnhancedColorModeEnum, cfg func(*light.Config)) *light.ColorControlServer {
	t.Helper()
	c := light.Config{
		Version:  versiontest.Profile(),
		Features: allColorFeatures, MinMireds: 153, MaxMireds: 370, InitialMireds: 250,
		InitialColorMode: &mode, ManageTransitions: managed, OnOff: &onOff{on: true},
	}
	if cfg != nil {
		cfg(&c)
	}
	srv := mustServer(light.New(c))
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrOptions, uint64(1)); err != nil {
		t.Fatal(err)
	}
	return srv
}

func settle(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestColorControlLoopDirectionDefault(t *testing.T) {
	t.Parallel()
	// "defaults colorLoopDirection to Decrement" (be3ce5dec).
	srv := colorLight(t, allColorFeatures, false)
	if d := read(t, srv, ccdef.AttrColorLoopDirection); d != uint64(ccdef.ColorLoopDirectionDecrement) {
		t.Errorf("ColorLoopDirection %d, want Decrement", d)
	}
}

// TestColorControlHueMove ports the two wrap cases of describe
// "ColorControl hue move": the hue wraps at both ends of the inclusive
// 0..254 range.
func TestColorControlHueMove(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hue   uint8
		mode  ccdef.MoveModeEnum
		check func(uint64) bool
	}{
		{"moves hue downwards past the minimum", 0, ccdef.MoveModeDown, func(h uint64) bool { return h > 200 }},
		{"moves hue upwards past the maximum", 254, ccdef.MoveModeUp, func(h uint64) bool { return h < 50 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialHue = tc.hue })
				defer srv.MatterClose(context.Background())
				invoke(t, srv, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: tc.mode, Rate: 10})
				settle(time.Second)
				if h := read(t, srv, ccdef.AttrCurrentHue); !tc.check(h) {
					t.Errorf("hue %d after a second", h)
				}
			})
		})
	}
}

// TestColorControlRateMoves ports describe "ColorControl rate moves"; the
// end time an application states, which "leaves y and the stated end time
// alone on MoveColor with a rate for x only without managed transitions" also
// reads, is not covered.
func TestColorControlRateMoves(t *testing.T) {
	xy := func(c *light.Config) { c.InitialX, c.InitialY = 20000, 30000 }
	for _, tc := range []struct {
		mode ccdef.MoveModeEnum
		want uint64
	}{{ccdef.MoveModeUp, 254}, {ccdef.MoveModeDown, 0}} {
		t.Run("sets the saturation to the bound on MoveSaturation without managed transitions", func(t *testing.T) {
			srv := lightIn(t, false, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialSaturation = 100 })
			invoke(t, srv, ccdef.CmdMoveSaturation, ccdef.MoveSaturationRequest{MoveMode: tc.mode, Rate: 10})
			if s := read(t, srv, ccdef.AttrCurrentSaturation); s != tc.want {
				t.Errorf("saturation %d, want %d", s, tc.want)
			}
		})
	}
	t.Run("sets x and y to the bound of their direction on MoveColor without managed transitions", func(t *testing.T) {
		srv := lightIn(t, false, light.ColorModeXY, xy)
		invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{RateX: 100, RateY: -100})
		if x, y := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY); x != 0xFEFF || y != 0 {
			t.Errorf("x %d y %d, want 0xFEFF and 0", x, y)
		}
	})
	t.Run("leaves y alone on MoveColor with a rate for x only without managed transitions", func(t *testing.T) {
		srv := lightIn(t, false, light.ColorModeXY, xy)
		invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{RateX: -100})
		if x, y := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY); x != 0 || y != 30000 {
			t.Errorf("x %d y %d, want 0 and 30000", x, y)
		}
	})
	t.Run("holds y on MoveColor with a rate for x only while a previous MoveColor moves y", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeXY, xy)
			defer srv.MatterClose(context.Background())
			invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{RateX: 1000, RateY: 1000})
			settle(time.Second)
			invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{RateX: -1000})
			heldY, x := read(t, srv, ccdef.AttrCurrentY), read(t, srv, ccdef.AttrCurrentX)
			settle(2 * time.Second)
			if heldY <= 30000 || read(t, srv, ccdef.AttrCurrentY) != heldY || read(t, srv, ccdef.AttrCurrentX) >= x {
				t.Errorf("y %d then %d, x %d then %d: want y held above 30000 and x falling", heldY, read(t, srv, ccdef.AttrCurrentY), x, read(t, srv, ccdef.AttrCurrentX))
			}
		})
	})
	t.Run("holds x on StepColor with a step for y only while a previous StepColor moves x", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeXY, xy)
			defer srv.MatterClose(context.Background())
			invoke(t, srv, ccdef.CmdStepColor, ccdef.StepColorRequest{StepX: 1000, StepY: 1000, TransitionTime: 40})
			settle(time.Second)
			invoke(t, srv, ccdef.CmdStepColor, ccdef.StepColorRequest{StepY: -500, TransitionTime: 10})
			heldX, y := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY)
			settle(4 * time.Second)
			if heldX < 20001 || heldX > 20999 || read(t, srv, ccdef.AttrCurrentX) != heldX {
				t.Errorf("x %d then %d, want held within 20001..20999", heldX, read(t, srv, ccdef.AttrCurrentX))
			}
			if got := read(t, srv, ccdef.AttrCurrentY); got != y-500 {
				t.Errorf("y %d, want %d", got, y-500)
			}
		})
	})
	t.Run("leaves the hue alone on MoveHue without managed transitions", func(t *testing.T) {
		srv := lightIn(t, false, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialHue = 100 })
		invoke(t, srv, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeUp, Rate: 10})
		if h := read(t, srv, ccdef.AttrCurrentHue); h != 100 {
			t.Errorf("hue %d, want 100", h)
		}
	})
	t.Run("moves the saturation by the rate and reports the time to its maximum on MoveSaturation with managed transitions", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialSaturation = 200 })
			defer srv.MatterClose(context.Background())
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveSaturation, ccdef.MoveSaturationRequest{MoveMode: ccdef.MoveModeUp, Rate: 10})
			settle(2 * time.Second)
			if s := read(t, srv, ccdef.AttrCurrentSaturation); s < 201 || s > 220 {
				t.Errorf("saturation %d after 2 s, want 201..220", s)
			}
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{54}) {
				t.Errorf("RemainingTime reports %v, want [54]", got)
			}
		})
	})
}

// TestColorControlCroppedTargets ports describe "ColorControl cropped
// targets".
func TestColorControlCroppedTargets(t *testing.T) {
	type tc struct {
		name           string
		mode           ccdef.EnhancedColorModeEnum
		cfg            func(*light.Config)
		cmd            datatype.CommandID
		req            any
		attr           datatype.AttributeID
		halfLo, halfHi uint64
		end            uint64
	}
	for _, c := range []tc{
		{
			"takes the whole transition time to the maximum on StepSaturation beyond it", light.ColorModeHueSaturation,
			func(c *light.Config) { c.InitialSaturation = 234 }, ccdef.CmdStepSaturation,
			ccdef.StepSaturationRequest{StepMode: ccdef.StepModeUp, StepSize: 200, TransitionTime: 10},
			ccdef.AttrCurrentSaturation, 240, 248, 254,
		},
		{
			"takes the whole transition time to the minimum on StepColor beyond it", light.ColorModeXY,
			func(c *light.Config) { c.InitialX, c.InitialY = 1000, 30000 }, ccdef.CmdStepColor,
			ccdef.StepColorRequest{StepX: -20000, TransitionTime: 10},
			ccdef.AttrCurrentX, 300, 700, 0,
		},
		{
			"takes the whole transition time to the physical maximum on MoveToColorTemperature beyond it", light.ColorModeColorTemperature,
			func(c *light.Config) { c.InitialMireds = 300 }, ccdef.CmdMoveToColorTemperature,
			ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 600, TransitionTime: 10},
			ccdef.AttrColorTemperatureMireds, 325, 345, 370,
		},
		{
			"moves down to the command maximum on StepColorTemperature Up from above it", light.ColorModeColorTemperature,
			func(c *light.Config) { c.InitialMireds = 360 }, ccdef.CmdStepColorTemperature,
			ccdef.StepColorTemperatureRequest{StepMode: ccdef.StepModeUp, StepSize: 10, TransitionTime: 10, ColorTemperatureMaximumMireds: 300},
			ccdef.AttrColorTemperatureMireds, 0, 0xFFFF, 300,
		},
		{
			"takes the whole transition time to the command maximum on StepColorTemperature beyond it", light.ColorModeColorTemperature,
			func(c *light.Config) { c.InitialMireds = 300 }, ccdef.CmdStepColorTemperature,
			ccdef.StepColorTemperatureRequest{StepMode: ccdef.StepModeUp, StepSize: 200, TransitionTime: 10, ColorTemperatureMaximumMireds: 340},
			ccdef.AttrColorTemperatureMireds, 310, 330, 340,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, c.mode, c.cfg)
				defer srv.MatterClose(context.Background())
				invoke(t, srv, c.cmd, c.req)
				settle(500 * time.Millisecond)
				half := read(t, srv, c.attr)
				settle(600 * time.Millisecond)
				if end := read(t, srv, c.attr); half < c.halfLo || half > c.halfHi || end != c.end {
					t.Errorf("halfway %d, end %d; want %d..%d and %d", half, end, c.halfLo, c.halfHi, c.end)
				}
			})
		})
	}
}

// TestColorControlStop ports cases of describe "ColorControl stop" for the
// Stop of the Move commands: Stop comes before
// any colour mode switch, MoveColorTemperature's stops only the colour
// temperature, and a Stop ends the transition of its own mode alone.
func TestColorControlStop(t *testing.T) {
	stopCT := ccdef.MoveColorTemperatureRequest{MoveMode: ccdef.MoveModeStop}
	t.Run("stops the color temperature movement and reports zero on MoveColorTemperature with MoveMode Stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeColorTemperature, nil)
			defer srv.MatterClose(context.Background())
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 100})
			settle(500 * time.Millisecond)
			invoke(t, srv, ccdef.CmdMoveColorTemperature, stopCT)
			at := read(t, srv, ccdef.AttrColorTemperatureMireds)
			settle(2 * time.Second)
			got := r.values(ccdef.AttrRemainingTime)
			if read(t, srv, ccdef.AttrColorTemperatureMireds) != at || len(got) == 0 || got[len(got)-1] != 0 || read(t, srv, ccdef.AttrRemainingTime) != 0 {
				t.Errorf("mireds %d then %d, RemainingTime reports %v", at, read(t, srv, ccdef.AttrColorTemperatureMireds), got)
			}
		})
	})
	t.Run("stops hue and saturation and reports zero on MoveSaturation with MoveMode Stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(context.Background())
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 200, Saturation: 200, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdMoveSaturation, ccdef.MoveSaturationRequest{MoveMode: ccdef.MoveModeStop})
			h, s := read(t, srv, ccdef.AttrCurrentHue), read(t, srv, ccdef.AttrCurrentSaturation)
			settle(2 * time.Second)
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 0}) {
				t.Errorf("RemainingTime reports %v, want [100 0]", got)
			}
			if read(t, srv, ccdef.AttrCurrentHue) != h || read(t, srv, ccdef.AttrCurrentSaturation) != s {
				t.Error("hue or saturation moved after the Stop")
			}
		})
	})
	t.Run("keeps hue and saturation moving on MoveColorTemperature with MoveMode Stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(context.Background())
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 254, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdMoveColorTemperature, stopCT)
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100}) {
				t.Errorf("RemainingTime reports %v, want [100]", got)
			}
			before := read(t, srv, ccdef.AttrCurrentSaturation)
			settle(time.Second)
			if read(t, srv, ccdef.AttrCurrentSaturation) == before {
				t.Error("the saturation stopped")
			}
		})
	})
	t.Run("leaves the color mode and the color alone on MoveColorTemperature with MoveMode Stop while idle", func(t *testing.T) {
		srv := lightIn(t, false, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialHue, c.InitialSaturation = 100, 100 })
		invoke(t, srv, ccdef.CmdMoveColorTemperature, stopCT)
		if read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeHueSaturation) ||
			read(t, srv, ccdef.AttrCurrentHue) != 100 || read(t, srv, ccdef.AttrCurrentSaturation) != 100 {
			t.Error("the Stop switched the mode or changed the colour")
		}
	})
	t.Run("keeps the color temperature moving on MoveHue with MoveMode Stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeColorTemperature, nil)
			defer srv.MatterClose(context.Background())
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeStop})
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100}) {
				t.Errorf("RemainingTime reports %v, want [100]", got)
			}
			if read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeColorTemperature) {
				t.Error("the Stop switched the mode")
			}
			before := read(t, srv, ccdef.AttrColorTemperatureMireds)
			settle(time.Second)
			if read(t, srv, ccdef.AttrColorTemperatureMireds) == before {
				t.Error("the colour temperature stopped")
			}
		})
	})
}

// TestColorControlColorLoopOwnership ports cases of describe "ColorControl
// color loop ownership": a hue command ends the loop's movement; a later
// Deactivate restores the stored enhanced hue only in the enhanced hue
// mode.
func TestColorControlColorLoopOwnership(t *testing.T) {
	start := ccdef.ColorLoopSetRequest{
		UpdateFlags: ccdef.UpdateFlagsUpdateAction | ccdef.UpdateFlagsUpdateTime,
		Action:      ccdef.ColorLoopActionActivateFromEnhancedCurrentHue, Direction: ccdef.ColorLoopDirectionIncrement, Time: 25,
	}
	deactivate := ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionDeactivate}
	t.Run("restores the stored enhanced hue and keeps a hue transition moving on Deactivate after EnhancedMoveToHue ended the loop movement", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeEnhancedHueSaturation, func(c *light.Config) { c.InitialEnhancedHue = 1000 })
			defer srv.MatterClose(context.Background())
			invoke(t, srv, ccdef.CmdColorLoopSet, start)
			stored := read(t, srv, ccdef.AttrColorLoopStoredEnhancedHue)
			invoke(t, srv, ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 40000, Direction: ccdef.DirectionUp, TransitionTime: 50})
			invoke(t, srv, ccdef.CmdColorLoopSet, deactivate)
			if h := read(t, srv, ccdef.AttrEnhancedCurrentHue); h != stored {
				t.Errorf("enhanced hue %d after Deactivate, want the stored %d", h, stored)
			}
			settle(time.Second)
			if h := read(t, srv, ccdef.AttrEnhancedCurrentHue); h == stored {
				t.Error("the hue transition stopped")
			}
		})
	})
	t.Run("leaves the enhanced hue alone on Deactivate after MoveToHue ended the loop movement", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeEnhancedHueSaturation, func(c *light.Config) { c.InitialEnhancedHue = 1000 })
			defer srv.MatterClose(context.Background())
			invoke(t, srv, ccdef.CmdColorLoopSet, start)
			settle(500 * time.Millisecond)
			invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 100, Direction: ccdef.DirectionUp})
			if m := read(t, srv, ccdef.AttrEnhancedColorMode); m != uint64(light.ColorModeHueSaturation) {
				t.Fatalf("EnhancedColorMode %d after MoveToHue, want hue and saturation", m)
			}
			before := read(t, srv, ccdef.AttrEnhancedCurrentHue)
			invoke(t, srv, ccdef.CmdColorLoopSet, deactivate)
			if read(t, srv, ccdef.AttrColorLoopActive) != 0 || read(t, srv, ccdef.AttrEnhancedCurrentHue) != before {
				t.Error("Deactivate restored a hue outside the enhanced hue mode")
			}
		})
	})
}

// TestColorControlSceneRecallOrder ports cases of ColorControlScenesTest.ts
// describe "ColorControl scene recall" (2fc8945be).
func TestColorControlSceneRecallOrder(t *testing.T) {
	ctx := context.Background()
	t.Run("moves the saturation of a hue and saturation scene and switches to that mode", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeColorTemperature, func(c *light.Config) { c.InitialSaturation = 10 })
			defer srv.MatterClose(ctx)
			_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrCurrentSaturation: 210, ccdef.AttrEnhancedColorMode: 0}, 2000)
			if m := read(t, srv, ccdef.AttrEnhancedColorMode); m != 0 {
				t.Errorf("EnhancedColorMode %d, want hue and saturation", m)
			}
			settle(time.Second)
			if s := read(t, srv, ccdef.AttrCurrentSaturation); s < 80 || s > 140 {
				t.Errorf("saturation %d after 1 s, want 80..140", s)
			}
			settle(1100 * time.Millisecond)
			if s := read(t, srv, ccdef.AttrCurrentSaturation); s != 210 {
				t.Errorf("saturation %d at the end, want 210", s)
			}
		})
	})
	t.Run("moves over the scene's milliseconds exactly", func(t *testing.T) {
		// matter.js Millis(transitionTimeMs) (ColorControlServer.ts:1999 at
		// 2fc8945be): 250 ms is not cut to 200 ms.
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialSaturation = 10 })
			defer srv.MatterClose(ctx)
			_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrCurrentSaturation: 210, ccdef.AttrEnhancedColorMode: 0}, 250)
			settle(200 * time.Millisecond)
			if s := read(t, srv, ccdef.AttrCurrentSaturation); s >= 210 || s < 150 {
				t.Errorf("saturation %d after 200 ms of 250, want 150..209", s)
			}
			settle(100 * time.Millisecond)
			if s := read(t, srv, ccdef.AttrCurrentSaturation); s != 210 {
				t.Errorf("saturation %d after 300 ms, want 210", s)
			}
		})
	})
	t.Run("starts an enhanced hue scene from the hue of hue and saturation mode", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) {
				c.InitialHue, c.InitialEnhancedHue, c.InitialSaturation = 100, 1000, 10
			})
			defer srv.MatterClose(ctx)
			_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{
				ccdef.AttrEnhancedCurrentHue: 30000, ccdef.AttrCurrentSaturation: 200, ccdef.AttrEnhancedColorMode: 3,
			}, 2000)
			if h := read(t, srv, ccdef.AttrEnhancedCurrentHue); h != 100<<8 {
				t.Errorf("enhanced hue %d, want %d", h, 100<<8)
			}
		})
	})
	t.Run("limits the hue from the highest enhanced hues to the hue maximum", func(t *testing.T) {
		srv := lightIn(t, false, light.ColorModeEnhancedHueSaturation, func(c *light.Config) {
			c.InitialHue, c.InitialEnhancedHue, c.InitialSaturation = 10, 0xFFFE, 10
		})
		_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrCurrentSaturation: 150, ccdef.AttrEnhancedColorMode: 0}, 0)
		if h, s := read(t, srv, ccdef.AttrCurrentHue), read(t, srv, ccdef.AttrCurrentSaturation); h != 254 || s != 150 {
			t.Errorf("hue %d saturation %d, want 254 and 150", h, s)
		}
	})
	t.Run("ignores the color of a scene in a color mode the light does not support", func(t *testing.T) {
		mode := light.ColorModeColorTemperature
		srv := mustServer(light.New(light.Config{
			Version:  versiontest.Profile(),
			Features: ccdef.FeatureColorTemperature, MinMireds: 153, MaxMireds: 370, InitialMireds: 200, InitialColorMode: &mode,
		}))
		_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: 0, ccdef.AttrColorTemperatureMireds: 300}, 0)
		if read(t, srv, ccdef.AttrColorTemperatureMireds) != 200 || read(t, srv, ccdef.AttrEnhancedColorMode) != uint64(light.ColorModeColorTemperature) {
			t.Error("an unsupported scene changed the light")
		}
	})
	t.Run("leaves the color mode where a scene lacks the values of its color mode", func(t *testing.T) {
		srv := lightIn(t, false, light.ColorModeColorTemperature, nil)
		_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: 1}, 0)
		if m := read(t, srv, ccdef.AttrEnhancedColorMode); m != uint64(light.ColorModeColorTemperature) {
			t.Errorf("EnhancedColorMode %d, want colour temperature", m)
		}
	})
	t.Run("starts no color loop from a scene in an unknown color mode", func(t *testing.T) {
		srv := lightIn(t, false, light.ColorModeEnhancedHueSaturation, nil)
		_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: 7, ccdef.AttrColorLoopActive: 1}, 0)
		if read(t, srv, ccdef.AttrColorLoopActive) != 0 {
			t.Error("the scene started a colour loop")
		}
	})
	t.Run("stops a running hue move where a scene in the same color mode is recalled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialHue, c.InitialSaturation = 10, 10 })
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeUp, Rate: 50})
			settle(500 * time.Millisecond)
			_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrCurrentSaturation: 200, ccdef.AttrEnhancedColorMode: 0}, 0)
			h := read(t, srv, ccdef.AttrCurrentHue)
			settle(time.Second)
			if read(t, srv, ccdef.AttrCurrentHue) != h || read(t, srv, ccdef.AttrCurrentSaturation) != 200 {
				t.Errorf("hue %d then %d, saturation %d; want the hue stopped and 200", h, read(t, srv, ccdef.AttrCurrentHue), read(t, srv, ccdef.AttrCurrentSaturation))
			}
		})
	})
	t.Run("stops a running color loop where the scene stores it as inactive", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeEnhancedHueSaturation, func(c *light.Config) { c.InitialEnhancedHue, c.InitialSaturation = 1000, 100 })
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
				UpdateFlags: ccdef.UpdateFlagsUpdateAction | ccdef.UpdateFlagsUpdateTime,
				Action:      ccdef.ColorLoopActionActivateFromEnhancedCurrentHue, Direction: ccdef.ColorLoopDirectionIncrement, Time: 10,
			})
			_ = srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{
				ccdef.AttrEnhancedCurrentHue: 30000, ccdef.AttrCurrentSaturation: 150, ccdef.AttrEnhancedColorMode: 3, ccdef.AttrColorLoopActive: 0,
			}, 0)
			if read(t, srv, ccdef.AttrColorLoopActive) != 0 || read(t, srv, ccdef.AttrEnhancedCurrentHue) != 30000 {
				t.Errorf("loop %d, enhanced hue %d; want inactive and 30000", read(t, srv, ccdef.AttrColorLoopActive), read(t, srv, ccdef.AttrEnhancedCurrentHue))
			}
			settle(time.Second)
			if read(t, srv, ccdef.AttrEnhancedCurrentHue) != 30000 {
				t.Error("the loop kept moving the enhanced hue")
			}
		})
	})
}
