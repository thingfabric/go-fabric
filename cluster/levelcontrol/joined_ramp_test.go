// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	kit "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// joinedDimmer is a dimmer that ramps by itself and has a power switch; it
// notes every call the host gets.
type joinedDimmer struct {
	mu     sync.Mutex
	calls  []string
	level  uint8
	echo   bool // the device reports a ramp at once, from inside it
	refuse error
	notify []func(ctx context.Context)
	// during runs inside the host's call, SetOnOff and Ramp.
	during func(ctx context.Context) error
}

func (d *joinedDimmer) note(format string, args ...any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, fmt.Sprintf(format, args...))
	return d.refuse
}

func (d *joinedDimmer) SetOnOff(ctx context.Context, on bool) error {
	return errors.Join(d.note("SetOnOff %v", on), d.inside(ctx))
}

func (d *joinedDimmer) inside(ctx context.Context) error {
	if d.during == nil {
		return nil
	}
	return d.during(ctx)
}

func (d *joinedDimmer) Stop(context.Context) error { return d.note("Stop") }

func (d *joinedDimmer) Level(context.Context) (uint8, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.level, true
}

func (d *joinedDimmer) Ramp(ctx context.Context, level uint8, over time.Duration, withOnOff bool) error {
	if err := errors.Join(d.note("Ramp %d %v %v", level, over, withOnOff), d.inside(ctx)); err != nil {
		return err
	}
	if d.echo {
		d.arrive(ctx, level)
	}
	return nil
}

func (d *joinedDimmer) arrive(ctx context.Context, level uint8) {
	d.mu.Lock()
	d.level = level
	tell := slices.Clone(d.notify)
	d.mu.Unlock()
	for _, cb := range tell {
		cb(ctx)
	}
}

func (d *joinedDimmer) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.notify = append(d.notify, cb)
	return func() {}
}

// take returns the calls since the last take.
func (d *joinedDimmer) take() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.calls
	d.calls = nil
	return out
}

type joinedLight struct {
	*kit.DimmableLight
	dev *joinedDimmer
	// told are the clusters whose change the listeners heard.
	told []string
}

func newJoinedLight(t *testing.T, dev *joinedDimmer, on bool) *joinedLight {
	t.Helper()
	d, err := kit.NewDimmableLight(context.Background(), kit.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("dimmer")},
		onoffdef.Declare{Sink: dev, Initial: onoffdef.Patch{OnOff: &on}},
		lvldef.Declare{Ramp: dev})
	if err != nil {
		t.Fatal(err)
	}
	l := &joinedLight{DimmableLight: d, dev: dev}
	for id, name := range map[datatype.ClusterID]string{onoffdef.ClusterID: "OnOff", lvldef.ClusterID: "Level"} {
		l.server(t, id).(contract.AttributeChangeNotifier).OnAttributeChange(func(_ context.Context, c contract.Change) {
			if slices.Contains(c.Attributes, 0) {
				l.told = append(l.told, name)
			}
		})
	}
	return l
}

func (l *joinedLight) server(t *testing.T, id datatype.ClusterID) contract.ClusterServer {
	t.Helper()
	for _, srv := range l.Spec().Source.MatterClusterServers() {
		if srv.MatterDescribe().ID == id {
			return srv
		}
	}
	t.Fatalf("no server of cluster 0x%04X", uint32(id))
	return nil
}

func (l *joinedLight) invoke(t *testing.T, cluster datatype.ClusterID, cmd datatype.CommandID, req any) error {
	t.Helper()
	_, err := l.server(t, cluster).MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, req)
	return err
}

