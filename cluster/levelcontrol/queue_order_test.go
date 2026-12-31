// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// slowSink is a device that takes its time over the next switch to hold.
type slowSink struct {
	mu      sync.Mutex
	hold    *bool
	release chan struct{}
	told    []bool
}

func (s *slowSink) SetOnOff(_ context.Context, on bool) error {
	s.mu.Lock()
	s.told = append(s.told, on)
	wait := s.hold != nil && *s.hold == on
	if wait {
		s.hold = nil
	}
	s.mu.Unlock()
	if wait {
		<-s.release
	}
	return nil
}

func (s *slowSink) holdNext(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold, s.release, s.told = &on, make(chan struct{}), nil
}

// takeTold is what the device was told since the last call.
func (s *slowSink) takeTold() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	told := s.told
	s.told = nil
	return told
}

// commandPort is the OnOff server as the level commands switch it, as the
// device kit's port does.
type commandPort struct{ *onoff.Server }

func (p commandPort) SetOnOff(ctx context.Context, on bool) error {
	cmd := onoffdef.CmdOff
	if on {
		cmd = onoffdef.CmdOn
	}
	_, err := p.MatterInvoke(ctx, cmd, nil)
	return err
}

func (p commandPort) FollowOnOff(stored func(onoffseam.Switched) (tell func(ctx context.Context))) bool {
	return onoffseam.Follow(p.Server, stored)
}

// scenedLight is a dimmable light with ScenesManagement whose device is slow.
type scenedLight struct {
	t     *testing.T
	ctx   context.Context //nolint:containedctx // the fabric's session
	sink  *slowSink
	onOff *onoff.Server
	level *levelcontrol.Server
}

func newScenedLight(t *testing.T, onLevel *uint8) *scenedLight {
	t.Helper()
	l := &scenedLight{t: t, sink: &slowSink{}, ctx: contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})}
	var err error
	if l.onOff, err = onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: l.sink, Bridged: true}); err != nil {
		t.Fatal(err)
	}
	if l.level, err = levelcontrol.New(levelcontrol.HeldConfig{
		Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
		CurrentLevel: new(uint8(100)), OnLevel: onLevel, OnOff: commandPort{l.onOff}, ManageTransitions: true, Bridged: true,
	}); err != nil {
		t.Fatal(err)
	}
	state, err := core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	scenes, err := core.NewScenesManagement(core.ScenesConfig{
		Version: versiontest.Profile(), State: state,
		Siblings: func() []contract.ClusterServer { return []contract.ClusterServer{l.onOff, l.level} },
	})
	if err != nil {
		t.Fatal(err)
	}
	l.onOff.SetScenes(scenes)
	l.level.SetScenes(scenes)
	return l
}

func (l *scenedLight) invoke(srv contract.ClusterServer, cmd datatype.CommandID, fields any) {
	l.t.Helper()
	if _, err := srv.MatterInvoke(l.ctx, cmd, fields); err != nil {
		l.t.Errorf("command 0x%02X of 0x%04X: %v", cmd, uint32(srv.MatterDescribe().ID), err)
	}
}

// start runs a command on its own goroutine until it answered or waits.
func (l *scenedLight) start(srv contract.ClusterServer, cmd datatype.CommandID, fields any) (answered <-chan struct{}) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.invoke(srv, cmd, fields)
	}()
	synctest.Wait()
	return done
}

func (l *scenedLight) answered(what string, done <-chan struct{}) {
	l.t.Helper()
	synctest.Wait()
	select {
	case <-done:
	default:
		l.t.Fatalf("%s has not answered", what)
	}
}

func (l *scenedLight) want(on bool, level uint8) {
	l.t.Helper()
	got, _ := l.level.MatterRead(l.ctx, lvldef.AttrCurrentLevel)
	if l.onOff.OnOff() != on || got != level {
		l.t.Errorf("OnOff %v at %v, want %v at %d", l.onOff.OnOff(), got, on, level)
	}
}

// storeGlobalScene leaves the light off with its global scene stored: on at
// 100.
func (l *scenedLight) storeGlobalScene() {
	l.t.Helper()
	l.invoke(l.onOff, onoffdef.CmdOn, nil)
	l.invoke(l.onOff, onoffdef.CmdOffWithEffect, onoffdef.OffWithEffectRequest{})
}

// TestRecallBesideALevelCommand: an OnWithRecallGlobalScene whose device is
// still being switched on, and a level command that switches it on as well,
// both answer, and so do the commands after them.
func TestRecallBesideALevelCommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newScenedLight(t, nil)
		l.storeGlobalScene()
		l.sink.holdNext(true)
		recall := l.start(l.onOff, onoffdef.CmdOnWithRecallGlobalScene, nil)
		level := l.start(l.level, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 50})
		close(l.sink.release)
		l.answered("OnWithRecallGlobalScene", recall)
		l.answered("MoveToLevelWithOnOff", level)
		if !l.onOff.OnOff() {
			t.Error("both commands switch on, and the light is off")
		}
		l.invoke(l.onOff, onoffdef.CmdOff, nil)
		if err := errors.Join(l.onOff.MatterClose(t.Context()), l.level.MatterClose(t.Context())); err != nil {
			t.Error(err)
		}
	})
}

