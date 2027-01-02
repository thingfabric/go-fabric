// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	kit "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// errAway is the refusal of a lampPorts call that carries no status.
var errAway = errors.New("the hub is away")

// lampPorts are the host's ports of a light whose servers hold its state: every
// call is noted, and refuse says by its note what it answers; during runs inside a
// call that is taken.
type lampPorts struct {
	mu     sync.Mutex
	calls  []string
	refuse map[string]error
	during func(ctx context.Context, call string)
}

func (p *lampPorts) call(ctx context.Context, format string, args ...any) error {
	note := fmt.Sprintf(format, args...)
	p.mu.Lock()
	p.calls = append(p.calls, note)
	err, during := p.refuse[note], p.during
	p.mu.Unlock()
	if err == nil && during != nil {
		during(ctx, note)
		p.mu.Lock()
		err = p.refuse[note] // during may have set what this call answers
		p.mu.Unlock()
	}
	return err
}

func (p *lampPorts) SetOnOff(ctx context.Context, on bool) error { return p.call(ctx, "on %t", on) }

func (p *lampPorts) SetCurrentLevel(ctx context.Context, level uint8) error {
	return p.call(ctx, "level %d", level)
}

func (p *lampPorts) SetColor(ctx context.Context, _ ccdef.Color) error { return p.call(ctx, "colour") }

// take returns the calls since the last one.
func (p *lampPorts) take() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	calls := p.calls
	p.calls = nil
	return calls
}

// answer sets what the calls answer from now on; nil takes everything.
func (p *lampPorts) answer(refuse map[string]error) {
	p.mu.Lock()
	p.refuse = refuse
	p.mu.Unlock()
}

// lampOptions is the light a writtenLamp starts as.
type lampOptions struct {
	on, managed bool
	level       uint8
	// foreign: the On/Off cluster is a host's own server, not the module's.
	foreign bool
}

// writtenLamp is the three clusters of a light that hold their state and ask a
// host's ports, coupled.
type writtenLamp struct {
	ports  *lampPorts
	onOff  *onoff.Server
	colour *light.ColorControlServer
	level  *levelcontrol.Server
	scenes *scenesPort
	clock  *clocktest.Fake
	mu     sync.Mutex
	told   []string
	wired  []string
}

// foreignOnOff hides from the level server that its On/Off cluster is the module's,
// and hands it no value of the switch's context.
type foreignOnOff struct{ srv *onoff.Server }

func (f foreignOnOff) OnOff() bool { return f.srv.OnOff() }

func (f foreignOnOff) SetOnOff(_ context.Context, on bool) error { //nolint:contextcheck // a server that drops it is the case
	return f.srv.Switch(context.Background(), on)
}

func newWrittenLamp(t *testing.T, o lampOptions) *writtenLamp {
	t.Helper()
	l := &writtenLamp{ports: &lampPorts{}, scenes: &scenesPort{}, clock: clocktest.New(time.Unix(1000, 0))}
	version := versiontest.Profile()
	l.onOff = mustServer(onoff.New(onoff.Config{
		Version: version, Features: onoffdef.FeatureLighting, Sink: l.ports, Bridged: true, TimeSource: l.clock,
		Initial: onoffdef.Patch{OnOff: new(o.on), GlobalSceneControl: new(false), OnTime: new(uint16(70)), OffWaitTime: new(uint16(30))},
	}))
	l.colour = mustServer(light.New(light.Config{
		Version: version, MinMireds: 153, MaxMireds: 500, InitialMireds: 250, Features: ccdef.FeatureColorTemperature, Clock: l.clock,
	}))
	l.colour.SetColorWriter(l.ports)
	var coupled levelcontrol.OnOff = onOffBeside{l.onOff}
	if o.foreign {
		coupled = foreignOnOff{l.onOff}
	}
	l.level = mustServer(levelcontrol.New(levelcontrol.HeldConfig{
		Version: version, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: new(o.level), LevelWriter: l.ports,
		OnOff: coupled, ColorTemperature: l.colour, ManageTransitions: o.managed, Clock: l.clock,
	}))
	l.onOff.SetScenes(l.scenes)
	l.level.SetScenes(l.scenes)
	l.onOff.OnAttributeChange(l.note("OnOff"))
	l.colour.OnAttributeChange(l.note("ColorControl"))
	l.level.OnAttributeChange(l.note("LevelControl"))
	l.level.OnAttributeReport(func(_ context.Context, c contract.Change) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, id := range c.Attributes {
			l.wired = append(l.wired, fmt.Sprintf("%#x", uint32(id)))
		}
	})
	return l
}

func (l *writtenLamp) note(cluster string) func(context.Context, contract.Change) {
	return func(_ context.Context, c contract.Change) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, v := range c.Values {
			l.told = append(l.told, fmt.Sprintf("%s %#x %v->%v %v", cluster, uint32(v.ID), v.Old, v.New, c.Origin))
		}
	}
}

// taken returns what the change listeners were told since the last call.
func (l *writtenLamp) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	told := l.told
	l.told = nil
	return told
}

// state is every attribute of the three servers a command may move.
func (l *writtenLamp) state() map[string]any {
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	out := map[string]any{}
	for _, a := range []struct {
		srv contract.ClusterServer
		ids []datatype.AttributeID
	}{
		{l.onOff, []datatype.AttributeID{onoffdef.AttrOnOff, onoffdef.AttrGlobalSceneControl, onoffdef.AttrOnTime, onoffdef.AttrOffWaitTime}},
		{l.level, []datatype.AttributeID{lvldef.AttrCurrentLevel, lvldef.AttrRemainingTime}},
		{l.colour, []datatype.AttributeID{ccdef.AttrColorTemperatureMireds}},
	} {
		for _, id := range a.ids {
			v, _ := a.srv.MatterRead(ctx, id)
			out[fmt.Sprintf("%#x/%#x", uint32(a.srv.MatterDescribe().ID), uint32(id))] = v
		}
	}
	return out
}

