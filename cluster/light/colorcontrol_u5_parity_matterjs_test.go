// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// The cases of matter.js packages/node/test/behaviors/color-control/
// ColorControlServerTest.ts (at effbe2151) that the certification wave
// (unit U5) ports by meaning; each subtest carries the it name. The light
// is matter.js's colorLightState (lightIn): every colour feature, physical
// colour temperature 153..370, On, ExecuteIfOff set, transitions managed.

// loopFromHue is the ColorLoopSet the cases start a colour loop with.
var loopFromHue = ccdef.ColorLoopSetRequest{
	UpdateFlags: ccdef.UpdateFlagsUpdateAction,
	Action:      ccdef.ColorLoopActionActivateFromEnhancedCurrentHue, Direction: ccdef.ColorLoopDirectionIncrement, Time: 25,
}

// loopTime10 is the ColorLoopSet that changes the loop time alone.
var loopTime10 = ccdef.ColorLoopSetRequest{
	UpdateFlags: ccdef.UpdateFlagsUpdateTime,
	Action:      ccdef.ColorLoopActionDeactivate, Direction: ccdef.ColorLoopDirectionIncrement, Time: 10,
}

// names reads the report log in order as "<name>=<value>".
func (r *reportLog) names(name map[datatype.AttributeID]string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, fmt.Sprintf("%s=%d", name[e.attr], e.value))
	}
	return out
}

// times returns when attr was reported, relative to the watch's start.
func (r *reportLog) times(attr datatype.AttributeID) []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []time.Duration
	for _, e := range r.entries {
		if e.attr == attr {
			out = append(out, e.at)
		}
	}
	return out
}

// TestColorControlHueTransitionTiming ports the hue transition cases of
// describe "ColorControlServer".
func TestColorControlHueTransitionTiming(t *testing.T) {
	t.Run("runs a transition to the hue minimum for the requested time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialHue = 254 })
			defer srv.MatterClose(context.Background())
			r := watch(srv, ccdef.AttrCurrentHue, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 0, Direction: ccdef.DirectionUp, TransitionTime: 100})
			settle(12 * time.Second)
			r.mu.Lock()
			last := r.entries[len(r.entries)-1].at
			r.mu.Unlock()
			if last != 10*time.Second || read(t, srv, ccdef.AttrCurrentHue) != 0 {
				t.Errorf("last report at %v, hue %d; want 10s and 0", last, read(t, srv, ccdef.AttrCurrentHue))
			}
		})
	})
	// The test's expected events carry one hue per second; as
	// TestCyclicHueDownwards reads them from the engine 100 ms before each
	// second, the path is read here from the state 50 ms after those
	// steps (the Go light's CurrentHue reports run at another phase), and
	// the end after the transition time.
	for _, tc := range []struct {
		name      string
		from, to  uint8
		direction ccdef.DirectionEnum
		time      uint16
		want      []uint64
	}{
		{"takes the shortest way across the hue minimum", 1, 253, ccdef.DirectionShortest, 30, []uint64{0, 254, 253}},
		{"takes the longest way across the hue minimum", 128, 129, ccdef.DirectionLongest, 60, []uint64{90, 48, 5, 218, 176, 133}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialHue = tc.from })
				defer srv.MatterClose(context.Background())
				invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: tc.to, Direction: tc.direction, TransitionTime: tc.time})
				settle(950 * time.Millisecond) // the reads sit between the steps
				got := make([]uint64, 0, len(tc.want))
				got = append(got, read(t, srv, ccdef.AttrCurrentHue))
				for range tc.want[1:] {
					settle(time.Second)
					got = append(got, read(t, srv, ccdef.AttrCurrentHue))
				}
				settle(time.Duration(tc.time)*100*time.Millisecond - time.Duration(len(tc.want))*time.Second + 100*time.Millisecond)
				if !slices.Equal(got, tc.want) || read(t, srv, ccdef.AttrCurrentHue) != uint64(tc.to) {
					t.Errorf("hue each second %v, then %d; want %v, then %d", got, read(t, srv, ccdef.AttrCurrentHue), tc.want, tc.to)
				}
			})
		})
	}
}

