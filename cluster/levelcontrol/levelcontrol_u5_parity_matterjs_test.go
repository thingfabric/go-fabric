// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Ports of it cases of matter.js
// packages/node/test/behaviors/level-control/LevelControlServerTest.ts at
// 2fc8945be. Each subtest carries the it name. The matter.js light, a
// DimmableLightDevice (or a SpeakerDevice, the LevelControl without
// features), is here a held server, with ManageTransitions on synctest's fake
// clock where the case runs a transition; the device kit's dimmable light
// where the case reads the On/Off cluster's own attributes; and a server over
// a host's port where the host's write is pending.
package levelcontrol_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	kit "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// event is one report of the server: kind "level" or "time", the value
// read at report time and the fake clock's time since the rig started.
type event struct {
	kind  string
	value uint16
	at    time.Duration
}

// timedEvents collects what a server reports on the wire with the time
// of each report — the test's remainingTime$Changed and
// currentLevel$Changed listeners (setup, LevelControlServerTest.ts:1008-1042).
type timedEvents struct {
	mu     sync.Mutex
	start  time.Time
	events []event
}

func record(srv *levelcontrol.Server) *timedEvents {
	e := &timedEvents{start: time.Now()}
	srv.OnAttributeReport(func(_ context.Context, change contract.Change) {
		for _, id := range change.Attributes {
			v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
			e.mu.Lock()
			switch id {
			case lvldef.AttrCurrentLevel:
				if l, ok := v.(uint8); ok {
					e.events = append(e.events, event{"level", uint16(l), time.Since(e.start)})
				}
			case lvldef.AttrRemainingTime:
				if r, ok := v.(uint16); ok {
					e.events = append(e.events, event{"time", r, time.Since(e.start)})
				}
			}
			e.mu.Unlock()
		}
	})
	return e
}

func (e *timedEvents) times() []uint16 {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []uint16
	for _, ev := range e.events {
		if ev.kind == "time" {
			out = append(out, ev.value)
		}
	}
	return out
}

func (e *timedEvents) last(n int) []event {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.events) < n {
		return append([]event(nil), e.events...)
	}
	return append([]event(nil), e.events[len(e.events)-n:]...)
}

// endedAt is the time of the last RemainingTime 0 report.
func (e *timedEvents) endedAt() (time.Duration, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.events) - 1; i >= 0; i-- {
		if ev := e.events[i]; ev.kind == "time" && ev.value == 0 {
			return ev.at, true
		}
	}
	return 0, false
}

// dimmable is the held server of a DimmableLightDevice with
// managedTransitionTimeHandling (LevelControlServerTest.ts
// initializeDimmableLight :1060-1074): OnOff and Lighting over o.
func dimmable(t *testing.T, lvl uint8, o *notifyingOnOff, onLevel *uint8) *levelcontrol.Server {
	t.Helper()
	return heldOn(t, lvldef.FeatureOnOff|lvldef.FeatureLighting, lvl, o, onLevel)
}

func wantInvoke(t *testing.T, srv *levelcontrol.Server, cmd datatype.CommandID, req any) {
	t.Helper()
	if err := invoke(t, srv, cmd, req); err != nil {
		t.Fatal(err)
	}
}

func statusOf(err error) (contract.Status, bool) {
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		return 0, false
	}
	return sce.MatterStatusCode(), true
}

func isNull(t *testing.T, srv *levelcontrol.Server) bool {
	t.Helper()
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrCurrentLevel)
	return v == nil
}