const alsoOffAndColour = lvldef.OptionsExecuteIfOff | lvldef.OptionsCoupleColorTempToLevel

func moveWithOnOff(level uint8, tenths uint16) lvldef.MoveToLevelWithOnOffRequest {
	return lvldef.MoveToLevelWithOnOffRequest{Level: level, TransitionTime: spec.ValueOf(tenths), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour}
}

func (l *writtenLamp) wantCalls(t *testing.T, want ...string) {
	t.Helper()
	if got := l.ports.take(); !slices.Equal(got, want) {
		t.Errorf("the host was asked %q, want %q", got, want)
	}
}

// commandsToALevel are the commands that change the level 100 at once, each
// with the level it asks for.
func commandsToALevel() map[string]struct {
	cmd    datatype.CommandID
	fields any
	level  uint8
} {
	return map[string]struct {
		cmd    datatype.CommandID
		fields any
		level  uint8
	}{
		"MoveToLevel": {lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 50, TransitionTime: spec.ValueOf(uint16(0)), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour}, 50},
		"Step": {lvldef.CmdStep, lvldef.StepRequest{
			StepMode: lvldef.StepModeDown, StepSize: 30, TransitionTime: spec.ValueOf(uint16(0)), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour,
		}, 70},
		"Move":                 {lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8](), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour}, 254},
		"MoveToLevelWithOnOff": {lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0), 50},
		"StepWithOnOff": {lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{
			StepMode: lvldef.StepModeUp, StepSize: 30, TransitionTime: spec.NullOf[uint16](), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour,
		}, 130},
		"MoveWithOnOff": {lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8](), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour}, 254},
	}
}

// TestARefusedLevelChangesNothing: a level the writer refuses answers its error,
// with its status, and leaves the level, the switch, the colour temperature that
// follows the level, and the scene as they were; nobody is told anything. The same
// command is handed over again once the writer takes it, the level ahead of the
// colour. It holds on a light that is on, whoever steps.
func TestARefusedLevelChangesNothing(t *testing.T) {
	t.Parallel()
	busy := contract.StatusError{Status: contract.StatusBusy}
	for name, c := range commandsToALevel() {
		for _, managed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, managed %t", name, managed), func(t *testing.T) {
				t.Parallel()
				l := newWrittenLamp(t, lampOptions{on: true, level: 100, managed: managed})
				before := l.state()
				level := fmt.Sprintf("level %d", c.level)
				for _, refusal := range []struct {
					err  error
					want contract.Status
				}{{errAway, contract.StatusFailure}, {busy, contract.StatusBusy}} {
					l.ports.answer(map[string]error{level: refusal.err})
					err := invoke(t, l.level, c.cmd, c.fields)
					if got := specserver.StatusOf(err); err == nil || got != refusal.want {
						t.Errorf("answered %v (%v), want %v", err, got, refusal.want)
					}
					l.wantCalls(t, level)
				}
				if after := l.state(); !maps.Equal(after, before) {
					t.Errorf("after the refusals %v, want %v", after, before)
				}
				if told := l.taken(); len(told) != 0 || len(l.wired) != 0 || l.scenes.take() != 0 {
					t.Errorf("told %q, reported %q of refused commands, or the scene ended", told, l.wired)
				}
				l.ports.answer(nil)
				wantInvoke(t, l.level, c.cmd, c.fields)
				l.wantCalls(t, level, "colour")
				if got := currentLevel(l.level); got != c.level {
					t.Errorf("CurrentLevel %v, want %d", got, c.level)
				}
				if l.scenes.take() == 0 {
					t.Error("the command that was taken leaves the scene valid")
				}
				// The held level asks nobody.
				if name == "MoveToLevel" {
					wantInvoke(t, l.level, c.cmd, c.fields)
					l.wantCalls(t)
				}
			})
		}
	}
}

// TestARefusedLevelTakesTheOnBack: a "with On/Off" command on a light that is off
// asks the sink for the On and then the writer for the level. A refused level has
// the sink switch off again, and both clusters are as they were. Over the module's
// OnOff server nobody is told of an On.
func TestARefusedLevelTakesTheOnBack(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		for _, managed := range []bool{false, true} {
			t.Run(fmt.Sprintf("foreign %t, managed %t", foreign, managed), func(t *testing.T) {
				t.Parallel()
				l := newWrittenLamp(t, lampOptions{level: 100, foreign: foreign, managed: managed})
				before := l.state()
				l.ports.answer(map[string]error{"level 50": contract.StatusError{Status: contract.StatusBusy}})
				err := invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
				if specserver.StatusOf(err) != contract.StatusBusy {
					t.Errorf("answered %v, want the writer's BUSY", err)
				}
				l.wantCalls(t, "on true", "level 50", "on false")
				if !foreign {
					if after := l.state(); !maps.Equal(after, before) {
						t.Errorf("after the refusal %v, want %v", after, before)
					}
					if told := l.taken(); len(told) != 0 || l.scenes.take() != 0 {
						t.Errorf("told %q of a refused command, or the scene ended", told)
					}
				}
				if l.onOff.OnOff() || currentLevel(l.level) != uint8(100) {
					t.Errorf("on %t at %v, want off at 100", l.onOff.OnOff(), currentLevel(l.level))
				}
				l.taken()

				l.ports.answer(nil)
				wantInvoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
				l.wantCalls(t, "on true", "level 50", "colour")
				if !l.onOff.OnOff() || currentLevel(l.level) != uint8(50) {
					t.Errorf("on %t at %v, want on at 50", l.onOff.OnOff(), currentLevel(l.level))
				}
				told := l.taken()
				if i, j := slices.Index(told, "OnOff 0x0 false->true command"), slices.Index(told, "LevelControl 0x0 100->50 command"); i < 0 || j < 0 || !foreign && i > j {
					t.Errorf("told %q, want the On and then the level, the command's both", told)
				}
			})
		}
	}
}