// TestColorControlHueModes ports cases of describe "ColorControl hue move".
func TestColorControlHueModes(t *testing.T) {
	t.Run("sets the enhanced hue color mode on EnhancedMoveToHue", func(t *testing.T) {
		srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
		invoke(t, srv, ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 1000, Direction: ccdef.DirectionUp})
		if m := read(t, srv, ccdef.AttrEnhancedColorMode); m != uint64(light.ColorModeEnhancedHueSaturation) {
			t.Errorf("EnhancedColorMode %d, want enhanced hue and saturation", m)
		}
	})
	t.Run("keeps moving hue while saturation commands arrive faster than the step interval", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(context.Background())
			invoke(t, srv, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeUp, Rate: 100})
			for s := uint8(10); s <= 100; s += 10 {
				invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: s, TransitionTime: 10})
				for range 5 {
					settle(10 * time.Millisecond)
				}
			}
			if h := read(t, srv, ccdef.AttrCurrentHue); h < 40 {
				t.Errorf("hue %d after 500 ms at 100 per second, want at least 40", h)
			}
		})
	})
}

// TestColorControlLoopDeactivateAfterModeSwitch ports describe "ColorControl
// color loop ownership" > "leaves the enhanced hue alone where ColorLoopSet
// deactivates a color loop after a color mode switch". matter.js runs it on
// a server whose stopColorLoopLogic override does not stop the loop; the Go
// server has no such seam (light.Config), so the case runs on its own stop.
func TestColorControlLoopDeactivateAfterModeSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
		defer srv.MatterClose(context.Background())
		invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
		settle(time.Second)
		invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 20000, ColorY: 20000})
		before := read(t, srv, ccdef.AttrEnhancedCurrentHue)
		if before == read(t, srv, ccdef.AttrColorLoopStoredEnhancedHue) {
			t.Fatal("the loop did not move the enhanced hue away from the stored one")
		}
		invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionDeactivate, Time: 25})
		if read(t, srv, ccdef.AttrColorLoopActive) != 0 || read(t, srv, ccdef.AttrEnhancedCurrentHue) != before {
			t.Errorf("loop %d, enhanced hue %d; want inactive and %d", read(t, srv, ccdef.AttrColorLoopActive), read(t, srv, ccdef.AttrEnhancedCurrentHue), before)
		}
	})
}

// moves reports whether attr changes within a second.
func moves(t *testing.T, srv *light.ColorControlServer, attr datatype.AttributeID) bool {
	t.Helper()
	before := read(t, srv, attr)
	settle(time.Second)
	return read(t, srv, attr) != before
}