// TestParityMatterJS_LevelControlTransitionTimes ports the timing cases of
// describe "LevelControlServer" (LevelControlServerTest.ts at
// 2fc8945be).
func TestParityMatterJS_LevelControlTransitionTimes(t *testing.T) {
	t.Run("takes the requested time moving up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 1, &notifyingOnOff{on: true}, nil)
			ev := record(srv)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 128, TransitionTime: nullable(u16(40))})
			sleep(5 * time.Second)
			if l := level(t, srv); l != 128 {
				t.Errorf("CurrentLevel %d, want 128", l)
			}
			if at, ok := ev.endedAt(); !ok || at != 4*time.Second {
				t.Errorf("the transition ended after %v (%v), want 4s", at, ok)
			}
		})
	})
	t.Run("takes the OnOffTransitionTime where the command gives no transition time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
				Version:  versiontest.Profile(),
				Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: u8(1), ManageTransitions: true,
				OnOff: &notifyingOnOff{on: true}, OnOffTransitionTime: u16(20),
			}))
			ev := record(srv)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 128, TransitionTime: nullable[uint16](nil)})
			sleep(5 * time.Second)
			if l := level(t, srv); l != 128 {
				t.Errorf("CurrentLevel %d, want 128", l)
			}
			if at, ok := ev.endedAt(); !ok || at != 2*time.Second {
				t.Errorf("the transition ended after %v (%v), want 2s", at, ok)
			}
		})
	})
	t.Run("steps down over the transition time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 200, &notifyingOnOff{on: true}, nil)
			wantInvoke(t, srv, lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 100, TransitionTime: nullable(u16(20))})
			sleep(time.Second)
			if l := level(t, srv); !within(l, 145, 155) {
				t.Errorf("CurrentLevel %d after 1 s, want 145-155", l)
			}
			sleep(1100 * time.Millisecond)
			if l := level(t, srv); l != 100 {
				t.Errorf("CurrentLevel %d after 2.1 s, want 100", l)
			}
		})
	})
	t.Run("steps up with OnOff over the transition time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 100, &notifyingOnOff{on: true}, nil)
			wantInvoke(t, srv, lvldef.CmdStepWithOnOff, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 50, TransitionTime: nullable(u16(20))})
			sleep(time.Second)
			if l := level(t, srv); !within(l, 120, 130) {
				t.Errorf("CurrentLevel %d after 1 s, want 120-130", l)
			}
			sleep(1100 * time.Millisecond)
			if l := level(t, srv); l != 150 {
				t.Errorf("CurrentLevel %d after 2.1 s, want 150", l)
			}
		})
	})
	t.Run("ends a move at its exact time where the time is no multiple of the step interval", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 1, &notifyingOnOff{on: true}, nil)
			// 253 levels at 100 levels per second take 2530 ms.
			wantInvoke(t, srv, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(100))})
			sleep(2529 * time.Millisecond)
			if l := level(t, srv); l >= 254 {
				t.Errorf("CurrentLevel %d after 2529 ms, want below 254", l)
			}
			sleep(time.Millisecond)
			if l := level(t, srv); l != 254 {
				t.Errorf("CurrentLevel %d after 2530 ms, want 254", l)
			}
		})
	})
	t.Run("ends a running transition on a command to the level the state holds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 1, &notifyingOnOff{on: true}, nil)
			ev := record(srv)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 128, TransitionTime: nullable(u16(40))})
			sleep(time.Second)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: level(t, srv), TransitionTime: nullable(u16(40))})
			synctest.Wait()
			if got := ev.times(); !equalU16(got, 40, 0) {
				t.Errorf("RemainingTime reports %v, want [40 0]", got)
			}
		})
	})
	t.Run("reports the end of a transition that a command without transition time replaces", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 1, &notifyingOnOff{on: true}, nil)
			ev := record(srv)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 128, TransitionTime: nullable(u16(40))})
			sleep(time.Second)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(0))})
			synctest.Wait()
			if got := ev.times(); !equalU16(got, 40, 0) {
				t.Errorf("RemainingTime reports %v, want [40 0]", got)
			}
			if last := ev.last(2); len(last) != 2 || last[0] != (event{"level", 200, last[0].at}) || last[1] != (event{"time", 0, last[1].at}) {
				t.Errorf("the last reports %v, want level=200 then time=0", last)
			}
		})
	})
	t.Run("reports the end of a transition that a command shorter than a second replaces", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 1, &notifyingOnOff{on: true}, nil)
			ev := record(srv)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 128, TransitionTime: nullable(u16(40))})
			sleep(time.Second)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(5))})
			sleep(time.Second)
			if got := ev.times(); !equalU16(got, 40, 0) {
				t.Errorf("RemainingTime reports %v, want [40 0]", got)
			}
			if l := level(t, srv); l != 200 {
				t.Errorf("CurrentLevel %d, want 200", l)
			}
		})
	})
}

