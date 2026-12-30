// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package onoff_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	gddef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// fakeClock is the test clock, a [clocktest.Fake]: callbacks run only
// when the test advances it, in due order.
type fakeClock = clocktest.Fake

func newFakeClock() *fakeClock { return clocktest.New(time.Unix(0, 0)) }

// recSink records the sink calls and refuses while refuse is set.
type recSink struct {
	mu     sync.Mutex
	calls  []bool
	refuse bool
}

func (r *recSink) SetOnOff(_ context.Context, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refuse {
		return errors.New("relay stuck")
	}
	r.calls = append(r.calls, on)
	return nil
}

type fixture struct {
	t     *testing.T
	srv   *onoff.Server
	clock *fakeClock
	sink  *recSink
}

func newFixture(t *testing.T, features onoffdef.Feature, initial onoffdef.Patch) *fixture {
	t.Helper()
	f := &fixture{t: t, clock: newFakeClock(), sink: &recSink{}}
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: features, Sink: f.sink, Initial: initial, TimeSource: f.clock})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.srv = srv
	return f
}

func (f *fixture) invoke(cmd datatype.CommandID, fields any) error {
	f.t.Helper()
	_, err := f.srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, fields)
	return err
}

func (f *fixture) mustInvoke(cmd datatype.CommandID, fields any) {
	f.t.Helper()
	if err := f.invoke(cmd, fields); err != nil {
		f.t.Fatalf("invoke 0x%02X: %v", cmd, err)
	}
}

func (f *fixture) mustInvokeCtx(ctx context.Context, cmd datatype.CommandID, fields any) {
	f.t.Helper()
	if _, err := f.srv.MatterInvoke(ctx, cmd, fields); err != nil {
		f.t.Fatalf("invoke 0x%02X: %v", cmd, err)
	}
}

func (f *fixture) read(attr datatype.AttributeID) any {
	f.t.Helper()
	v, ok := f.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		f.t.Fatalf("attribute 0x%04X absent", attr)
	}
	return v
}

// lt is the observable LT state.
type lt struct {
	OnOff, GSC          bool
	OnTime, OffWaitTime uint16
}

func (f *fixture) state() lt {
	f.t.Helper()
	return lt{
		OnOff:       f.read(onoffdef.AttrOnOff).(bool),
		GSC:         f.read(onoffdef.AttrGlobalSceneControl).(bool),
		OnTime:      f.read(onoffdef.AttrOnTime).(uint16),
		OffWaitTime: f.read(onoffdef.AttrOffWaitTime).(uint16),
	}
}

func (f *fixture) want(w lt) {
	f.t.Helper()
	if got := f.state(); got != w {
		f.t.Errorf("state %+v, want %+v", got, w)
	}
}

func timedOff(control onoffdef.OnOffControlBitmap, onTime, offWait uint16) onoffdef.OnWithTimedOffRequest {
	return onoffdef.OnWithTimedOffRequest{OnOffControl: control, OnTime: onTime, OffWaitTime: offWait}
}

func statusOf(err error) contract.Status {
	var se im.StatusCodeError
	if errors.As(err, &se) {
		return se.MatterStatusCode()
	}
	return contract.StatusSuccess
}