// TestColorControlStopU5 ports the cases of describe "ColorControl stop"
// that no earlier port covers.
func TestColorControlStopU5(t *testing.T) {
	ctx := context.Background()
	stopMoveStep := func(t *testing.T, srv *light.ColorControlServer) {
		t.Helper()
		invoke(t, srv, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{})
	}
	type stop struct {
		name string
		do   func(*testing.T, *light.ColorControlServer)
	}
	moveHueStop := stop{"MoveHue", func(t *testing.T, srv *light.ColorControlServer) {
		t.Helper()
		invoke(t, srv, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeStop})
	}}
	moveSaturationStop := stop{"MoveSaturation", func(t *testing.T, srv *light.ColorControlServer) {
		t.Helper()
		invoke(t, srv, ccdef.CmdMoveSaturation, ccdef.MoveSaturationRequest{MoveMode: ccdef.MoveModeStop})
	}}
	enhancedMoveHueStop := stop{"EnhancedMoveHue", func(t *testing.T, srv *light.ColorControlServer) {
		t.Helper()
		invoke(t, srv, ccdef.CmdEnhancedMoveHue, ccdef.EnhancedMoveHueRequest{MoveMode: ccdef.MoveModeStop})
	}}
	moveCTStop := stop{"MoveColorTemperature with MoveMode Stop", func(t *testing.T, srv *light.ColorControlServer) {
		t.Helper()
		invoke(t, srv, ccdef.CmdMoveColorTemperature, ccdef.MoveColorTemperatureRequest{MoveMode: ccdef.MoveModeStop})
	}}

	t.Run("reports zero on StopMoveStep after a shorter saturation transition replaced a longer one beside a color loop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
			for _, tt := range []uint16{100, 10} {
				invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 254, TransitionTime: tt})
			}
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 10}) {
				t.Errorf("RemainingTime reports %v, want [100 10]", got)
			}
			stopMoveStep(t, srv)
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 10, 0}) {
				t.Errorf("RemainingTime reports %v, want [100 10 0]", got)
			}
		})
	})
	for _, s := range []stop{moveHueStop, moveSaturationStop, enhancedMoveHueStop} {
		t.Run("leaves the color mode and the color alone on ${command} with MoveMode Stop while idle/"+s.name, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeXY, func(c *light.Config) {
				c.InitialX, c.InitialY, c.InitialHue, c.InitialSaturation = 20000, 20000, 10, 10
			})
			s.do(t, srv)
			if m := read(t, srv, ccdef.AttrColorMode); m != uint64(light.ColorModeXY) || read(t, srv, ccdef.AttrEnhancedColorMode) != uint64(light.ColorModeXY) {
				t.Errorf("ColorMode %d, want x and y", m)
			}
			got := []uint64{read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY), read(t, srv, ccdef.AttrCurrentHue), read(t, srv, ccdef.AttrCurrentSaturation)}
			if !slices.Equal(got, []uint64{20000, 20000, 10, 10}) {
				t.Errorf("x, y, hue, saturation %v, want [20000 20000 10 10]", got)
			}
		})
		t.Run("stops the saturation, reports zero and keeps a color loop running on ${command} with MoveMode Stop/"+s.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
				defer srv.MatterClose(ctx)
				r := watch(srv, ccdef.AttrRemainingTime)
				invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
				invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 254, TransitionTime: 100})
				s.do(t, srv)
				if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 0}) {
					t.Errorf("RemainingTime reports %v, want [100 0]", got)
				}
				if read(t, srv, ccdef.AttrColorLoopActive) != 1 {
					t.Error("the colour loop is not active")
				}
				sat := read(t, srv, ccdef.AttrCurrentSaturation)
				if !moves(t, srv, ccdef.AttrEnhancedCurrentHue) || read(t, srv, ccdef.AttrCurrentSaturation) != sat {
					t.Error("want the loop moving the enhanced hue and the saturation stopped")
				}
			})
		})
	}
	for _, s := range []stop{moveHueStop, enhancedMoveHueStop} {
		t.Run("stops an enhanced hue transition and reports zero on ${command} with MoveMode Stop/"+s.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
				defer srv.MatterClose(ctx)
				r := watch(srv, ccdef.AttrRemainingTime)
				invoke(t, srv, ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 40000, Direction: ccdef.DirectionUp, TransitionTime: 100})
				settle(300 * time.Millisecond)
				s.do(t, srv)
				at := read(t, srv, ccdef.AttrEnhancedCurrentHue)
				settle(2 * time.Second)
				got := r.values(ccdef.AttrRemainingTime)
				if len(got) == 0 || got[len(got)-1] != 0 || read(t, srv, ccdef.AttrEnhancedCurrentHue) != at {
					t.Errorf("RemainingTime reports %v, enhanced hue %d then %d", got, at, read(t, srv, ccdef.AttrEnhancedCurrentHue))
				}
			})
		})
	}
	t.Run("restarts a moving color loop with the new time where ColorLoopSet changes the time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
				UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionActivateFromEnhancedCurrentHue,
				Direction: ccdef.ColorLoopDirectionDecrement, Time: 25,
			})
			invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
				UpdateFlags: ccdef.UpdateFlagsUpdateTime, Action: ccdef.ColorLoopActionActivateFromEnhancedCurrentHue,
				Direction: ccdef.ColorLoopDirectionDecrement, Time: 100,
			})
			settle(time.Second)
			before := read(t, srv, ccdef.AttrEnhancedCurrentHue)
			settle(time.Second)
			if d := (before - read(t, srv, ccdef.AttrEnhancedCurrentHue) + 0x10000) % 0x10000; d != 655 {
				t.Errorf("enhanced hue fell by %d in a second, want 655 (loop time 100 s)", d)
			}
		})
	})
	for _, m := range []struct {
		name string
		cmd  datatype.CommandID
		req  any
	}{
		{"MoveToHue", ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 200, Direction: ccdef.DirectionUp, TransitionTime: 100}},
		{"MoveHue", ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeUp, Rate: 10}},
		{"StepHue", ccdef.CmdStepHue, ccdef.StepHueRequest{StepMode: ccdef.StepModeUp, StepSize: 50, TransitionTime: 100}},
		{"MoveToHueAndSaturation", ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 200, Saturation: 200, TransitionTime: 100}},
		{"EnhancedMoveToHue", ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 30000, Direction: ccdef.DirectionUp, TransitionTime: 100}},
		{"EnhancedMoveHue", ccdef.CmdEnhancedMoveHue, ccdef.EnhancedMoveHueRequest{MoveMode: ccdef.MoveModeUp, Rate: 1000}},
		{"EnhancedStepHue", ccdef.CmdEnhancedStepHue, ccdef.EnhancedStepHueRequest{StepMode: ccdef.StepModeUp, StepSize: 10000, TransitionTime: 100}},
		{"EnhancedMoveToHueAndSaturation", ccdef.CmdEnhancedMoveToHueAndSaturation, ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 30000, Saturation: 200, TransitionTime: 100}},
	} {
		t.Run("stops the hue movement of ${command} that replaced a color loop on StopMoveStep/"+m.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
				defer srv.MatterClose(ctx)
				invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
				invoke(t, srv, m.cmd, m.req)
				stopMoveStep(t, srv)
				invoke(t, srv, ccdef.CmdColorLoopSet, loopTime10)
				eh, h := read(t, srv, ccdef.AttrEnhancedCurrentHue), read(t, srv, ccdef.AttrCurrentHue)
				settle(time.Second)
				if read(t, srv, ccdef.AttrEnhancedCurrentHue) != eh || read(t, srv, ccdef.AttrCurrentHue) != h {
					t.Error("the hue moved after StopMoveStep")
				}
			})
		})
	}
	t.Run("keeps a color loop started from ColorLoopStartEnhancedHue running on StopMoveStep", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
				UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionActivateFromColorLoopStartEnhancedHue,
				Direction: ccdef.ColorLoopDirectionIncrement, Time: 25,
			})
			stopMoveStep(t, srv)
			if !moves(t, srv, ccdef.AttrEnhancedCurrentHue) {
				t.Error("the colour loop stopped")
			}
		})
	})
	t.Run("leaves the enhanced hue alone where ColorLoopSet changes the time after ColorLoopSet deactivated a color loop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
			invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionDeactivate, Time: 25})
			invoke(t, srv, ccdef.CmdColorLoopSet, loopTime10)
			if moves(t, srv, ccdef.AttrEnhancedCurrentHue) {
				t.Error("the enhanced hue moved")
			}
		})
	})
	t.Run("leaves the enhanced hue alone where ColorLoopSet changes the time after a color mode switch stopped a color loop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
			invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 20000, ColorY: 20000})
			invoke(t, srv, ccdef.CmdColorLoopSet, loopTime10)
			if moves(t, srv, ccdef.AttrEnhancedCurrentHue) || read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeXY) {
				t.Error("want the enhanced hue still and the x and y mode")
			}
		})
	})
	t.Run("stops the x and y movement where a command switches the color mode", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 40000, ColorY: 30000, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300})
			x, y := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY)
			settle(time.Second)
			if read(t, srv, ccdef.AttrCurrentX) != x || read(t, srv, ccdef.AttrCurrentY) != y {
				t.Error("x or y moved after the mode switch")
			}
		})
	})
	t.Run("stops the saturation, reports zero and keeps a color loop running on MoveColor with zero rates", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
			invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 254, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{})
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 0}) {
				t.Errorf("RemainingTime reports %v, want [100 0]", got)
			}
			if read(t, srv, ccdef.AttrColorLoopActive) != 1 {
				t.Error("the colour loop is not active")
			}
			sat := read(t, srv, ccdef.AttrCurrentSaturation)
			if !moves(t, srv, ccdef.AttrEnhancedCurrentHue) || read(t, srv, ccdef.AttrCurrentSaturation) != sat {
				t.Error("want the loop moving the enhanced hue and the saturation stopped")
			}
		})
	})
	t.Run("stops the enhanced hue movement of a color loop where a command switches the color mode", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
			invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 20000, ColorY: 20000})
			if moves(t, srv, ccdef.AttrEnhancedCurrentHue) || read(t, srv, ccdef.AttrColorLoopActive) != 1 {
				t.Errorf("want the enhanced hue still and ColorLoopActive 1, got %d", read(t, srv, ccdef.AttrColorLoopActive))
			}
		})
	})
	t.Run("stops an enhanced hue movement that replaced a color loop on EnhancedMoveHue with MoveMode Stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
			invoke(t, srv, ccdef.CmdEnhancedMoveHue, ccdef.EnhancedMoveHueRequest{MoveMode: ccdef.MoveModeDown, Rate: 1000})
			enhancedMoveHueStop.do(t, srv)
			if moves(t, srv, ccdef.AttrEnhancedCurrentHue) {
				t.Error("the enhanced hue moved after the Stop")
			}
		})
	})
	t.Run("stops an enhanced hue transition that replaced a color loop and reports zero on StopMoveStep", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			r := watch(srv, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
			invoke(t, srv, ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 30000, Direction: ccdef.DirectionUp, TransitionTime: 100})
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100}) {
				t.Errorf("RemainingTime reports %v, want [100]", got)
			}
			stopMoveStep(t, srv)
			if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 0}) {
				t.Errorf("RemainingTime reports %v, want [100 0]", got)
			}
			if moves(t, srv, ccdef.AttrEnhancedCurrentHue) {
				t.Error("the enhanced hue moved after StopMoveStep")
			}
		})
	})
	t.Run("reports nothing and leaves the color alone on MoveHue with MoveMode Stop while idle in the hue mode", func(t *testing.T) {
		srv := lightIn(t, true, light.ColorModeHueSaturation, func(c *light.Config) { c.InitialHue, c.InitialSaturation = 100, 100 })
		r := watch(srv, ccdef.AttrRemainingTime, ccdef.AttrCurrentHue, ccdef.AttrCurrentSaturation)
		moveHueStop.do(t, srv)
		if got := r.names(nil); len(got) != 0 {
			t.Errorf("reports %v, want none", got)
		}
		if read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeHueSaturation) || read(t, srv, ccdef.AttrCurrentHue) != 100 || read(t, srv, ccdef.AttrCurrentSaturation) != 100 {
			t.Error("the Stop changed the mode or the colour")
		}
	})
	for _, s := range []stop{moveCTStop, {"StopMoveStep", stopMoveStep}} {
		t.Run("reports zero remaining time on ${command} after a color mode switch stopped a color loop/"+s.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
				defer srv.MatterClose(ctx)
				r := watch(srv, ccdef.AttrRemainingTime)
				invoke(t, srv, ccdef.CmdColorLoopSet, loopFromHue)
				invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 100})
				if read(t, srv, ccdef.AttrColorLoopActive) != 1 {
					t.Error("ColorLoopActive is not 1 after the mode switch")
				}
				if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100}) {
					t.Errorf("RemainingTime reports %v, want [100]", got)
				}
				s.do(t, srv)
				if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 0}) {
					t.Errorf("RemainingTime reports %v, want [100 0]", got)
				}
			})
		})
	}
}