func equalU16(got []uint16, want ...uint16) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestParityMatterJS_LevelControlStopWhileOff ports "reports the end of a
// transition that MoveToLevelWithOnOff replaces while the device is off" of
// describe "LevelControl stop" (LevelControlServerTest.ts:544-600 at
// 2fc8945be) on transitioningWhileOff (:978-1000): a device that is off at
// level 1 with a MoveToLevel 254 over 30 s that an ExecuteIfOff override
// started. The two Stop cases are in TestExecuteIfOff.
func TestParityMatterJS_LevelControlStopWhileOff(t *testing.T) {
	t.Run("reports the end of a transition that MoveToLevelWithOnOff replaces while the device is off", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := dimmable(t, 1, &notifyingOnOff{}, u8(100))
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
				Level: 254, TransitionTime: nullable(u16(300)),
				OptionsMask: lvldef.OptionsExecuteIfOff, OptionsOverride: lvldef.OptionsExecuteIfOff,
			})
			if remaining(t, srv) == 0 {
				t.Fatal("RemainingTime 0, want a running transition")
			}
			sleep(time.Second)
			ev := record(srv)
			wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(0))})
			synctest.Wait()
			if last := ev.last(2); len(last) != 2 || last[0].kind != "level" || last[0].value != 200 || last[1].kind != "time" || last[1].value != 0 {
				t.Errorf("the last reports %v, want level=200 then time=0", last)
			}
		})
	})
}

// TestParityMatterJS_LevelControlOnOffCouplingEdges ports cases of
// describe "LevelControl coupling of the On/Off cluster"
// (LevelControlServerTest.ts:602-827 at 2fc8945be) on a light at level 10
// (light() :605-637).
func TestParityMatterJS_LevelControlOnOffCouplingEdges(t *testing.T) {
	t.Run("stays off after an Off command during a MoveToLevelWithOnOff transition", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{on: true}
			srv := dimmable(t, 10, o, nil)
			wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(100))})
			sleep(2 * time.Second)
			_ = o.SetOnOff(context.Background(), false)
			sleep(2 * time.Second)
			if o.OnOff() {
				t.Error("OnOff true, want false")
			}
		})
	})
	t.Run("reports a remaining time of zero when an Off command stops a running transition", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{on: true}
			srv := dimmable(t, 10, o, nil)
			ev := record(srv)
			wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(100))})
			sleep(2 * time.Second)
			_ = o.SetOnOff(context.Background(), false)
			synctest.Wait()
			if got := ev.times(); !equalU16(got, 100, 0) {
				t.Errorf("RemainingTime reports %v, want [100 0]", got)
			}
		})
	})
	t.Run("calls a handleOnOffChange override only for OnOff changes that no level command made", func(t *testing.T) {
		// The Go server has no handleOnOffChange to override; its reaction
		// to an OnOff change is visible as OnLevel applied on an On
		// (TestOnOffCouplingOfTheLevel), which runs for the endpoint's own
		// change and not for the switch of a level command.
		o := &notifyingOnOff{}
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version:  versiontest.Profile(),
			Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: u8(10), OnLevel: u8(200), OnOff: o,
		}))
		wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable(u16(0))})
		if l := level(t, srv); l != 100 {
			t.Errorf("CurrentLevel %d after MoveToLevelWithOnOff 100, want 100: no reaction to the command's own On", l)
		}
		wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: nullable(u16(0))})
		if l := level(t, srv); l != 1 || o.OnOff() {
			t.Errorf("CurrentLevel %d OnOff %v, want 1 and off", l, o.OnOff())
		}
		_ = o.SetOnOff(context.Background(), true)
		if l := level(t, srv); l != 200 {
			t.Errorf("CurrentLevel %d after the endpoint's own On, want OnLevel 200: the reaction ran", l)
		}
	})
}

// kitLight is the device kit's dimmable light on a commissioned pair: the
// module's OnOff server (Lighting) and the held LevelControl server with
// transitions, coupled as the kit couples them.
type kitLight struct {
	pair  *fabrictest.Pair
	light *kit.DimmableLight
	ep    datatype.EndpointNumber
}