// TestAnUnknownLevelIsSetAtOnce: from a null CurrentLevel a command with a time sets
// its level at once, so a refusal takes the On back there too.
func TestAnUnknownLevelIsSetAtOnce(t *testing.T) {
	t.Parallel()
	l := newWrittenLamp(t, lampOptions{managed: true})
	if err := l.level.SetAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: nil}); err != nil {
		t.Fatal(err)
	}
	l.ports.answer(map[string]error{"level 50": errAway})
	if err := invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 30)); !errors.Is(err, errAway) {
		t.Errorf("answered %v, want the writer's refusal", err)
	}
	l.wantCalls(t, "on true", "level 50", "on false")
	if l.onOff.OnOff() || currentLevel(l.level) != nil {
		t.Errorf("on %t at %v, want off at null", l.onOff.OnOff(), currentLevel(l.level))
	}
}

// TestAnOnThatCannotBeTakenBackStands: where the sink refuses to switch off again
// the light is on, OnOff says so, and the command answers what the writer said.
func TestAnOnThatCannotBeTakenBackStands(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprintf("foreign %t", foreign), func(t *testing.T) {
			t.Parallel()
			l := newWrittenLamp(t, lampOptions{level: 100, foreign: foreign})
			l.ports.answer(map[string]error{"level 50": errAway, "on false": contract.StatusError{Status: contract.StatusBusy}})
			err := invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
			if !errors.Is(err, errAway) || specserver.StatusOf(err) != contract.StatusFailure {
				t.Errorf("answered %v (%v), want the writer's refusal and its FAILURE", err, specserver.StatusOf(err))
			}
			l.wantCalls(t, "on true", "level 50", "on false")
			if !l.onOff.OnOff() || currentLevel(l.level) != uint8(100) {
				t.Errorf("on %t at %v, want on at 100", l.onOff.OnOff(), currentLevel(l.level))
			}
			if told := l.taken(); !slices.Contains(told, "OnOff 0x0 false->true command") {
				t.Errorf("told %q, want the On that stands", told)
			}
		})
	}
}

// withoutThen is an On/Off cluster of a host that keeps the switch's context and does
// not know that a level belongs to the switch.
type withoutThen struct{ srv *onoff.Server }

func (w withoutThen) OnOff() bool { return w.srv.OnOff() }

func (w withoutThen) SetOnOff(ctx context.Context, on bool) error {
	ctx, _ = onoffseam.TakeThen(ctx)
	return w.srv.Switch(ctx, on)
}

// TestATakeBackThatHangsEnds: the Off that takes the On back outlives the command, and
// a sink that waits for the end of its context gets one, on the server's clock. The
// light then stays on, and its clusters serve the next command.
func TestATakeBackThatHangsEnds(t *testing.T) {
	t.Parallel()
	for name, coupled := range map[string]func(l *writtenLamp) levelcontrol.OnOff{
		"the module's": func(l *writtenLamp) levelcontrol.OnOff { return onOffBeside{l.onOff} },
		"a host's":     func(l *writtenLamp) levelcontrol.OnOff { return withoutThen{l.onOff} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newWrittenLamp(t, lampOptions{level: 100})
			level := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
				Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: u8(100),
				LevelWriter: l.ports, OnOff: coupled(l), Clock: l.clock,
			}))
			ctx, cancel := context.WithCancel(contract.WithSubject(t.Context(), contract.InternalSubject()))
			defer cancel()
			hangs := make(chan struct{})
			l.ports.during = func(ctx context.Context, call string) {
				switch call {
				case "level 50":
					cancel()
					l.ports.answer(map[string]error{call: errAway})
				case "on false":
					close(hangs)
					<-ctx.Done()
					l.ports.answer(map[string]error{call: ctx.Err()})
				}
			}
			answered := make(chan error, 1)
			go func() {
				_, err := level.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
				answered <- err
			}()
			<-hangs
			l.clock.Advance(onoffseam.TakeBackLimit)
			// A command that still waits for the Off ends at the test run's timeout.
			if err := <-answered; !errors.Is(err, errAway) {
				t.Errorf("answered %v, want the writer's refusal", err)
			}
			if !l.onOff.OnOff() {
				t.Error("OnOff is false, the light is on")
			}
			l.ports.during = nil
			l.ports.answer(nil)
			if err := l.onOff.Switch(t.Context(), false); err != nil {
				t.Errorf("the next Off: %v", err)
			}
		})
	}
}

// TestAConfirmedOnIsTakenBackToo: a sink that confirms the On by a set of its own
// and says nothing of the Off leaves no On behind.
func TestAConfirmedOnIsTakenBackToo(t *testing.T) {
	t.Parallel()
	l := newWrittenLamp(t, lampOptions{level: 100})
	l.ports.answer(map[string]error{"level 50": errAway})
	l.ports.during = func(ctx context.Context, call string) {
		if call == "on true" {
			l.onOff.Set(ctx, true)
		}
	}
	if err := invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0)); !errors.Is(err, errAway) {
		t.Errorf("answered %v, want the writer's refusal", err)
	}
	if l.onOff.OnOff() {
		t.Error("the light is on after its On was taken back")
	}
}