// TestRecallBesideTheLastStep: a transition that arrives at the minimum level
// switches the light off from inside its last step, while an
// OnWithRecallGlobalScene is under way. Both end, and the light is on at the
// scene's level.
func TestRecallBesideTheLastStep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newScenedLight(t, nil)
		// The global scene of a light that is off, so its recall switches the
		// light off first.
		l.invoke(l.onOff, onoffdef.CmdOn, nil)
		l.invoke(l.onOff, onoffdef.CmdOff, nil)
		l.invoke(l.onOff, onoffdef.CmdOffWithEffect, onoffdef.OffWithEffectRequest{})
		l.onOff.Set(t.Context(), true)
		l.invoke(l.level, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.ValueOf[uint16](10)})
		l.sink.holdNext(false)
		recall := l.start(l.onOff, onoffdef.CmdOnWithRecallGlobalScene, nil)
		time.Sleep(2 * time.Second) // the last step waits for the OnOff server
		close(l.sink.release)
		l.answered("OnWithRecallGlobalScene", recall)
		l.want(true, 100)
		if told := l.sink.takeTold(); len(told) == 0 || !told[len(told)-1] {
			t.Errorf("the device was told %v, last to be on is wanted", told)
		}
	})
}

// TestLaterOffStands: an Off that arrives while the scene is being recalled is
// the later command: the light stays off.
func TestLaterOffStands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newScenedLight(t, nil)
		l.storeGlobalScene()
		l.sink.holdNext(true)
		recall := l.start(l.onOff, onoffdef.CmdOnWithRecallGlobalScene, nil)
		off := l.start(l.onOff, onoffdef.CmdOff, nil)
		close(l.sink.release)
		l.answered("OnWithRecallGlobalScene", recall)
		l.answered("Off", off)
		if got := l.sink.takeTold(); !slices.Equal(got, []bool{true, false}) {
			t.Errorf("the device was told %v", got)
		}
		l.want(false, 100)
	})
}

// TestSecondRecallWaitsForTheFirst: a second OnWithRecallGlobalScene finds what
// the first left, GlobalSceneControl true, and does nothing.
func TestSecondRecallWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newScenedLight(t, nil)
		l.storeGlobalScene()
		l.sink.holdNext(true)
		first := l.start(l.onOff, onoffdef.CmdOnWithRecallGlobalScene, nil)
		second := l.start(l.onOff, onoffdef.CmdOnWithRecallGlobalScene, nil)
		close(l.sink.release)
		l.answered("the first OnWithRecallGlobalScene", first)
		l.answered("the second OnWithRecallGlobalScene", second)
		if got := l.sink.takeTold(); !slices.Equal(got, []bool{true}) {
			t.Errorf("the device was told %v", got)
		}
		l.want(true, 100)
	})
}

// TestRecallThenOnLevel: the change to on takes effect after the recall, as it
// does in matter.js, whose level server hears of it once the command's
// transaction is committed (LevelControlServer.ts:275-285, :786-797 at
// 2fc8945be): an OnLevel is applied last.
func TestRecallThenOnLevel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newScenedLight(t, new(uint8(30)))
		l.invoke(l.onOff, onoffdef.CmdOn, nil)
		l.invoke(l.level, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100})
		l.invoke(l.onOff, onoffdef.CmdOffWithEffect, onoffdef.OffWithEffectRequest{})
		l.sink.takeTold()
		var origins []contract.Origin
		l.onOff.OnAttributeChange(func(_ context.Context, c contract.Change) { origins = append(origins, c.Origin) })
		l.invoke(l.onOff, onoffdef.CmdOnWithRecallGlobalScene, nil)
		l.want(true, 30)
		if told := l.sink.takeTold(); !slices.Equal(told, []bool{true}) || len(origins) != 1 {
			t.Errorf("the device was told %v, the change %d times; want one On, one change", told, len(origins))
		}
	})
}

// TestCloseDoesNotOutwaitTheHost: MatterClose, a command and a write behind a
// call of the host that does not return give up when their context ends. What
// the close was to stop stops when the call does return.
func TestCloseDoesNotOutwaitTheHost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newScenedLight(t, nil)
		l.invoke(l.onOff, onoffdef.CmdOn, nil)
		l.invoke(l.level, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.ValueOf[uint16](10)})
		l.sink.holdNext(false)
		time.Sleep(2 * time.Second) // the last step is in the host's call
		for name, wait := range map[string]func(ctx context.Context) error{
			"OnOff's MatterClose":        l.onOff.MatterClose,
			"LevelControl's MatterClose": l.level.MatterClose,
			"an On": func(ctx context.Context) error {
				_, err := l.onOff.MatterInvoke(ctx, onoffdef.CmdOn, nil)
				return err
			},
			"a write": func(ctx context.Context) error {
				_, err := l.onOff.MatterWrite(ctx, onoffdef.AttrOnTime, uint16(5))
				return err
			},
			"an OnWithRecallGlobalScene": func(ctx context.Context) error {
				_, err := l.onOff.MatterInvoke(ctx, onoffdef.CmdOnWithRecallGlobalScene, nil)
				return err
			},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if err := wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s behind the host's call: %v", name, err)
			}
			cancel()
		}
		close(l.sink.release)
		synctest.Wait()
		if err := errors.Join(l.onOff.MatterClose(t.Context()), l.level.MatterClose(t.Context())); err != nil {
			t.Error(err)
		}
		l.want(false, 1)
	})
}