// TestLevelWithOnOffIsOneCall: a "with On/Off" command on a device that ramps
// by itself reaches the host as the one Ramp, which also switches the device;
// the OnOff server's Sink is not called, and OnOff follows — on at once, off
// when the ramp has arrived. The commands without On/Off switch nothing.
func TestLevelWithOnOffIsOneCall(t *testing.T) {
	t.Parallel()
	const up, down = lvldef.MoveModeUp, lvldef.MoveModeDown
	tenths := spec.ValueOf[uint16]
	for name, tc := range map[string]struct {
		on    bool
		level uint8
		cmd   datatype.CommandID
		req   any
		want  []string
		onNow bool // OnOff when the command returned
		onEnd bool // and a minute later
	}{
		"MoveToLevel, off to 200":     {false, 1, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200, TransitionTime: tenths(20)}, []string{"Ramp 200 2s true"}, true, true},
		"MoveToLevel, its level":      {false, 200, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200}, []string{"Ramp 200 0s true"}, true, true},
		"MoveToLevel, on already":     {true, 50, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200}, []string{"Ramp 200 0s true"}, true, true},
		"MoveToLevel, on, its level":  {true, 200, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200}, nil, true, true},
		"MoveToLevel, to off":         {true, 200, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0, TransitionTime: tenths(20)}, []string{"Ramp 1 2s true"}, true, false},
		"MoveToLevel, off at once":    {true, 200, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0}, []string{"Ramp 1 0s true"}, false, false},
		"MoveToLevel, off at the min": {true, 1, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0, TransitionTime: tenths(20)}, []string{"Ramp 1 0s true"}, false, false},
		"Move up":                     {false, 54, lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: up, Rate: spec.ValueOf(uint8(100))}, []string{"Ramp 254 2s true"}, true, true},
		"Move down":                   {true, 201, lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: down, Rate: spec.ValueOf(uint8(100))}, []string{"Ramp 1 2s true"}, true, false},
		"Step up":                     {false, 50, lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeUp, StepSize: 20, TransitionTime: tenths(10)}, []string{"Ramp 70 1s true"}, true, true},
		"Step down to off":            {true, 10, lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeDown, StepSize: 20}, []string{"Ramp 1 0s true"}, false, false},
		"MoveToLevel, execute if off": {false, 1, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, OptionsMask: 1, OptionsOverride: 1}, []string{"Ramp 200 0s false"}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dev := &joinedDimmer{level: tc.level}
				l := newJoinedLight(t, dev, tc.on)
				if err := l.invoke(t, lvldef.ClusterID, tc.cmd, tc.req); err != nil {
					t.Fatal(err)
				}
				if got := l.OnOff().Get(t.Context()).OnOff; got != tc.onNow {
					t.Errorf("OnOff %v after the command, want %v", got, tc.onNow)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				if got := l.OnOff().Get(t.Context()).OnOff; got != tc.onEnd {
					t.Errorf("OnOff %v at the end, want %v", got, tc.onEnd)
				}
				if got := dev.take(); !slices.Equal(got, tc.want) {
					t.Errorf("the host got %q, want %q", got, tc.want)
				}
			})
		})
	}
}

// TestLevelWithOnOffRunsTheOnOffLogic: the switch a ramp makes is the On/Off
// cluster's On and Off all the same — GlobalSceneControl, OnTime and
// OffWaitTime follow —, and a timer it starts reaches the Sink again.
func TestLevelWithOnOffRunsTheOnOffLogic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := &joinedDimmer{level: 1, echo: true}
		l := newJoinedLight(t, dev, false)
		if err := l.OnOff().Set(t.Context(), onoffdef.Patch{GlobalSceneControl: new(false), OffWaitTime: new(uint16(30))}); err != nil {
			t.Fatal(err)
		}
		if err := l.invoke(t, lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200}); err != nil {
			t.Fatal(err)
		}
		if st := l.OnOff().Get(t.Context()); !st.OnOff || !st.GlobalSceneControl || st.OffWaitTime != 0 {
			t.Errorf("switched on: %+v, want GlobalSceneControl true and OffWaitTime 0", st)
		}
		if !slices.Equal(l.told, []string{"OnOff", "Level"}) {
			t.Errorf("the listeners heard %q, want OnOff before the level", l.told)
		}
		dev.take()
		if err := l.invoke(t, onoffdef.ClusterID, onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: 20}); err != nil {
			t.Fatal(err)
		}
		if got := dev.take(); !slices.Equal(got, []string{"SetOnOff true"}) {
			t.Errorf("OnWithTimedOff: the host got %q", got)
		}
		if err := l.invoke(t, lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0}); err != nil {
			t.Fatal(err)
		}
		if st := l.OnOff().Get(t.Context()); st.OnOff || st.OnTime != 0 {
			t.Errorf("switched off: %+v, want OnTime 0", st)
		}
		if want := []string{"OnOff", "Level", "Level", "OnOff"}; !slices.Equal(l.told, want) {
			t.Errorf("the listeners heard %q, want %q: the level that switches off is told first", l.told, want)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := dev.take(); !slices.Equal(got, []string{"Ramp 1 0s true"}) {
			t.Errorf("to off: the host got %q", got)
		}
	})
}