// TestARefusedOnAsksForNoLevel: the sink is asked first, and its refusal is the
// answer. A light that is off at the level asked for is switched on alone.
func TestARefusedOnAsksForNoLevel(t *testing.T) {
	t.Parallel()
	l := newWrittenLamp(t, lampOptions{level: 100})
	before := l.state()
	l.ports.answer(map[string]error{"on true": errAway})
	for _, level := range []uint8{50, 100} {
		if err := invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(level, 0)); !errors.Is(err, errAway) {
			t.Errorf("to %d: %v, want the sink's refusal", level, err)
		}
		l.wantCalls(t, "on true")
	}
	if after := l.state(); !maps.Equal(after, before) {
		t.Errorf("after the refusals %v, want %v", after, before)
	}
	l.ports.answer(nil)
	if err := invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(100, 0)); err != nil {
		t.Fatal(err)
	}
	if calls := l.ports.take(); len(calls) == 0 || calls[0] != "on true" || slices.Contains(calls, "level 100") || !l.onOff.OnOff() {
		t.Errorf("asked %q, on %t; want the On alone", calls, l.onOff.OnOff())
	}
}

// TestTheSinkDecidesOnTheMinimum: a "with On/Off" command that ends at the minimum
// switches the light off, and the writer is not asked for that level. A refused Off
// is the answer, and the level is the former one. On a light that is off already
// nothing is switched, and the writer is not asked either.
func TestTheSinkDecidesOnTheMinimum(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprintf("foreign %t", foreign), func(t *testing.T) {
			t.Parallel()
			l := newWrittenLamp(t, lampOptions{on: true, level: 100, foreign: foreign})
			before := l.state()
			l.ports.answer(map[string]error{"on false": contract.StatusError{Status: contract.StatusBusy}})
			if err := invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(1, 0)); specserver.StatusOf(err) != contract.StatusBusy {
				t.Errorf("answered %v, want the sink's BUSY", err)
			}
			l.wantCalls(t, "on false")
			if after := l.state(); !maps.Equal(after, before) {
				t.Errorf("after the refused Off %v, want %v", after, before)
			}
			if told := l.taken(); len(told) != 0 {
				t.Errorf("told %q of a refused command", told)
			}
			l.ports.answer(nil)
			wantInvoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(1, 0))
			l.wantCalls(t, "on false", "colour")
			if l.onOff.OnOff() || currentLevel(l.level) != uint8(1) {
				t.Errorf("on %t at %v, want off at 1", l.onOff.OnOff(), currentLevel(l.level))
			}
			told := l.taken()
			if i, j := slices.Index(told, "LevelControl 0x0 100->1 command"), slices.Index(told, "OnOff 0x0 true->false command"); i < 0 || j < 0 || !foreign && i > j {
				t.Errorf("told %q, want the level and then the Off", told)
			}
		})
	}
	l := newWrittenLamp(t, lampOptions{level: 100})
	wantInvoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(1, 0))
	l.wantCalls(t, "colour")
	if got := currentLevel(l.level); got != uint8(1) {
		t.Errorf("at %v, want 1", got)
	}
}

// TestARefusedStepEndsTheTransition: with transitions each step asks the writer. A
// refused one ends the transition at the level reached, RemainingTime 0, and leaves
// the switch; nobody is asked again. A step at the minimum asks the sink, whose
// refusal does the same.
func TestARefusedStepEndsTheTransition(t *testing.T) {
	t.Parallel()
	t.Run("the writer", func(t *testing.T) {
		t.Parallel()
		l := newWrittenLamp(t, lampOptions{level: 100, managed: true})
		wantInvoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(200, 100))
		if calls := l.ports.take(); calls[0] != "on true" || !l.onOff.OnOff() {
			t.Fatalf("asked %q, want the On before the first step", calls)
		}
		for range 10 {
			l.clock.Advance(100 * time.Millisecond)
		}
		reached, _ := currentLevel(l.level).(uint8)
		mireds := l.state()["0x300/0x7"]
		if calls := l.ports.take(); reached <= 100 || reached >= 200 || !slices.Contains(calls, fmt.Sprintf("level %d", reached)) {
			t.Fatalf("at %d, asked %q", reached, calls)
		}
		l.ports.answer(map[string]error{fmt.Sprintf("level %d", reached+1): errAway})
		l.taken()
		for range 50 {
			l.clock.Advance(100 * time.Millisecond)
		}
		if got := currentLevel(l.level); got != reached || l.onOff.OnOff() != true || remaining(t, l.level) != 0 {
			t.Errorf("at %v, on %t, %d left; want the transition ended at %d, on", got, l.onOff.OnOff(), remaining(t, l.level), reached)
		}
		if got := l.state()["0x300/0x7"]; got != mireds {
			t.Errorf("ColorTemperatureMireds %v, want %v", got, mireds)
		}
		l.wantCalls(t, fmt.Sprintf("level %d", reached+1))
		if told := l.taken(); slices.ContainsFunc(told, func(c string) bool { return !strings.HasPrefix(c, "LevelControl 0x1 ") }) {
			t.Errorf("told %q of a refused step, want RemainingTime at most", told)
		}
	})
	t.Run("the sink, at the minimum", func(t *testing.T) {
		t.Parallel()
		l := newWrittenLamp(t, lampOptions{on: true, level: 10, managed: true})
		l.ports.answer(map[string]error{"on false": errAway})
		wantInvoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(1, 9))
		for range 30 {
			l.clock.Advance(100 * time.Millisecond)
		}
		calls := l.ports.take()
		if slices.Contains(calls, "level 1") || calls[len(calls)-1] != "on false" {
			t.Errorf("asked %q, want steps down to the Off and no level 1", calls)
		}
		if got, _ := currentLevel(l.level).(uint8); got <= 1 || !l.onOff.OnOff() || remaining(t, l.level) != 0 {
			t.Errorf("at %d, on %t, %d left; want the last step's level, on", got, l.onOff.OnOff(), remaining(t, l.level))
		}
	})
}