// TestColorControlReplacementReports ports the report-order cases of
// describe "ColorControl stop" where a command replaces a running
// transition.
func TestColorControlReplacementReports(t *testing.T) {
	ctx := context.Background()
	name := map[datatype.AttributeID]string{
		ccdef.AttrCurrentHue: "hue", ccdef.AttrCurrentSaturation: "saturation",
		ccdef.AttrRemainingTime: "time",
	}
	t.Run("reports both new values before the end where MoveToHueAndSaturation replaces their transitions", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			r := watch(srv, ccdef.AttrCurrentHue, ccdef.AttrCurrentSaturation, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 200, Saturation: 200, TransitionTime: 200})
			settle(1050 * time.Millisecond)
			invoke(t, srv, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 100, Saturation: 100})
			synctest.Wait()
			got := r.names(name)
			if len(got) < 3 {
				t.Fatalf("reports %v", got)
			}
			end := got[len(got)-3:]
			head := slices.Sorted(slices.Values(end[:2]))
			if end[2] != "time=0" || !slices.Equal(head, []string{"hue=100", "saturation=100"}) {
				t.Errorf("reports end %v, want hue=100 and saturation=100, then time=0", end)
			}
		})
	})
	t.Run("leaves the rate limit of a moving hue alone where a command sets the saturation at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			r := watch(srv, ccdef.AttrCurrentHue)
			moveHue := ccdef.MoveToHueRequest{Hue: 200, Direction: ccdef.DirectionUp, TransitionTime: 300}
			invoke(t, srv, ccdef.CmdMoveToHue, moveHue)
			settle(500 * time.Millisecond)
			invoke(t, srv, ccdef.CmdMoveToHue, moveHue)
			settle(1550 * time.Millisecond)
			invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 100})
			settle(900 * time.Millisecond)
			if !moves(t, srv, ccdef.AttrCurrentHue) {
				t.Error("the hue transition ended")
			}
			at := r.times(ccdef.AttrCurrentHue)
			for i := 1; i < len(at); i++ {
				if at[i]-at[i-1] < time.Second {
					t.Errorf("CurrentHue reported at %v: %v apart", at, at[i]-at[i-1])
				}
			}
		})
	})
	t.Run("reports the converted saturation before the end where MoveToHue ends a color temperature transition", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := lightIn(t, true, light.ColorModeHueSaturation, nil)
			defer srv.MatterClose(ctx)
			r := watch(srv, ccdef.AttrCurrentHue, ccdef.AttrCurrentSaturation, ccdef.AttrRemainingTime)
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 200})
			settle(1050 * time.Millisecond)
			invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 100, Direction: ccdef.DirectionUp})
			synctest.Wait()
			r.mu.Lock()
			kinds := make([]datatype.AttributeID, 0, len(r.entries))
			var last uint64
			for _, e := range r.entries {
				kinds = append(kinds, e.attr)
				last = e.value
			}
			r.mu.Unlock()
			n := len(kinds)
			if n == 0 || kinds[n-1] != ccdef.AttrRemainingTime || last != 0 {
				t.Fatalf("reports %v, want RemainingTime 0 last", r.names(name))
			}
			earlierTime, lastSat := -1, -1
			for i, k := range kinds[:n-1] {
				switch k {
				case ccdef.AttrRemainingTime:
					earlierTime = i
				case ccdef.AttrCurrentSaturation:
					lastSat = i
				}
			}
			if lastSat <= earlierTime {
				t.Errorf("reports %v: the last saturation report is not after the earlier RemainingTime report", r.names(name))
			}
		})
	})
}