func newKitLight(t *testing.T, on bool, onTime uint16) *kitLight {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	l, err := kit.NewDimmableLight(context.Background(), kit.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), Name: "Lamp"},
		onoffdef.Declare{Initial: onoffdef.Patch{OnOff: new(on), OnTime: new(onTime)}},
		lvldef.Declare{Initial: lvldef.Patch{CurrentLevel: new(spec.ValueOf(uint8(10)))}, Transitions: true})
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{l}}})
	ep, ok := l.EndpointNumber()
	if !ok {
		t.Fatal("the light has no endpoint number")
	}
	return &kitLight{pair: pair, light: l, ep: ep}
}

func (k *kitLight) invoke(t *testing.T, req spec.RequestPayload) {
	t.Helper()
	if _, err := fabrictest.Invoke(context.Background(), k.pair, k.ep, req); err != nil {
		t.Fatal(err)
	}
}

// TestParityMatterJS_LevelControlCouplingOnTheOnOffServer ports the two
// cases of describe "LevelControl coupling of the On/Off cluster"
// (LevelControlServerTest.ts:772-827 at 2fc8945be) that read the On/Off
// cluster's GlobalSceneControl and OnTime, on the kit's dimmable light.
func TestParityMatterJS_LevelControlCouplingOnTheOnOffServer(t *testing.T) {
	t.Run("sets GlobalSceneControl when MoveToLevelWithOnOff turns the device on", func(t *testing.T) {
		k := newKitLight(t, true, 0)
		k.invoke(t, onoffdef.OffWithEffectRequest{EffectIdentifier: onoffdef.EffectIdentifierDelayedAllOff})
		if st := k.light.OnOff().Get(context.Background()); st.GlobalSceneControl {
			t.Fatalf("GlobalSceneControl %v after OffWithEffect, want false", st.GlobalSceneControl)
		}
		k.invoke(t, lvldef.MoveToLevelWithOnOffRequest{Level: 128, TransitionTime: nullable(u16(0))})
		if st := k.light.OnOff().Get(context.Background()); !st.OnOff || !st.GlobalSceneControl {
			t.Errorf("OnOff %v GlobalSceneControl %v, want both true", st.OnOff, st.GlobalSceneControl)
		}
	})
	t.Run("sets OnTime to 0 when MoveToLevelWithOnOff turns the device off", func(t *testing.T) {
		k := newKitLight(t, true, 600)
		k.invoke(t, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(0))})
		if st := k.light.OnOff().Get(context.Background()); st.OnOff || st.OnTime != 0 {
			t.Errorf("OnOff %v OnTime %d, want off and 0", st.OnOff, st.OnTime)
		}
	})
}

// speaker is the held server of a SpeakerDevice (LevelControlServerTest.ts
// speaker() :832-861 at 2fc8945be): no features, level 10, managed
// transitions, over the endpoint's On/Off cluster o.
func speaker(t *testing.T, o *notifyingOnOff, onLevel *uint8) *levelcontrol.Server {
	t.Helper()
	return heldOn(t, 0, 10, o, onLevel)
}