// TestStopAsksNobody: a Stop keeps the level reached.
func TestStopAsksNobody(t *testing.T) {
	t.Parallel()
	l := newWrittenLamp(t, lampOptions{on: true, level: 100, managed: true})
	wantInvoke(t, l.level, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.ValueOf(uint8(20))})
	l.clock.Advance(time.Second)
	reached := currentLevel(l.level)
	l.ports.take()
	l.ports.answer(map[string]error{"on true": errAway, "on false": errAway})
	wantInvoke(t, l.level, lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{})
	l.clock.Advance(time.Second)
	if got := currentLevel(l.level); got != reached {
		t.Errorf("at %v after the Stop, want %v", got, reached)
	}
	l.wantCalls(t)
}

// TestARecalledLevelAsksTheWriter: a scene's level is handed over as a command's
// is, and a refused one is the recall's error and leaves the level.
func TestARecalledLevelAsksTheWriter(t *testing.T) {
	t.Parallel()
	l := newWrittenLamp(t, lampOptions{on: true, level: 100})
	values := map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 50}
	l.ports.answer(map[string]error{"level 50": errAway})
	if err := l.level.MatterApplySceneValues(t.Context(), values, 0); !errors.Is(err, errAway) || currentLevel(l.level) != uint8(100) {
		t.Errorf("recalled with %v, at %v; want the refusal and 100", err, currentLevel(l.level))
	}
	l.ports.answer(nil)
	if err := l.level.MatterApplySceneValues(t.Context(), values, 0); err != nil || currentLevel(l.level) != uint8(50) {
		t.Errorf("recalled with %v, at %v; want 50", err, currentLevel(l.level))
	}
	l.wantCalls(t, "level 50", "level 50")
}

// TestWhatTheHostDecidedAsksNobody: a host's set, a restore, StartUpCurrentLevel
// and the OnLevel of an On the sink took do not reach the writer.
func TestWhatTheHostDecidedAsksNobody(t *testing.T) {
	t.Parallel()
	l := newWrittenLamp(t, lampOptions{level: 100})
	if err := l.level.RestoreAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: uint8(40)}); err != nil {
		t.Fatal(err)
	}
	if err := l.level.SetAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: uint8(60), lvldef.AttrOnLevel: uint8(80)}); err != nil {
		t.Fatal(err)
	}
	l.wantCalls(t)
	lamp := &lampPorts{}
	started := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
		Version: versiontest.Profile(), Features: lvldef.FeatureLighting, CurrentLevel: u8(10), StartUpCurrentLevel: u8(77), LevelWriter: lamp,
	}))
	if calls := lamp.take(); len(calls) != 0 || currentLevel(started) != uint8(77) {
		t.Errorf("started at %v, asked %q; want 77 and nobody asked", currentLevel(started), calls)
	}

	follows := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
		Version: versiontest.Profile(), Features: lvldef.FeatureOnOff, CurrentLevel: u8(10), OnLevel: u8(80), LevelWriter: lamp, OnOff: followedOnOff{l.onOff},
	}))
	if err := l.onOff.Switch(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if calls := lamp.take(); len(calls) != 0 || currentLevel(follows) != uint8(80) {
		t.Errorf("at %v after an On, asked %q; want OnLevel's 80 and nobody asked", currentLevel(follows), calls)
	}
}

// followedOnOff is onOffBeside whose changes the level server follows.
type followedOnOff struct{ *onoff.Server }

func (o followedOnOff) SetOnOff(ctx context.Context, on bool) error { return o.Switch(ctx, on) }

func (o followedOnOff) FollowOnOff(stored func(onoffseam.Switched) (tell func(ctx context.Context))) bool {
	return onoffseam.Follow(o.Server, stored)
}

// TestTheWriterSetsAndReadsItsServer: from inside the call the writer reads the
// former level and may set it. The level it was handed confirms the command, whose
// change it stays; another one stands over it. So does a level the device comes on
// at, for the command's is asked for after it.
func TestTheWriterSetsAndReadsItsServer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   string // the call that sets
		set  uint8
		want uint8
		told []string
	}{
		"confirms":             {"level 50", 50, 50, []string{"LevelControl 0x0 100->50 command"}},
		"contradicts":          {"level 50", 48, 48, []string{"LevelControl 0x0 100->48 host set"}},
		"keeps the former one": {"level 50", 100, 100, nil},
		"comes on at another":  {"on true", 200, 50, []string{"LevelControl 0x0 100->200 host set", "LevelControl 0x0 200->50 command"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newWrittenLamp(t, lampOptions{level: 100})
			l.ports.during = func(ctx context.Context, call string) {
				if call != tc.in {
					return
				}
				if got := currentLevel(l.level); got != uint8(100) {
					t.Errorf("reads %v inside the call, want the former 100", got)
				}
				if err := l.level.SetAttributes(ctx, specbase.Values{lvldef.AttrCurrentLevel: tc.set}); err != nil {
					t.Error(err)
				}
			}
			wantInvoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 50, TransitionTime: spec.ValueOf(uint16(0))})
			if got := currentLevel(l.level); got != tc.want {
				t.Errorf("at %v, want %d", got, tc.want)
			}
			told := slices.DeleteFunc(l.taken(), func(c string) bool { return strings.HasPrefix(c, "OnOff") })
			if !slices.Equal(told, tc.told) {
				t.Errorf("told %q, want %q", told, tc.told)
			}
			// What the hand-over left behind holds back no later set.
			if err := l.level.SetAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: uint8(3)}); err != nil || currentLevel(l.level) != uint8(3) {
				t.Errorf("a later set: %v, at %v, want 3", err, currentLevel(l.level))
			}
		})
	}
}