// TestStartUpOnOff holds the boot rule (OnOffServer.ts:34-50): with LT a
// non-null StartUpOnOff sets OnOff — Toggle inverts it — unless the boot
// reason is SoftwareUpdateCompleted or the server is Bridged (:37); without
// LT nothing is applied.
func TestStartUpOnOff(t *testing.T) {
	t.Parallel()
	sw := gddef.BootReasonSoftwareUpdateCompleted
	power := gddef.BootReasonPowerOnReboot
	cases := []struct {
		name    string
		feat    onoffdef.Feature
		initial bool
		startUp any
		boot    *gddef.BootReasonEnum
		bridged bool
		want    bool
	}{
		{"null keeps off", onoffdef.FeatureLighting, false, nil, nil, false, false},
		{"null keeps on", onoffdef.FeatureLighting, true, nil, nil, false, true},
		{"On", onoffdef.FeatureLighting, false, onoffdef.StartUpOnOffOn, nil, false, true},
		{"Off", onoffdef.FeatureLighting, true, onoffdef.StartUpOnOffOff, nil, false, false},
		{"Toggle off→on", onoffdef.FeatureLighting, false, onoffdef.StartUpOnOffToggle, nil, false, true},
		{"Toggle on→off", onoffdef.FeatureLighting, true, onoffdef.StartUpOnOffToggle, nil, false, false},
		{"power-on reboot applies", onoffdef.FeatureLighting, false, onoffdef.StartUpOnOffOn, &power, false, true},
		{"software update skips", onoffdef.FeatureLighting, false, onoffdef.StartUpOnOffOn, &sw, false, false},
		{"no LT", 0, false, nil, nil, false, false},
		// OnOffServer.ts:37: not under an Aggregator.
		{"bridged skips On", onoffdef.FeatureLighting, false, onoffdef.StartUpOnOffOn, nil, true, false},
		{"bridged skips Toggle", onoffdef.FeatureLighting, true, onoffdef.StartUpOnOffToggle, nil, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			initial := onoffdef.Patch{OnOff: new(c.initial)}
			if c.feat&onoffdef.FeatureLighting != 0 {
				startUp := spec.NullOf[onoffdef.StartUpOnOffEnum]()
				if c.startUp != nil {
					startUp = spec.ValueOf(c.startUp.(onoffdef.StartUpOnOffEnum))
				}
				initial.StartUpOnOff = &startUp
			}
			cfg := onoff.Config{Version: versiontest.Profile(), Features: c.feat, Initial: initial, TimeSource: newFakeClock(), Bridged: c.bridged}
			if c.boot != nil {
				b := *c.boot
				cfg.BootReason = func() gddef.BootReasonEnum { return b }
			}
			srv, err := onoff.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if srv.OnOff() != c.want {
				t.Errorf("OnOff %t, want %t", srv.OnOff(), c.want)
			}
		})
	}
}