// TestParityMatterJS_LevelControlWithoutTheOnOffFeature ports cases of
// describe "LevelControl options without the OnOff feature"
// (LevelControlServerTest.ts:829-975 at 2fc8945be).
func TestParityMatterJS_LevelControlWithoutTheOnOffFeature(t *testing.T) {
	t.Run("executes MoveToLevel while the On/Off cluster of the endpoint is on", func(t *testing.T) {
		srv := speaker(t, &notifyingOnOff{on: true}, nil)
		wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable(u16(0))})
		if l := level(t, srv); l != 100 {
			t.Errorf("CurrentLevel %d, want 100", l)
		}
	})
	t.Run("turns the On/Off cluster off with MoveToLevelWithOnOff to the minimum level", func(t *testing.T) {
		o := &notifyingOnOff{on: true}
		srv := speaker(t, o, nil)
		wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 0, TransitionTime: nullable(u16(0))})
		if l := level(t, srv); l != 0 || o.OnOff() {
			t.Errorf("CurrentLevel %d OnOff %v, want 0 and off", l, o.OnOff())
		}
	})
	t.Run("does not apply OnLevel when MoveToLevelWithOnOff turns the On/Off cluster on", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{}
			srv := speaker(t, o, u8(50))
			wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable(u16(100))})
			if l := level(t, srv); l != 10 || !o.OnOff() {
				t.Errorf("CurrentLevel %d OnOff %v, want 10 and on", l, o.OnOff())
			}
		})
	})
	// ExecuteIfOff is honoured without the OO feature: the gate follows the
	// On/Off cluster's presence (LevelControlServer.ts:846-863 at
	// 2fc8945be).
	executeIfOff := lvldef.OptionsBitmap(levelcontrol.OptionExecuteIfOff)
	t.Run("executes MoveToLevel with an ExecuteIfOff override while the On/Off cluster of the endpoint is off", func(t *testing.T) {
		srv := speaker(t, &notifyingOnOff{}, nil)
		wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
			Level: 100, TransitionTime: nullable(u16(0)), OptionsMask: executeIfOff, OptionsOverride: executeIfOff,
		})
		if l := level(t, srv); l != 100 {
			t.Errorf("CurrentLevel %d, want 100", l)
		}
	})
	t.Run("ignores Move, Step and Stop while the On/Off cluster of the endpoint is off", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := speaker(t, &notifyingOnOff{}, nil)
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
				Level: 200, TransitionTime: nullable(u16(0)), OptionsMask: executeIfOff, OptionsOverride: executeIfOff,
			})
			wantInvoke(t, srv, lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 50, TransitionTime: nullable(u16(0))})
			wantInvoke(t, srv, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: spec.NullOf[uint8]()})
			if l := level(t, srv); l != 200 {
				t.Fatalf("CurrentLevel %d after Step and Move while off, want 200", l)
			}
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
				Level: 100, TransitionTime: nullable(u16(100)), OptionsMask: executeIfOff, OptionsOverride: executeIfOff,
			})
			wantInvoke(t, srv, lvldef.CmdStop, lvldef.StopRequest{})
			sleep(11 * time.Second)
			if l := level(t, srv); l != 100 {
				t.Errorf("CurrentLevel %d after the Stop while off, want 100: the Stop was not ignored", l)
			}
		})
	})
}

// feedbackOnOff is an On/Off cluster whose off() leaves OnOff to hardware
// feedback: SetOnOff(false) is counted and OnOff stays true (matter.js
// FeedbackOnOffServer, LevelControlServerTest.ts:785-815 at 2fc8945be).
type feedbackOnOff struct {
	mu   sync.Mutex
	offs int
}

func (*feedbackOnOff) OnOff() bool { return true }

func (f *feedbackOnOff) SetOnOff(_ context.Context, on bool) error {
	if !on {
		f.mu.Lock()
		f.offs++
		f.mu.Unlock()
	}
	return nil
}

func (f *feedbackOnOff) offCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.offs
}

// TestParityMatterJS_LevelControlOffOnce ports "calls an off() override
// that leaves OnOff unchanged once" of describe "LevelControl coupling of
// the On/Off cluster" (LevelControlServerTest.ts:785-815 at 2fc8945be):
// a MoveToLevelWithOnOff to the minimum, applied at once, calls the
// host's SetOnOff(false) once though OnOff stays true
// (LevelControlServer.ts:744-757).
func TestParityMatterJS_LevelControlOffOnce(t *testing.T) {
	t.Run("calls an off() override that leaves OnOff unchanged once", func(t *testing.T) {
		o := &feedbackOnOff{}
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version:  versiontest.Profile(),
			Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: u8(10), ManageTransitions: true, OnOff: o,
		}))
		wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: nullable(u16(0))})
		if n := o.offCalls(); n != 1 {
			t.Errorf("off() called %d times, want 1", n)
		}
		if l := level(t, srv); l != 1 {
			t.Errorf("CurrentLevel %d, want 1", l)
		}
	})
}