// TestLevelWithOnOffRefused: a ramp the device refuses changes neither
// cluster and is the command's error.
func TestLevelWithOnOffRefused(t *testing.T) {
	t.Parallel()
	refused := errors.New("no answer")
	dev := &joinedDimmer{level: 1, refuse: refused}
	l := newJoinedLight(t, dev, false)
	err := l.invoke(t, lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200})
	if !errors.Is(err, refused) {
		t.Errorf("the command answered %v, want the device's refusal", err)
	}
	if l.OnOff().Get(t.Context()).OnOff || len(l.told) != 0 {
		t.Errorf("a refused ramp switched OnOff on, told %q", l.told)
	}
	if got := dev.take(); !slices.Equal(got, []string{"Ramp 200 0s true"}) {
		t.Errorf("the host got %q", got)
	}
}

// TestCommandFromInsideTheHostsCall: a command to the OnOff server from inside
// the host's call that switches the device — the Sink's, or the ramp in its
// place — is refused, as it would wait for the command it runs in. Outside
// one, and under the same context once the call returned, it runs.
func TestCommandFromInsideTheHostsCall(t *testing.T) {
	t.Parallel()
	dev := &joinedDimmer{level: 1}
	l := newJoinedLight(t, dev, false)
	var kept context.Context
	var sent error
	dev.during = func(ctx context.Context) error {
		kept, dev.during = ctx, nil
		_, sent = l.server(t, onoffdef.ClusterID).MatterInvoke(ctx, onoffdef.CmdOff, nil)
		return nil
	}
	if err := l.invoke(t, lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(sent, onoff.ErrInCommand) {
		t.Errorf("a command from inside Ramp: %v, want ErrInCommand", sent)
	}
	if got := dev.take(); !slices.Equal(got, []string{"Ramp 200 0s true"}) || !l.OnOff().Get(t.Context()).OnOff {
		t.Errorf("the host got %q, OnOff %v", got, l.OnOff().Get(t.Context()).OnOff)
	}
	if _, err := l.server(t, onoffdef.ClusterID).MatterInvoke(kept, onoffdef.CmdOff, nil); err != nil {
		t.Errorf("a command under the context of a call that returned: %v", err)
	}
}

// TestSceneRecallSwitchesOnAtItsLevel: a scene that switches a device on at a
// level, at once, is the one Ramp as well, through RecallScene and through
// OnWithRecallGlobalScene. A device that is on, and a recall over time, whose
// OnOff follows at its end, keep a call for each cluster.
func TestSceneRecallSwitchesOnAtItsLevel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := &joinedDimmer{level: 200, echo: true}
		l := newJoinedLight(t, dev, true)
		servers := l.Spec().Source.MatterClusterServers()
		state, err := core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		scenes, err := core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile(), State: state, Siblings: func() []contract.ClusterServer { return servers }})
		if err != nil {
			t.Fatal(err)
		}
		for _, srv := range servers {
			if s, ok := srv.(onoff.ScenesSetter); ok {
				s.SetScenes(scenes)
			}
		}
		ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
		call := func(srv contract.ClusterServer, cmd datatype.CommandID, req any) {
			t.Helper()
			if _, err := srv.MatterInvoke(ctx, cmd, req); err != nil {
				t.Fatal(err)
			}
		}
		lights := l.server(t, onoffdef.ClusterID)
		off := func() {
			t.Helper()
			call(lights, onoffdef.CmdOff, nil)
			dev.arrive(ctx, 30)
			dev.take()
		}
		expect := func(what string, want ...string) {
			t.Helper()
			if got := dev.take(); !slices.Equal(got, want) {
				t.Errorf("%s: the host got %q, want %q", what, got, want)
			}
			if !l.OnOff().Get(t.Context()).OnOff {
				t.Errorf("%s: OnOff is off", what)
			}
		}
		recall := func(over uint32) {
			t.Helper()
			call(scenes, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: 1, TransitionTime: new(spec.ValueOf(over))})
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		call(scenes, scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 1})

		off()
		recall(0)
		expect("off, at once", "Ramp 200 0s true")
		dev.arrive(ctx, 30)
		recall(0)
		expect("on, at once", "Ramp 200 0s false")
		off()
		recall(2000)
		expect("off, over 2 s", "Ramp 200 2s false", "SetOnOff true")

		call(lights, onoffdef.CmdOffWithEffect, onoffdef.OffWithEffectRequest{}) // stores the global scene
		dev.arrive(ctx, 30)
		dev.take()
		call(lights, onoffdef.CmdOnWithRecallGlobalScene, nil)
		expect("the global scene", "Ramp 200 0s true")

		// A command from inside the ramp, the recall's own mark on its context.
		call(lights, onoffdef.CmdOffWithEffect, onoffdef.OffWithEffectRequest{})
		dev.arrive(ctx, 30)
		dev.take()
		var sent error
		dev.during = func(ctx context.Context) error {
			dev.during = nil
			_, sent = lights.MatterInvoke(ctx, onoffdef.CmdOff, nil)
			return nil
		}
		call(lights, onoffdef.CmdOnWithRecallGlobalScene, nil)
		expect("the global scene, a command inside", "Ramp 200 0s true")
		if !errors.Is(sent, onoff.ErrInCommand) {
			t.Errorf("a command from inside the recall's Ramp: %v, want ErrInCommand", sent)
		}

		off()
		dev.refuse = errors.New("no answer")
		recall(0)
		if got := dev.take(); !slices.Equal(got, []string{"Ramp 200 0s true"}) || l.OnOff().Get(t.Context()).OnOff {
			t.Errorf("refused: the host got %q, OnOff %v; want the one call and off", got, l.OnOff().Get(t.Context()).OnOff)
		}
	})
}