// TestCommands holds every command rule of OnOffServer.ts on an LT server
// as a table: the starting state, the command, the resulting state and
// whether the timed-on / delayed-off timers run afterwards.
func TestCommands(t *testing.T) {
	t.Parallel()
	type step struct {
		cmd    datatype.CommandID
		fields any
	}
	cases := []struct {
		name       string
		start      lt
		setup      []step // commands run before the one under test
		cmd        step
		want       lt
		wantTimers int // pending timer callbacks after the command
	}{
		// on (OnOffServer.ts:98-113)
		{"on sets OnOff and GSC", lt{}, nil, step{onoffdef.CmdOn, nil}, lt{OnOff: true, GSC: true}, 0},
		{"on with OnTime 0 clears OffWaitTime", lt{OffWaitTime: 30}, nil, step{onoffdef.CmdOn, nil}, lt{OnOff: true, GSC: true}, 0},
		{"on with OnTime > 0 keeps OffWaitTime", lt{OnTime: 50, OffWaitTime: 30}, nil, step{onoffdef.CmdOn, nil}, lt{OnOff: true, GSC: true, OnTime: 50, OffWaitTime: 30}, 0},
		{
			"on stops the delayed-off timer",
			lt{OnOff: true, OffWaitTime: 30},
			[]step{{onoffdef.CmdOff, nil}},
			step{onoffdef.CmdOn, nil},
			lt{OnOff: true, GSC: true},
			0,
		},
		// off (OnOffServer.ts:120-140)
		{"off clears OnOff and OnTime", lt{OnOff: true, GSC: true, OnTime: 50}, nil, step{onoffdef.CmdOff, nil}, lt{GSC: true}, 0},
		{"off with OffWaitTime starts delayed off", lt{OnOff: true, OffWaitTime: 30}, nil, step{onoffdef.CmdOff, nil}, lt{OffWaitTime: 30}, 1},
		{"off with OffWaitTime 0xFFFF holds", lt{OnOff: true, OffWaitTime: 0xFFFF}, nil, step{onoffdef.CmdOff, nil}, lt{OffWaitTime: 0xFFFF}, 0},
		{
			"off stops the timed-on timer",
			lt{},
			[]step{{onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 0)}},
			step{onoffdef.CmdOff, nil},
			lt{GSC: true},
			0,
		},
		// toggle (OnOffServer.ts:147-153)
		{"toggle off→on", lt{}, nil, step{onoffdef.CmdToggle, nil}, lt{OnOff: true, GSC: true}, 0},
		{"toggle on→off", lt{OnOff: true, GSC: true}, nil, step{onoffdef.CmdToggle, nil}, lt{GSC: true}, 0},
		// offWithEffect (OnOffServer.ts:159-170)
		{"offWithEffect clears GSC", lt{OnOff: true, GSC: true}, nil, step{onoffdef.CmdOffWithEffect, onoffdef.OffWithEffectRequest{}}, lt{}, 0},
		// onWithRecallGlobalScene (OnOffServer.ts:172-192)
		{"recall with GSC true does nothing", lt{GSC: true, OffWaitTime: 30}, nil, step{onoffdef.CmdOnWithRecallGlobalScene, nil}, lt{GSC: true, OffWaitTime: 30}, 0},
		{"recall with GSC false turns on", lt{OffWaitTime: 30}, nil, step{onoffdef.CmdOnWithRecallGlobalScene, nil}, lt{OnOff: true, GSC: true}, 0},
		{"recall keeps OffWaitTime with OnTime", lt{OnTime: 5, OffWaitTime: 30}, nil, step{onoffdef.CmdOnWithRecallGlobalScene, nil}, lt{OnOff: true, GSC: true, OnTime: 5, OffWaitTime: 30}, 0},
		// onWithTimedOff (OnOffServer.ts:199-226)
		{"timed off: AcceptOnlyWhenOn while off", lt{}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(onoffdef.OnOffControlAcceptOnlyWhenOn, 50, 20)}, lt{}, 0},
		{"timed off: AcceptOnlyWhenOn while on", lt{OnOff: true}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(onoffdef.OnOffControlAcceptOnlyWhenOn, 50, 20)}, lt{OnOff: true, GSC: true, OnTime: 50, OffWaitTime: 20}, 1},
		{"timed off: delayed off lowers OffWaitTime", lt{OffWaitTime: 30}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 10)}, lt{OffWaitTime: 10}, 1},
		{"timed off: delayed off keeps the lower OffWaitTime", lt{OffWaitTime: 30}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 40)}, lt{OffWaitTime: 30}, 1},
		{"timed off: delayed off lowered to 0", lt{OffWaitTime: 30}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 0)}, lt{}, 0},
		{"timed off: OnTime is the max", lt{OnOff: true, OnTime: 80}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 20)}, lt{OnOff: true, GSC: true, OnTime: 80, OffWaitTime: 20}, 1},
		{"timed off: starts the timer", lt{}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 20)}, lt{OnOff: true, GSC: true, OnTime: 50, OffWaitTime: 20}, 1},
		{"timed off: OnTime 0 arms nothing", lt{}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(0, 0, 20)}, lt{OnOff: true, GSC: true}, 0},
		{"timed off: OnTime 0xFFFF holds", lt{OnOff: true, OnTime: 0xFFFF}, nil, step{onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 20)}, lt{OnOff: true, GSC: true, OnTime: 0xFFFF, OffWaitTime: 20}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{
				OnOff:              new(c.start.OnOff),
				GlobalSceneControl: new(c.start.GSC),
				OnTime:             new(c.start.OnTime),
				OffWaitTime:        new(c.start.OffWaitTime),
			})
			for _, s := range c.setup {
				f.mustInvoke(s.cmd, s.fields)
			}
			f.mustInvoke(c.cmd.cmd, c.cmd.fields)
			f.want(c.want)
			if n := f.clock.Pending(); n != c.wantTimers {
				t.Errorf("%d timers pending, want %d", n, c.wantTimers)
			}
		})
	}
}

// TestTimedOnCountdown: OnTime counts down every 100 ms; at 0 the server
// turns off and OffWaitTime is cleared (OnOffServer.ts:240-254), and the
// off goes through the sink.
func TestTimedOnCountdown(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{})
	f.mustInvoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 3, 20))
	f.clock.Advance(100 * time.Millisecond)
	f.want(lt{OnOff: true, GSC: true, OnTime: 2, OffWaitTime: 20})
	f.clock.Advance(200 * time.Millisecond)
	f.want(lt{GSC: true})
	if n := f.clock.Pending(); n != 0 {
		t.Errorf("%d timers pending after the countdown", n)
	}
	if got := f.sink.calls; len(got) != 2 || !got[0] || got[1] {
		t.Errorf("sink calls %v, want [true false]", got)
	}
}