// TestParityMatterJS_LevelControlNullCurrentLevel ports null CurrentLevel
// cases of describe "LevelControl step, move and startup"
// (LevelControlServerTest.ts:1096-1484 at 2fc8945be) on dimmableLight()
// (:1099-1116), options {}; the others are in TestStepMoveAndStartup. Only
// the naming case compares the error's text (the local error; an IM status
// response carries the status alone).
func TestParityMatterJS_LevelControlNullCurrentLevel(t *testing.T) {
	both := lvldef.FeatureOnOff | lvldef.FeatureLighting
	null := func(managed bool, o levelcontrol.OnOff, onLevel *uint8) *levelcontrol.Server {
		return mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: both, ManageTransitions: managed, OnOff: o, OnLevel: onLevel}))
	}
	t.Run("answers ${command} with FAILURE naming the null CurrentLevel", func(t *testing.T) {
		for _, cmd := range []struct {
			name string
			id   datatype.CommandID
		}{{"Step", lvldef.CmdStep}, {"StepWithOnOff", lvldef.CmdStepWithOnOff}} {
			srv := null(false, &notifyingOnOff{on: true}, nil)
			err := invoke(t, srv, cmd.id, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 10, TransitionTime: nullable(u16(10))})
			if st, ok := statusOf(err); !ok || st != contract.StatusFailure {
				t.Errorf("%s: %v, want FAILURE", cmd.name, err)
			}
			if err == nil || !strings.Contains(err.Error(), "levelcontrol: "+cmd.name+" starts from CurrentLevel") || !strings.Contains(err.Error(), "which is null") {
				t.Errorf("%s: the error %v does not name the command and the null CurrentLevel", cmd.name, err)
			}
			if !isNull(t, srv) {
				t.Errorf("%s: CurrentLevel not null", cmd.name)
			}
		}
	})
	t.Run("answers ${command} with rate ${rate} with FAILURE while CurrentLevel is null", func(t *testing.T) {
		for _, cmd := range []datatype.CommandID{lvldef.CmdMove, lvldef.CmdMoveWithOnOff} {
			for _, rate := range []*uint8{u8(10), nil} {
				srv := null(false, &notifyingOnOff{on: true}, nil)
				err := invoke(t, srv, cmd, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(rate)})
				if st, ok := statusOf(err); !ok || st != contract.StatusFailure {
					t.Errorf("command 0x%X rate %v: %v, want FAILURE", cmd, rate, err)
				}
				if !isNull(t, srv) {
					t.Errorf("command 0x%X rate %v: CurrentLevel not null", cmd, rate)
				}
			}
		}
	})
	t.Run("rejects rate 0 on ${command} with INVALID_COMMAND before the null CurrentLevel check", func(t *testing.T) {
		for _, cmd := range []datatype.CommandID{lvldef.CmdMove, lvldef.CmdMoveWithOnOff} {
			srv := null(false, &notifyingOnOff{on: true}, nil)
			err := invoke(t, srv, cmd, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(0))})
			if st, ok := statusOf(err); !ok || st != contract.StatusInvalidCommand {
				t.Errorf("command 0x%X: %v, want INVALID_COMMAND", cmd, err)
			}
		}
	})
	t.Run("sets the level at once on MoveToLevelWithOnOff while CurrentLevel is null, also with an OnLevel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{}
			srv := null(true, o, u8(50))
			wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(50))})
			if l := level(t, srv); l != 200 || !o.OnOff() || remaining(t, srv) != 0 {
				t.Errorf("CurrentLevel %d OnOff %v RemainingTime %d, want 200, on, 0", l, o.OnOff(), remaining(t, srv))
			}
		})
	})
	t.Run("sets the level at once on MoveToLevel with OnOffTransitionTime while CurrentLevel is null", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: both, ManageTransitions: true, OnOff: &notifyingOnOff{on: true}, OnOffTransitionTime: u16(50)}))
			wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable[uint16](nil)})
			if l := level(t, srv); l != 100 || remaining(t, srv) != 0 {
				t.Errorf("CurrentLevel %d RemainingTime %d, want 100 and 0", l, remaining(t, srv))
			}
		})
	})
	t.Run("sets the level at once on scene recall with a transition time while CurrentLevel is null", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv := null(true, &notifyingOnOff{on: true}, nil)
			if err := srv.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 100}, 5000); err != nil {
				t.Fatal(err)
			}
			if l := level(t, srv); l != 100 || remaining(t, srv) != 0 {
				t.Errorf("CurrentLevel %d RemainingTime %d, want 100 and 0", l, remaining(t, srv))
			}
		})
	})
	t.Run("turns on and sets the level at once on MoveToLevelWithOnOff while CurrentLevel is null", func(t *testing.T) {
		o := &notifyingOnOff{}
		srv := null(false, o, nil)
		wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable(u16(50))})
		if l := level(t, srv); l != 100 || !o.OnOff() {
			t.Errorf("CurrentLevel %d OnOff %v, want 100 and on", l, o.OnOff())
		}
	})
	t.Run("turns off on MoveToLevelWithOnOff to MinLevel while CurrentLevel is null", func(t *testing.T) {
		o := &notifyingOnOff{on: true}
		srv := null(false, o, nil)
		wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: nullable(u16(50))})
		if l := level(t, srv); l != 1 || o.OnOff() {
			t.Errorf("CurrentLevel %d OnOff %v, want 1 and off", l, o.OnOff())
		}
	})
}