// TestColorControlStepTiming ports describe "ColorControl step timing":
// halfway after a second of a two-second step, the target after it.
func TestColorControlStepTiming(t *testing.T) {
	type val struct {
		attr   datatype.AttributeID
		lo, hi uint64
		end    uint64
	}
	for _, tc := range []struct {
		name string
		mode ccdef.EnhancedColorModeEnum
		cfg  func(*light.Config)
		cmd  datatype.CommandID
		req  any
		vals []val
	}{
		{
			"steps the hue down over the transition time", light.ColorModeHueSaturation,
			func(c *light.Config) { c.InitialHue = 200 }, ccdef.CmdStepHue,
			ccdef.StepHueRequest{StepMode: ccdef.StepModeDown, StepSize: 100, TransitionTime: 20},
			[]val{{ccdef.AttrCurrentHue, 145, 155, 100}},
		},
		{
			"steps the enhanced hue down over the transition time", light.ColorModeEnhancedHueSaturation,
			func(c *light.Config) { c.InitialEnhancedHue = 40000 }, ccdef.CmdEnhancedStepHue,
			ccdef.EnhancedStepHueRequest{StepMode: ccdef.StepModeDown, StepSize: 10000, TransitionTime: 20},
			[]val{{ccdef.AttrEnhancedCurrentHue, 34500, 35500, 30000}},
		},
		{
			"steps the saturation down over the transition time", light.ColorModeHueSaturation,
			func(c *light.Config) { c.InitialSaturation = 200 }, ccdef.CmdStepSaturation,
			ccdef.StepSaturationRequest{StepMode: ccdef.StepModeDown, StepSize: 100, TransitionTime: 20},
			[]val{{ccdef.AttrCurrentSaturation, 145, 155, 100}},
		},
		{
			"steps x down and y up over the transition time", light.ColorModeXY,
			func(c *light.Config) { c.InitialX, c.InitialY = 30000, 30000 }, ccdef.CmdStepColor,
			ccdef.StepColorRequest{StepX: -10000, StepY: 10000, TransitionTime: 20},
			[]val{{ccdef.AttrCurrentX, 24500, 25500, 20000}, {ccdef.AttrCurrentY, 34500, 35500, 40000}},
		},
		{
			"steps the color temperature down over the transition time", light.ColorModeColorTemperature,
			func(c *light.Config) { c.InitialMireds = 300 }, ccdef.CmdStepColorTemperature,
			ccdef.StepColorTemperatureRequest{StepMode: ccdef.StepModeDown, StepSize: 100, TransitionTime: 20},
			[]val{{ccdef.AttrColorTemperatureMireds, 245, 255, 200}},
		},
		{
			"moves the enhanced hue and saturation over the transition time", light.ColorModeEnhancedHueSaturation,
			func(c *light.Config) { c.InitialEnhancedHue, c.InitialSaturation = 10000, 50 }, ccdef.CmdEnhancedMoveToHueAndSaturation,
			ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 30000, Saturation: 150, TransitionTime: 20},
			[]val{{ccdef.AttrEnhancedCurrentHue, 19500, 20500, 30000}, {ccdef.AttrCurrentSaturation, 95, 105, 150}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := lightIn(t, true, tc.mode, tc.cfg)
				defer srv.MatterClose(context.Background())
				invoke(t, srv, tc.cmd, tc.req)
				settle(time.Second)
				for _, v := range tc.vals {
					if got := read(t, srv, v.attr); got < v.lo || got > v.hi {
						t.Errorf("0x%04X %d after a second, want %d..%d", v.attr, got, v.lo, v.hi)
					}
				}
				settle(1100 * time.Millisecond)
				for _, v := range tc.vals {
					if got := read(t, srv, v.attr); got != v.end {
						t.Errorf("0x%04X %d at the end, want %d", v.attr, got, v.end)
					}
				}
			})
		})
	}
}