// TestDelayedOffCountdown: OffWaitTime counts down every 100 ms and the
// timer stops at 0 (OnOffServer.ts:311-323).
func TestDelayedOffCountdown(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{OnOff: new(true), OffWaitTime: new(uint16(2))})
	f.mustInvoke(onoffdef.CmdOff, nil)
	f.clock.Advance(100 * time.Millisecond)
	f.want(lt{OffWaitTime: 1})
	f.clock.Advance(time.Second)
	f.want(lt{})
	if n := f.clock.Pending(); n != 0 {
		t.Errorf("%d timers pending after the countdown", n)
	}
}

// TestHeldTimers: a write that parks the running countdown's attribute at
// 0 or 0xFFFF stops it; another value is picked up on the next tick; a
// write never starts a countdown (OnOffServer.ts:53-59, :72-85).
func TestHeldTimers(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, v := range []uint64{0, 0xFFFF} {
		f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{})
		f.mustInvoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 0))
		if _, err := f.srv.MatterWrite(ctx, onoffdef.AttrOnTime, v); err != nil {
			t.Fatal(err)
		}
		if n := f.clock.Pending(); n != 0 {
			t.Errorf("OnTime %#x: timed-on timer still runs", v)
		}

		f = newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{OnOff: new(true), OffWaitTime: new(uint16(30))})
		f.mustInvoke(onoffdef.CmdOff, nil)
		if _, err := f.srv.MatterWrite(ctx, onoffdef.AttrOffWaitTime, v); err != nil {
			t.Fatal(err)
		}
		if n := f.clock.Pending(); n != 0 {
			t.Errorf("OffWaitTime %#x: delayed-off timer still runs", v)
		}
	}

	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{})
	f.mustInvoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 0))
	if _, err := f.srv.MatterWrite(ctx, onoffdef.AttrOnTime, uint64(5)); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(100 * time.Millisecond)
	if got := f.state().OnTime; got != 4 {
		t.Errorf("OnTime %d after a write of 5 and one tick, want 4", got)
	}

	idle := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{OnOff: new(true)})
	if _, err := idle.srv.MatterWrite(ctx, onoffdef.AttrOnTime, uint64(50)); err != nil {
		t.Fatal(err)
	}
	if _, err := idle.srv.MatterWrite(ctx, onoffdef.AttrOffWaitTime, uint64(50)); err != nil {
		t.Fatal(err)
	}
	if n := idle.clock.Pending(); n != 0 {
		t.Errorf("a write started %d timers", n)
	}
}

// TestSinkRefusal: a refused change answers FAILURE and stores nothing.
func TestSinkRefusal(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{OffWaitTime: new(uint16(30))})
	f.sink.refuse = true
	err := f.invoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 0, 0))
	if err != nil {
		t.Fatalf("delayed-off branch does not turn on: %v", err)
	}
	err = f.invoke(onoffdef.CmdOn, nil)
	if statusOf(err) != contract.StatusFailure {
		t.Fatalf("refused On answered %v, want FAILURE", err)
	}
	f.want(lt{OffWaitTime: 0})

	g := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{})
	g.sink.refuse = true
	if err := g.invoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 20)); statusOf(err) != contract.StatusFailure {
		t.Fatalf("refused OnWithTimedOff answered %v", err)
	}
	g.want(lt{})
	if n := g.clock.Pending(); n != 0 {
		t.Errorf("a refused command armed %d timers", n)
	}
}

// TestSinkRefusesTimedOff: the countdown's off is refused — the timer
// stops and the state stays.
func TestSinkRefusesTimedOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{})
	f.mustInvoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 1, 0))
	f.sink.refuse = true
	f.clock.Advance(time.Second)
	if !f.srv.OnOff() {
		t.Error("refused off was stored")
	}
	if n := f.clock.Pending(); n != 0 {
		t.Errorf("%d timers pending", n)
	}
}