// TestAWriterThatPanicsRefusesTheLevel: the panic reaches the caller with the light as
// it was: the sink was asked to switch off again, and the level that was handed over
// is no confirmation any more.
func TestAWriterThatPanicsRefusesTheLevel(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprintf("foreign %t", foreign), func(t *testing.T) {
			t.Parallel()
			l := newWrittenLamp(t, lampOptions{level: 100, foreign: foreign})
			l.ports.during = func(_ context.Context, call string) {
				if call == "level 50" {
					panic("the driver is broken")
				}
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Error("the writer's panic does not reach the caller")
					}
				}()
				_ = invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
			}()
			l.wantCalls(t, "on true", "level 50", "on false")
			if l.onOff.OnOff() || currentLevel(l.level) != uint8(100) {
				t.Errorf("on %t at %v, want off at 100", l.onOff.OnOff(), currentLevel(l.level))
			}
			if err := l.level.SetAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: uint8(50)}); err != nil || currentLevel(l.level) != uint8(50) {
				t.Errorf("a set after the panic: %v, at %v, want 50", err, currentLevel(l.level))
			}
		})
	}
}

// TestAPanicWhoseOnStandsIsStored: the writer panics and the sink does not switch off
// again, by a refusal or a panic of its own: the light is on and OnOff says so before
// the writer's panic goes on.
func TestAPanicWhoseOnStandsIsStored(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		for _, panics := range []bool{false, true} {
			t.Run(fmt.Sprintf("foreign %t, the Off panics %t", foreign, panics), func(t *testing.T) {
				t.Parallel()
				l := newWrittenLamp(t, lampOptions{level: 100, foreign: foreign})
				l.ports.answer(map[string]error{"on false": errAway})
				if panics {
					l.ports.answer(nil)
				}
				l.ports.during = func(_ context.Context, call string) {
					if call != "on true" {
						panic("the driver is broken at " + call)
					}
				}
				var raised any
				func() {
					defer func() { raised = recover() }()
					_ = invoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
				}()
				if !strings.HasSuffix(fmt.Sprint(raised), "at level 50") {
					t.Errorf("raised %v, want the writer's panic", raised)
				}
				if !l.onOff.OnOff() || currentLevel(l.level) != uint8(100) {
					t.Errorf("on %t at %v, want on at 100", l.onOff.OnOff(), currentLevel(l.level))
				}
				if told := l.taken(); !slices.Contains(told, "OnOff 0x0 false->true command") {
					t.Errorf("told %q, want the On that stands", told)
				}
			})
		}
	}
}

// TestACommandsLevelEndsWithItsContext: the host's calls of a level applied at once run
// under the command's context; the light that came on for it is switched off again
// although that context ended.
func TestACommandsLevelEndsWithItsContext(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprintf("foreign %t", foreign), func(t *testing.T) {
			t.Parallel()
			l := newWrittenLamp(t, lampOptions{level: 100, foreign: foreign})
			ctx, cancel := context.WithCancel(contract.WithSubject(t.Context(), contract.InternalSubject()))
			l.ports.during = func(ctx context.Context, call string) {
				switch call {
				case "level 50":
					cancel()
					if !errors.Is(ctx.Err(), context.Canceled) {
						t.Error("the command was cancelled, the writer's call was not")
					}
					l.ports.answer(map[string]error{call: errAway})
				case "on false":
					if ctx.Err() != nil {
						t.Error("the Off that takes the On back is cancelled")
					}
				}
			}
			if _, err := l.level.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0)); !errors.Is(err, errAway) {
				t.Errorf("answered %v, want the writer's refusal", err)
			}
			l.wantCalls(t, "on true", "level 50", "on false")
		})
	}
}

// TestACommandStopsWaitingForTheSwitch: a command whose On waits for another command of
// the On/Off cluster gives up when its context ends.
func TestACommandStopsWaitingForTheSwitch(t *testing.T) {
	t.Parallel()
	l := newWrittenLamp(t, lampOptions{level: 100})
	held, release := make(chan struct{}), make(chan struct{})
	l.ports.during = func(context.Context, string) { close(held); <-release }
	switched := make(chan error, 1)
	go func() { switched <- l.onOff.Switch(context.Background(), true) }()
	<-held
	ctx, cancel := context.WithCancel(contract.WithSubject(t.Context(), contract.InternalSubject()))
	cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := l.level.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
		answered <- err
	}()
	// A command that waits on after its context ended ends at the test run's timeout.
	if err := <-answered; !errors.Is(err, context.Canceled) {
		t.Errorf("answered %v, want the context's end", err)
	}
	close(release)
	if err := <-switched; err != nil {
		t.Error(err)
	}
}