// TestParityMatterJS_LevelControlStartUpCurrentLevel ports describe
// "LevelControl step, move and startup" > "characterization"
// (LevelControlServerTest.ts:1460-1482 at 2fc8945be): StartUpCurrentLevel
// on a DimmableLightDevice, not under an Aggregator.
func TestParityMatterJS_LevelControlStartUpCurrentLevel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		startUp *uint8
		want    uint8
	}{
		{"applies StartUpCurrentLevel 0 as MinLevel", u8(0), 1},
		{"applies an in-range StartUpCurrentLevel unchanged", u8(50), 50},
		{"keeps CurrentLevel when StartUpCurrentLevel is null", nil, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
				Version:  versiontest.Profile(),
				Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: u8(100), StartUpCurrentLevel: tc.startUp,
			}))
			if l := level(t, srv); l != tc.want {
				t.Errorf("CurrentLevel %d, want %d", l, tc.want)
			}
		})
	}
}

// pendingDevice is a host whose level write waits until the test releases
// it — the DeferredTransitions applyUpdates of describe "with an
// asynchronous applyUpdates" (LevelControlServerTest.ts:1288-1347 at
// 2fc8945be); the engine hands each level to the host's MoveToLevel.
type pendingDevice struct {
	*device
	entered chan struct{}
	release chan error
}

func (d *pendingDevice) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	d.entered <- struct{}{}
	if err := <-d.release; err != nil {
		return err
	}
	return d.device.MoveToLevel(ctx, req)
}

// TestParityMatterJS_LevelControlAsynchronousApply ports describe "with an
// asynchronous applyUpdates" (LevelControlServerTest.ts:1288-1376 at
// 2fc8945be): a light at level 50, on, MoveToLevel 100 with a null
// transition time while the host's write of the level is pending.
func TestParityMatterJS_LevelControlAsynchronousApply(t *testing.T) {
	run := func(t *testing.T, refusal error) (*pendingDevice, *levelcontrol.Server, error) {
		t.Helper()
		d := &pendingDevice{device: newDevice(50, true), entered: make(chan struct{}), release: make(chan error)}
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(),
			Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: d.device},
		}))
		done := make(chan error, 1)
		go func() {
			done <- invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable[uint16](nil)})
		}()
		<-d.entered
		select {
		case err := <-done:
			t.Fatalf("the command settled (%v) while the host's write was pending", err)
		case <-time.After(50 * time.Millisecond):
		}
		d.release <- refusal
		return d, srv, <-done
	}
	t.Run("completes a command only after applyUpdates resolves", func(t *testing.T) {
		_, srv, err := run(t, nil)
		if err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 100 {
			t.Errorf("CurrentLevel %d, want 100", l)
		}
	})
	t.Run("fails a command with the error of a rejecting applyUpdates", func(t *testing.T) {
		refused := errors.New("hardware refused the level")
		_, srv, err := run(t, refused)
		if !errors.Is(err, refused) {
			t.Errorf("the command answered %v, want the host's error", err)
		}
		if l := level(t, srv); l != 50 {
			t.Errorf("CurrentLevel %d, want 50", l)
		}
	})
}