// TestFeatureGatedCommands: OFFONLY disables On and Toggle, a server
// without LT the three LT commands (OnOffServer.ts:26, conformance).
func TestFeatureGatedCommands(t *testing.T) {
	t.Parallel()
	off := newFixture(t, onoffdef.FeatureOffOnly, onoffdef.Patch{OnOff: new(true)})
	for _, cmd := range []datatype.CommandID{onoffdef.CmdOn, onoffdef.CmdToggle, onoffdef.CmdOnWithTimedOff} {
		if err := off.invoke(cmd, nil); statusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("OFFONLY command 0x%02X: %v", cmd, err)
		}
	}
	off.mustInvoke(onoffdef.CmdOff, nil)
	if off.srv.OnOff() {
		t.Error("OFFONLY Off did not turn off")
	}

	plain := newFixture(t, 0, onoffdef.Patch{})
	for _, cmd := range []datatype.CommandID{onoffdef.CmdOffWithEffect, onoffdef.CmdOnWithRecallGlobalScene, onoffdef.CmdOnWithTimedOff} {
		if err := plain.invoke(cmd, nil); statusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("non-LT command 0x%02X: %v", cmd, err)
		}
	}
	plain.mustInvoke(onoffdef.CmdToggle, nil)
	if !plain.srv.OnOff() {
		t.Error("Toggle did not turn on")
	}
	if _, ok := plain.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrGlobalSceneControl); ok {
		t.Error("GlobalSceneControl served without LT")
	}
	if _, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting | onoffdef.FeatureOffOnly}); !errors.Is(err, onoff.ErrInvalidConfig) {
		t.Errorf("LT | OFFONLY accepted: %v", err)
	}
}

// TestQuiesce stops both timers without a report; a later command starts
// them again.
func TestQuiesce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{})
	f.mustInvoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 0))
	v := f.srv.MatterDataVersion()
	_ = f.srv.MatterClose(context.Background())
	f.clock.Advance(time.Second)
	if f.srv.MatterDataVersion() != v || f.state().OnTime != 50 {
		t.Error("a quiesced timer still ticked")
	}
	_ = f.srv.MatterClose(context.Background()) // idempotent
	f.mustInvoke(onoffdef.CmdOnWithTimedOff, timedOff(0, 50, 0))
	f.clock.Advance(100 * time.Millisecond)
	if got := f.state().OnTime; got != 49 {
		t.Errorf("OnTime %d after restart and one tick", got)
	}
}

// TestHostSet: Set stores and reports the value without the sink and
// without timer logic.
func TestHostSet(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{OffWaitTime: new(uint16(30))})
	var changed []datatype.AttributeID
	f.srv.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids...)
	})
	f.srv.Set(context.Background(), true)
	if !f.srv.OnOff() || len(f.sink.calls) != 0 {
		t.Errorf("OnOff %t, sink %v", f.srv.OnOff(), f.sink.calls)
	}
	if len(changed) != 1 || changed[0] != onoffdef.AttrOnOff {
		t.Errorf("changed %v", changed)
	}
	f.want(lt{OnOff: true, OffWaitTime: 30})
}

// TestInitialRejected: an initial value outside the model is refused.
func TestInitialRejected(t *testing.T) {
	t.Parallel()
	if _, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Initial: onoffdef.Patch{StartUpOnOff: new(spec.ValueOf(onoffdef.StartUpOnOffEnum(7)))}}); !errors.Is(err, onoff.ErrInvalidConfig) {
		t.Errorf("StartUpOnOff 7 accepted: %v", err)
	}
	if _, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Initial: onoffdef.Patch{OnTime: new(uint16(1))}}); !errors.Is(err, onoff.ErrInvalidConfig) {
		t.Errorf("OnTime without LT accepted: %v", err)
	}
}

// TestWallClock exercises the default clock: a one-tick countdown ends.
func TestWallClock(t *testing.T) {
	t.Parallel()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.CmdOnWithTimedOff, timedOff(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for srv.OnOff() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.OnOff() {
		t.Error("wall-clock countdown did not turn off")
	}
}

// TestOnWithTimedOffPayload: a payload of another type is INVALID_COMMAND.
func TestOnWithTimedOffPayload(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{})
	if err := f.invoke(onoffdef.CmdOnWithTimedOff, nil); statusOf(err) != contract.StatusInvalidCommand {
		t.Errorf("nil payload: %v", err)
	}
}

// statusSink refuses every change with a host status.
type statusSink struct{ err error }

func (s statusSink) SetOnOff(context.Context, bool) error { return s.err }

// TestSinkStatusPassesThrough: a sink's contract.StatusError answers its
// own status, not FAILURE (docs/getting-started/device.md,
// docs/guides/ports.md).
func TestSinkStatusPassesThrough(t *testing.T) {
	t.Parallel()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Sink: statusSink{err: contract.StatusError{Status: contract.StatusBusy, Message: "relay cooling down"}}, TimeSource: newFakeClock()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.CmdOn, nil); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("On refused with a host status answered %v, want BUSY", err)
	}
}