// TestARefusedCommandLeavesTheTransition: a transition that runs when the host refuses
// another command, or panics in it, goes on as if that command had not been sent: with
// its remaining time, its steps, and the switch or the colour temperature at its end.
func TestARefusedCommandLeavesTheTransition(t *testing.T) {
	t.Parallel()
	toLevel := func(level uint8, tenths uint16) lvldef.MoveToLevelRequest {
		return lvldef.MoveToLevelRequest{Level: level, TransitionTime: spec.ValueOf(tenths), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour}
	}
	plain := lvldef.MoveToLevelRequest{Level: 50, TransitionTime: spec.ValueOf(uint16(0)), OptionsMask: alsoOffAndColour, OptionsOverride: lvldef.OptionsExecuteIfOff}
	for name, tc := range map[string]struct {
		on      bool // the light, and the transition switches it off at its end
		refused string
		panics  bool
		cmd     datatype.CommandID
		fields  any
	}{
		"the writer, on a light that is off": {refused: "level 50", cmd: lvldef.CmdMoveToLevelWithOnOff, fields: moveWithOnOff(50, 0)},
		"the writer, on a light that is on":  {on: true, refused: "level 50", cmd: lvldef.CmdMoveToLevel, fields: plain},
		"the sink, of a level at once":       {refused: "on true", cmd: lvldef.CmdMoveToLevelWithOnOff, fields: moveWithOnOff(50, 0)},
		"the sink, of a transition":          {refused: "on true", cmd: lvldef.CmdMoveToLevelWithOnOff, fields: moveWithOnOff(50, 20)},
		"the sink, of the level it is at":    {refused: "on true", cmd: lvldef.CmdMoveToLevelWithOnOff, fields: moveWithOnOff(120, 0)},
		"the sink, of the minimum":           {on: true, refused: "on false", cmd: lvldef.CmdMoveToLevelWithOnOff, fields: moveWithOnOff(1, 0)},
		"a writer that panics":               {refused: "level 50", panics: true, cmd: lvldef.CmdMoveToLevelWithOnOff, fields: moveWithOnOff(50, 0)},
	} {
		for _, foreign := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, foreign %t", name, foreign), func(t *testing.T) {
				t.Parallel()
				run := func(refuse bool) (after, final map[string]any, left any, calls []string) {
					l := newWrittenLamp(t, lampOptions{on: tc.on, level: 100, managed: true, foreign: foreign})
					if tc.on {
						wantInvoke(t, l.level, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(1, 50))
					} else {
						wantInvoke(t, l.level, lvldef.CmdMoveToLevel, toLevel(200, 50))
					}
					for range 10 {
						l.clock.Advance(100 * time.Millisecond)
					}
					l.clock.Advance(30 * time.Millisecond) // between two steps
					if refuse {
						l.ports.answer(map[string]error{tc.refused: errAway})
						if tc.panics {
							l.ports.answer(nil)
							l.ports.during = func(_ context.Context, call string) {
								if call == tc.refused {
									panic("the driver is broken")
								}
							}
						}
						func() {
							defer func() {
								if p := recover(); (p != nil) != tc.panics {
									t.Errorf("panic %v", p)
								}
							}()
							if err := invoke(t, l.level, tc.cmd, tc.fields); !errors.Is(err, errAway) {
								t.Errorf("answered %v, want the refusal", err)
							}
						}()
						l.ports.answer(nil)
						l.ports.during = nil
					}
					after, left = l.state(), remaining(t, l.level)
					l.ports.take()
					for range 60 {
						l.clock.Advance(100 * time.Millisecond)
					}
					return after, l.state(), left, l.ports.take()
				}
				wantAfter, wantFinal, wantLeft, wantCalls := run(false)
				after, final, left, calls := run(true)
				if left != wantLeft {
					t.Errorf("%v left after the refusal, want %v", left, wantLeft)
				}
				if foreign { // its server tells the On it takes back, and resets its times
					wantFinal, final = onlyLevel(wantFinal), onlyLevel(final)
				} else if !maps.Equal(after, wantAfter) {
					t.Errorf("after the refusal %v, want %v", after, wantAfter)
				}
				if !maps.Equal(final, wantFinal) {
					t.Errorf("at the end %v, want %v", final, wantFinal)
				}
				if !slices.Equal(calls, wantCalls) {
					t.Errorf("the steps asked %q, want %q", calls, wantCalls)
				}
			})
		}
	}
}

// onlyLevel is state without the times of the On/Off cluster.
func onlyLevel(state map[string]any) map[string]any {
	out := maps.Clone(state)
	maps.DeleteFunc(out, func(k string, _ any) bool { return strings.HasPrefix(k, "0x6/") && k != "0x6/0x0" })
	return out
}

// hookedClock runs hook once, at the next Now: in a step, before its level is asked for.
type hookedClock struct {
	*clocktest.Fake
	hook atomic.Pointer[func()]
}

func (c *hookedClock) Now() time.Time {
	if hook := c.hook.Swap(nil); hook != nil {
		(*hook)()
	}
	return c.Fake.Now()
}

// goroutineHeader is the calling goroutine's stack header, "goroutine N ".
func goroutineHeader() string {
	buf := make([]byte, 64)
	head, _, _ := strings.Cut(string(buf[:runtime.Stack(buf, false)]), "[")
	return head
}

// waitForTheEngine yields until the goroutine named by header waits for the
// transition engine's queue, read from the goroutines' stacks: no wall-clock wait.
func waitForTheEngine(t *testing.T, header string) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for range 1_000_000 {
		for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.HasPrefix(g, header+"[chan receive") && strings.Contains(g, "opqueue.(*Queue).Lock") && strings.Contains(g, "transition.(*Engine).") {
				return
			}
		}
		runtime.Gosched()
	}
	t.Errorf("%sdoes not wait for the engine", header)
}