// TestReplacedRampKeepsTheDeviceOn: what replaces a ramp to the minimum — a
// Stop, or a ramp elsewhere — takes the switch-off with it, however long the
// first one would have taken.
func TestReplacedRampKeepsTheDeviceOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cmd  datatype.CommandID
		req  any
		want string
	}{
		"a Stop":              {lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{}, "Stop"},
		"a ramp":              {lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 90}, "Ramp 90 0s false"},
		"a ramp, with On/Off": {lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 90}, "Ramp 90 0s true"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dev := &joinedDimmer{level: 200}
				l := newJoinedLight(t, dev, true)
				if err := l.invoke(t, lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0, TransitionTime: spec.ValueOf(uint16(100))}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				if err := l.invoke(t, lvldef.ClusterID, tc.cmd, tc.req); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				if got := dev.take(); !l.OnOff().Get(t.Context()).OnOff || !slices.Equal(got, []string{"Ramp 1 10s true", tc.want}) {
					t.Errorf("OnOff %v, the host got %q; want it on", l.OnOff().Get(t.Context()).OnOff, got)
				}
			})
		})
	}
}

// TestJoinedOffFollowsTheReport: the OnOff of a ramp to off follows the level
// the device reports, before the ramp is due to end.
func TestJoinedOffFollowsTheReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := &joinedDimmer{level: 200}
		l := newJoinedLight(t, dev, true)
		if err := l.invoke(t, lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0, TransitionTime: spec.ValueOf(uint16(100))}); err != nil {
			t.Fatal(err)
		}
		dev.arrive(t.Context(), 50)
		if !l.OnOff().Get(t.Context()).OnOff {
			t.Error("off at 50")
		}
		dev.arrive(nil, 0) //nolint:staticcheck // a host that hands no context
		if l.OnOff().Get(t.Context()).OnOff {
			t.Error("on at the minimum the device reported")
		}
		if got := dev.take(); !slices.Equal(got, []string{"Ramp 1 10s true"}) {
			t.Errorf("the host got %q", got)
		}
	})
}