// TestAStepLeavesTheOnToItsCommand: a step of the former transition that runs while a
// new command waits for it does not switch the light on for that command, which takes
// its own On back.
func TestAStepLeavesTheOnToItsCommand(t *testing.T) {
	t.Parallel()
	clk, ports := &hookedClock{Fake: clocktest.New(time.Unix(1000, 0))}, &lampPorts{}
	onOff := mustServer(onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: ports, Initial: onoffdef.Patch{OnOff: new(false)}}))
	srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
		Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: new(uint8(100)),
		OnOff: followedOnOff{onOff}, LevelWriter: ports, ManageTransitions: true, Clock: clk,
	}))
	wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
		Level: 200, TransitionTime: spec.ValueOf(uint16(100)), OptionsMask: lvldef.OptionsExecuteIfOff, OptionsOverride: lvldef.OptionsExecuteIfOff,
	})
	ports.answer(map[string]error{"level 50": errAway})
	answered := make(chan error, 1)
	hook := func() {
		header := make(chan string, 1)
		go func() {
			header <- goroutineHeader()
			answered <- invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, moveWithOnOff(50, 0))
		}()
		waitForTheEngine(t, <-header) // which the step holds
	}
	clk.hook.Store(&hook)
	clk.Advance(100 * time.Millisecond)
	if err := <-answered; !errors.Is(err, errAway) {
		t.Errorf("answered %v, want the writer's refusal", err)
	}
	if calls := ports.take(); !slices.Equal(calls, []string{"level 101", "on true", "level 50", "on false"}) || onOff.OnOff() {
		t.Errorf("asked %q, on %t; want the command's own On, taken back", calls, onOff.OnOff())
	}
}

// syncedColour is a colour temperature that notes the levels it follows.
type syncedColour struct{ sync func(level uint8) }

func (c syncedColour) SyncColorTemperatureWithLevel(_ context.Context, level uint8) error {
	c.sync(level)
	return nil
}

func (syncedColour) ReportColorTemperatureNow() {}

// TestALevelFollowsItsOwnCoupling: a command that comes while the last step of a
// transition switches the light off couples the colour temperature for itself, not for
// that step.
func TestALevelFollowsItsOwnCoupling(t *testing.T) {
	t.Parallel()
	for _, written := range []bool{false, true} {
		t.Run(fmt.Sprintf("writer %t", written), func(t *testing.T) {
			t.Parallel()
			clk, ports := clocktest.New(time.Unix(1000, 0)), &lampPorts{}
			onOff := mustServer(onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: ports, Initial: onoffdef.Patch{OnOff: new(true)}}))
			var mu sync.Mutex
			var synced []uint8
			cfg := levelcontrol.HeldConfig{
				Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: new(uint8(5)),
				OnOff: followedOnOff{onOff}, ManageTransitions: true, Clock: clk,
				ColorTemperature: syncedColour{func(level uint8) { mu.Lock(); synced = append(synced, level); mu.Unlock() }},
			}
			if written {
				cfg.LevelWriter = ports
			}
			srv := mustServer(levelcontrol.New(cfg))
			answered := make(chan error, 1)
			ports.during = func(_ context.Context, call string) {
				if call != "on false" {
					return
				}
				header := make(chan string, 1)
				go func() {
					header <- goroutineHeader()
					answered <- invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
						Level: 60, TransitionTime: spec.ValueOf(uint16(0)), OptionsMask: alsoOffAndColour, OptionsOverride: alsoOffAndColour,
					})
				}()
				waitForTheEngine(t, <-header) // once it has recorded its coupling
			}
			wantInvoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.ValueOf(uint16(4))})
			for range 6 {
				clk.Advance(100 * time.Millisecond)
			}
			if err := <-answered; err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(synced) == 0 || slices.ContainsFunc(synced, func(l uint8) bool { return l != 60 }) {
				t.Errorf("the colour temperature followed %v, want the 60 of the command that couples it", synced)
			}
		})
	}
}

// TestAHostRefusesALevelOverTheWire: a light of the kit that holds its level, with a
// LevelWriter declared. A controller hears the status of the refusal, and a read
// answers the former level.
func TestAHostRefusesALevelOverTheWire(t *testing.T) {
	ports := &lampPorts{}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	l, err := kit.NewDimmableLight(t.Context(), kit.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), Name: "Lamp"},
		onoffdef.Declare{Sink: ports},
		lvldef.Declare{Initial: lvldef.Patch{CurrentLevel: new(spec.ValueOf(uint8(10)))}, LevelWriter: ports})
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{l}}})
	ep, ok := l.EndpointNumber()
	if !ok {
		t.Fatal("the light has no endpoint number")
	}
	for _, refusal := range []struct {
		err  error
		want contract.Status
	}{
		{errAway, contract.StatusFailure},
		{contract.StatusError{Status: contract.StatusBusy}, contract.StatusBusy},
		// The On/Off server's own word for a command it does not accept.
		{contract.StatusError{Status: contract.StatusUnsupportedCommand}, contract.StatusUnsupportedCommand},
	} {
		ports.answer(map[string]error{"level 128": refusal.err})
		_, err := fabrictest.Invoke(t.Context(), pair, ep, lvldef.MoveToLevelWithOnOffRequest{Level: 128, TransitionTime: spec.ValueOf(uint16(0))})
		if se, ok := errors.AsType[*client.StatusError](err); !ok || se.Status != refusal.want {
			t.Errorf("answered %v, want %v", err, refusal.want)
		}
		if calls := ports.take(); !slices.Equal(calls, []string{"on true", "level 128", "on false"}) {
			t.Errorf("the host was asked %q", calls)
		}
		if on, level := l.OnOff().Get(t.Context()).OnOff, l.LevelControl().Get(t.Context()).CurrentLevel; on || level == nil || *level != 10 {
			t.Errorf("on %t at %v after the refusal, want off at 10", on, level)
		}
	}
	ports.answer(nil)
	if _, err := fabrictest.Invoke(t.Context(), pair, ep, lvldef.MoveToLevelWithOnOffRequest{Level: 128, TransitionTime: spec.ValueOf(uint16(0))}); err != nil {
		t.Fatal(err)
	}
	if on, level := l.OnOff().Get(t.Context()).OnOff, l.LevelControl().Get(t.Context()).CurrentLevel; !on || level == nil || *level != 128 {
		t.Errorf("on %t at %v, want on at 128", on, level)
	}
}
