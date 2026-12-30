// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package transition_test

import (
	"errors"
	"math"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/datatype"
)

// attr is one transitionable attribute the tests own, with a log of what
// the engine applied and reported.
type attr struct {
	mu       sync.Mutex
	start    time.Time
	values   map[datatype.AttributeID]float64
	known    map[datatype.AttributeID]bool
	applied  []sample
	applies  int   // Apply calls
	reports  []int // RemainingTime at each RemainingTimeChanged
	settled  []datatype.AttributeID
	applyErr error
	engine   *transition.Engine
}

type sample struct {
	ms    int64
	id    datatype.AttributeID
	value float64
}

func newAttr(manage bool, props []transition.Property, values map[datatype.AttributeID]float64) *attr {
	a := &attr{start: time.Now(), values: values, known: map[datatype.AttributeID]bool{}}
	for n := range values {
		a.known[n] = true
	}
	a.engine = transition.New(transition.Config{
		Manage:     manage,
		Properties: props,
		Read: func(id datatype.AttributeID) (float64, bool) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.values[id], a.known[id]
		},
		Apply: func(changes []transition.Change) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.applies++
			if a.applyErr != nil {
				return a.applyErr
			}
			for _, c := range changes {
				a.values[c.Attribute], a.known[c.Attribute] = c.Value, true
				a.applied = append(a.applied, sample{time.Since(a.start).Milliseconds(), c.Attribute, c.Value})
			}
			return nil
		},
		RemainingTimeChanged: func() {
			rt := a.engine.RemainingTime()
			a.mu.Lock()
			a.reports = append(a.reports, rt)
			a.mu.Unlock()
		},
		Settled: func(id datatype.AttributeID) {
			a.mu.Lock()
			a.settled = append(a.settled, id)
			a.mu.Unlock()
		},
	})
	return a
}

func (a *attr) value(id datatype.AttributeID) float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.values[id]
}

func (a *attr) reported() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.reports)
}

func (a *attr) appliedAt(ms int64) (float64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.applied {
		if s.ms == ms {
			return s.value, true
		}
	}
	return 0, false
}

// sleep advances the bubble's clock and lets every timer that came due run.
func sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// The attributes the tests move; the ids only tell them apart.
const (
	attrLevel datatype.AttributeID = iota
	attrHue
	attrX
	attrY
	attrA
	attrB
)

var level = []transition.Property{{Attribute: attrLevel, Min: 1, Max: 254}}

// TestStepCadenceRoundingAndFinish ports matter.js
// packages/node/test/behaviors/level-control/LevelControlServerTest.ts
// "transitions to off with correct events" (at 2fc8945be): CurrentLevel
// 128 to 1 over 4 s. Steps every 100 ms, the first 100 ms after the start
// (prevStepAt is the start), so the transition ends at 4 s; values are
// rounded half up; RemainingTime reports 40 at the start and 0 at the end.
func TestStepCadenceRoundingAndFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 128})
		rate := (1.0 - 128.0) / 40 * 10
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: rate, Target: 1}); err != nil {
			t.Fatal(err)
		}
		if got := a.engine.RemainingTime(); got != 40 {
			t.Fatalf("RemainingTime at the start = %d, want 40", got)
		}
		sleep(50 * time.Millisecond)
		if v := a.value(attrLevel); v != 128 {
			t.Fatalf("value before the first step = %v, want 128", v)
		}
		sleep(50 * time.Millisecond)
		// 128 - 31.75/s * 0.1 s = 124.825
		if v := a.value(attrLevel); v != 125 {
			t.Fatalf("value at the first step = %v, want 125", v)
		}
		sleep(900 * time.Millisecond)
		// 128 - 31.75 = 96.25.
		if v, ok := a.appliedAt(1000); !ok || v != 96 {
			t.Errorf("value at 1 s = %v (%v), want 96", v, ok)
		}
		sleep(3000 * time.Millisecond)
		// matter.js reports 99 / 68 / 36 / 4 at each second: the values of
		// the steps 100 ms earlier, which its quieter report carries.
		for ms, want := range map[int64]float64{900: 99, 1900: 68, 2900: 36, 3900: 4} {
			if v, ok := a.appliedAt(ms); !ok || v != want {
				t.Errorf("value at %d ms = %v (%v), want %v (matter.js event)", ms, v, ok, want)
			}
		}
		if v, ok := a.appliedAt(4000); !ok || v != 1 {
			t.Errorf("value at 4 s = %v (%v), want the target 1", v, ok)
		}
		if a.engine.Active(attrLevel) || a.engine.RemainingTime() != 0 {
			t.Error("the transition is still running after it reached its target")
		}
		if got := a.reported(); !slices.Equal(got, []int{40, 0}) {
			t.Errorf("RemainingTime reports %v, want [40 0]", got)
		}
		if !slices.Equal(a.settled, []datatype.AttributeID{attrLevel}) {
			t.Errorf("settled %v, want [level]", a.settled)
		}
		// Nothing runs afterwards.
		n := len(a.applied)
		sleep(time.Hour)
		if len(a.applied) != n {
			t.Error("the engine applied a value after its transition ended")
		}
	})
}

// TestRemainingTimeReportsOnCommandChanges ports matter.js
// LevelControlServerTest.ts "emits RemainingTime with command changes":
// a second command whose remaining time differs from the reported one by
// one second or less is not reported, so 1→254 in 15 s twice reports
// [150 0].
func TestRemainingTimeReportsOnCommandChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		moveTo := func() {
			rate := (254 - a.value(attrLevel)) / 150 * 10
			if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: rate, Target: 254}); err != nil {
				t.Fatal(err)
			}
		}
		moveTo()
		sleep(5 * time.Second)
		moveTo()
		sleep(20 * time.Second)
		if got := a.reported(); !slices.Equal(got, []int{150, 0}) {
			t.Errorf("RemainingTime reports %v, want [150 0]", got)
		}
		if v := a.value(attrLevel); v != 254 {
			t.Errorf("level = %v, want 254", v)
		}
	})
}

// TestRemainingTimeReportsTCLVL23 is the RemainingTime half of
// TC-LVL-2.3 (src/python_testing/TC_LVL_2_3.py steps 16-23): 10 s, a new
// 15 s command after 5 s, then the end — three reports, ~100, ~150, 0.
func TestRemainingTimeReportsTCLVL23(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 254})
		start := func(tenths float64) {
			rate := (1 - a.value(attrLevel)) / tenths * 10
			if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: rate, Target: 1}); err != nil {
				t.Fatal(err)
			}
		}
		start(100)
		sleep(5 * time.Second)
		start(150)
		sleep(20 * time.Second)
		got := a.reported()
		if len(got) != 3 || got[0] < 95 || got[0] > 100 || got[1] < 145 || got[1] > 150 || got[2] != 0 {
			t.Errorf("RemainingTime reports %v, want [~100 ~150 0]", got)
		}
	})
}

// TestShortTransitionIsNotReported: a transition shorter than one second
// reports no RemainingTime, at its start (matter.js #begin,
// `remainingTime < 10`, Transitions.ts:332-336 at 2fc8945be) or at its end
// (#updateRemainingTime, Transitions.ts:354-356).
func TestShortTransitionIsNotReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 100})
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 200, Target: 200}); err != nil {
			t.Fatal(err)
		}
		if got := a.engine.RemainingTime(); got != 5 {
			t.Fatalf("RemainingTime = %d, want 5", got)
		}
		sleep(time.Second)
		if v := a.value(attrLevel); v != 200 {
			t.Fatalf("level = %v, want 200", v)
		}
		if got := a.reported(); len(got) != 0 {
			t.Errorf("RemainingTime reports %v, want none", got)
		}
		if !slices.Equal(a.settled, []datatype.AttributeID{attrLevel}) {
			t.Errorf("settled %v: the quieter report is still flushed at the end", a.settled)
		}
	})
}

// TestCancelReportsZero ports matter.js
// packages/node/test/behaviors/level-control/RemainingTimeTest.ts "reads
// zero and reports it when a stop ends the transition" and "reports
// nothing for a stop with no transition underway".
func TestCancelReportsZero(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		a.engine.CancelAll()
		if got := a.reported(); len(got) != 0 {
			t.Fatalf("a stop with nothing running reported %v", got)
		}
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 253.0 / 15, Target: 254}); err != nil {
			t.Fatal(err)
		}
		sleep(time.Second)
		a.engine.CancelAll()
		if got := a.reported(); !slices.Equal(got, []int{150, 0}) {
			t.Errorf("RemainingTime reports %v, want [150 0]", got)
		}
		at := a.value(attrLevel)
		if at <= 1 || at >= 254 {
			t.Errorf("level %v: a stop holds the value it had reached", at)
		}
		sleep(time.Minute)
		if a.value(attrLevel) != at || a.engine.RemainingTime() != 0 {
			t.Error("the transition went on after the stop")
		}
		// A cancel without names reports every configured property's value
		// at its conclusion, also with nothing running (Transitions.ts
		// cancel :550-551, conclusion :190-196 at 2fc8945be).
		if !slices.Equal(a.settled, []datatype.AttributeID{attrLevel, attrLevel}) {
			t.Errorf("settled %v, want [level level]: a stop flushes the quieter report", a.settled)
		}
	})
}

// TestCancelOneOfTwo: ending the longer of two transitions shortens the
// remaining time, which is reported when it changes by more than a second
// (matter.js Transitions.cancel with other transitions ongoing).
func TestCancelOneOfTwo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		props := []transition.Property{{Attribute: attrX, Max: 1000}, {Attribute: attrY, Max: 1000}}
		a := newAttr(true, props, map[datatype.AttributeID]float64{attrX: 0, attrY: 0})
		_ = a.engine.Start(transition.Transition{Attribute: attrX, Rate: 10, Target: 100}) // 10 s
		_ = a.engine.Start(transition.Transition{Attribute: attrY, Rate: 10, Target: 300}) // 30 s
		a.engine.Cancel(attrY)
		if got := a.reported(); !slices.Equal(got, []int{100, 300, 100}) {
			t.Errorf("RemainingTime reports %v, want [100 300 100]", got)
		}
		sleep(20 * time.Second)
		if got := a.reported(); !slices.Equal(got, []int{100, 300, 100, 0}) {
			t.Errorf("RemainingTime reports %v, want [100 300 100 0]", got)
		}
	})
}

// TestImmediate: a rate of 0, NaN or ±Inf (a TransitionTime of 0) and an
// engine that does not manage transitions apply the target at once,
// cropped to the bounds, without a RemainingTime report (matter.js
// Transitions #begin, its immediate branch).
func TestImmediate(t *testing.T) {
	for name, tc := range map[string]struct {
		manage bool
		rate   float64
		target float64
		want   float64
	}{
		"zero rate":           {true, 0, 60, 60},
		"NaN rate (0/0)":      {true, math.NaN(), 60, 60},
		"infinite rate (x/0)": {true, math.Inf(-1), 60, 60},
		"unmanaged":           {false, 5, 60, 60},
		"cropped to max":      {true, 0, 300, 254},
		"cropped to min":      {true, math.Inf(1), -5, 1},
		"Move up, no rate":    {true, 0, math.Inf(1), 254},
		"Move down, no rate":  {true, 0, math.Inf(-1), 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := newAttr(tc.manage, level, map[datatype.AttributeID]float64{attrLevel: 100})
				if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: tc.rate, Target: tc.target}); err != nil {
					t.Fatal(err)
				}
				if v := a.value(attrLevel); v != tc.want {
					t.Errorf("level = %v, want %v", v, tc.want)
				}
				if a.engine.Active(attrLevel) || a.engine.RemainingTime() != 0 || len(a.reported()) != 0 {
					t.Error("an immediate transition left something running or reported")
				}
			})
		})
	}
}

// TestBoundsAndNoTarget: a bounded property moves to the bound when its
// target lies beyond it, and a transition without a target does not start
// at the bound in its direction (matter.js #determineTargetValue and
// #begin).
func TestBoundsAndNoTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 250})
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 10, Target: math.Inf(1)}); err != nil {
			t.Fatal(err)
		}
		if got := a.engine.RemainingTime(); got != 4 {
			t.Errorf("RemainingTime towards +Inf = %d, want 4 (to 254)", got)
		}
		sleep(time.Second)
		if v := a.value(attrLevel); v != 254 || a.engine.Active(attrLevel) {
			t.Fatalf("level = %v, want 254 and done", v)
		}
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 10, NoTarget: true}); err != nil {
			t.Fatal(err)
		}
		if a.engine.Active(attrLevel) {
			t.Error("a move up started at the maximum")
		}
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: -100, Target: -40}); err != nil {
			t.Fatal(err)
		}
		sleep(5 * time.Second)
		if v := a.value(attrLevel); v != 1 {
			t.Errorf("level = %v, want the minimum 1", v)
		}
	})
}

// TestMaximumTransitionTime: TransitionTime 0xFFFE (the largest a
// MoveToLevel carries, 6553.4 s) runs gradually and reports it.
func TestMaximumTransitionTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 253.0 / 0xFFFE * 10, Target: 254}); err != nil {
			t.Fatal(err)
		}
		if got := a.reported(); !slices.Equal(got, []int{0xFFFE}) {
			t.Fatalf("RemainingTime reports %v, want [65534]", got)
		}
		sleep(10 * time.Second)
		if got := a.engine.RemainingTime(); got < 0xFFFE-101 || got > 0xFFFE-99 {
			t.Errorf("RemainingTime after 10 s = %d, want about %d", got, 0xFFFE-100)
		}
		_ = a.engine.Close(t.Context())
	})
}

// TestReplace: a new transition of the same property replaces the running
// one, and the property ends on the target of the new one.
func TestReplace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 10, Target: 254})
		sleep(time.Second)
		_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: -10, Target: 1})
		sleep(1500 * time.Millisecond)
		if v := a.value(attrLevel); v != 1 || a.engine.Active(attrLevel) {
			t.Errorf("level = %v, want the replacing transition's target 1", v)
		}
	})
}

// TestStopAllLeavesNoTimer: an engine after Close owns no timer — nothing
// is applied however long the clock runs.
func TestStopAllLeavesNoTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		props := []transition.Property{{Attribute: attrA, Max: 100, Cyclic: true}, {Attribute: attrB, Max: 100}}
		a := newAttr(true, props, map[datatype.AttributeID]float64{attrA: 0, attrB: 0})
		_ = a.engine.Start(transition.Transition{Attribute: attrA, Rate: 1, NoTarget: true}) // endless
		_ = a.engine.Start(transition.Transition{Attribute: attrB, Rate: 1, Target: 100})
		sleep(time.Second)
		_ = a.engine.Close(t.Context())
		a.mu.Lock()
		n := len(a.applied)
		a.mu.Unlock()
		sleep(24 * time.Hour)
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.applied) != n {
			t.Errorf("%d values applied after Close", len(a.applied)-n)
		}
		if len(a.reports) != 1 || len(a.settled) != 0 {
			t.Errorf("Close reported %v / settled %v; it ends without a report", a.reports, a.settled)
		}
	})
}

// TestApplyErrorAborts: a host that refuses a step ends the transition,
// as matter.js aborts on an unhandled error during a step.
func TestApplyErrorAborts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 10, Target: 254})
		sleep(time.Second)
		a.mu.Lock()
		a.applyErr = errors.New("device gone")
		a.mu.Unlock()
		sleep(time.Second)
		if a.engine.Active(attrLevel) {
			t.Error("the transition survived a failed step")
		}
		if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Target: 50}); err == nil {
			t.Error("an immediate transition swallowed Apply's error")
		}
	})
}

// TestCyclicHueDownwards ports matter.js
// packages/node/test/behaviors/color-control/ColorControlServerTest.ts
// "transitions cyclic hue downwards with correct events" (at 2fc8945be):
// hue 128 to 129 downwards in 6 s wraps through 0, covers 254 units with
// the default cyclic distance and ends on 129. matter.js's quieter events
// carry 90, 48, 5, 218, 176, 133 at each second (the values of the steps
// 100 ms earlier, on its mock clock).
func TestCyclicHueDownwards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		props := []transition.Property{{Attribute: attrHue, Min: 0, Max: 254, Cyclic: true}}
		a := newAttr(true, props, map[datatype.AttributeID]float64{attrHue: 128})
		rate := -254.0 / 60 * 10 // the way down from 128 to 129
		if err := a.engine.Start(transition.Transition{Attribute: attrHue, Rate: rate, Target: 129}); err != nil {
			t.Fatal(err)
		}
		if got := a.reported(); !slices.Equal(got, []int{60}) {
			t.Fatalf("RemainingTime reports %v, want [60]", got)
		}
		sleep(6 * time.Second)
		for ms, want := range map[int64]float64{900: 90, 1900: 48, 2900: 5, 3900: 218, 4900: 176, 5900: 133} {
			if v, ok := a.appliedAt(ms); !ok || v != want {
				t.Errorf("hue at %d ms = %v (%v), want %v (matter.js event)", ms, v, ok, want)
			}
		}
		if v, ok := a.appliedAt(6000); !ok || v != 129 {
			t.Errorf("hue at 6 s = %v (%v), want the target 129", v, ok)
		}
		if a.engine.Active(attrHue) {
			t.Error("the cyclic transition did not end")
		}
		if got := a.reported(); !slices.Equal(got, []int{60, 0}) {
			t.Errorf("RemainingTime reports %v, want [60 0]", got)
		}
	})
}

// TestCyclicEndless: a cyclic property without a target moves until it is
// stopped, wrapping, and reports no remaining time (a color loop).
func TestCyclicEndless(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		props := []transition.Property{{Attribute: attrHue, Min: 0, Max: 0xFFFF, Cyclic: true}}
		a := newAttr(true, props, map[datatype.AttributeID]float64{attrHue: 0xFF00})
		_ = a.engine.Start(transition.Transition{Attribute: attrHue, Rate: 0xFFFF / 25.0, NoTarget: true})
		if a.engine.RemainingTime() != 0 {
			t.Error("an endless transition reports a remaining time")
		}
		sleep(time.Minute)
		if !a.engine.Active(attrHue) {
			t.Fatal("the endless transition ended by itself")
		}
		a.mu.Lock()
		wrapped := false
		for i := 1; i < len(a.applied); i++ {
			wrapped = wrapped || a.applied[i].value < a.applied[i-1].value
		}
		a.mu.Unlock()
		if !wrapped {
			t.Error("the value never wrapped")
		}
		_ = a.engine.Close(t.Context())
	})
}

// TestDirectionalDistance pins matter.js
// Transitions.calculateCyclicDistance (Transitions.ts:125-134 at
// 2fc8945be), the default cyclic distance, on a range 0..100 that includes
// both bounds (101 values).
func TestDirectionalDistance(t *testing.T) {
	for _, tc := range []struct{ current, target, rate, want float64 }{
		{10, 20, 1, 10},
		{20, 10, 1, 101 - 10},
		{20, 10, -1, 10},
		{10, 20, -1, 101 - 10},
	} {
		if got := transition.DirectionalDistance(tc.current, tc.target, tc.rate, 0, 100); got != tc.want {
			t.Errorf("DirectionalDistance(%v, %v, %v) = %v, want %v", tc.current, tc.target, tc.rate, got, tc.want)
		}
	}
}

// TestConcurrentCommands drives an engine from several goroutines while
// it steps; run with -race.
func TestConcurrentCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				for j := range 20 {
					switch (i + j) % 4 {
					case 0:
						_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 50, Target: 254})
					case 1:
						_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: -50, Target: 1})
					case 2:
						a.engine.CancelAll()
					default:
						_ = a.engine.RemainingTime()
					}
					time.Sleep(70 * time.Millisecond)
				}
			})
		}
		wg.Wait()
		_ = a.engine.Close(t.Context())
	})
}

// TestStopFinishAndEdgeCases covers the remaining entry points: Stop ends
// a transition silently, Finish / FinishAll end it as completed (matter.js
// Transitions.stop / finish), an unknown current value or a value already
// at its target starts nothing, and an engine without the
// RemainingTimeChanged and Settled callbacks runs without a panic.
func TestStopFinishAndEdgeCases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		props := []transition.Property{{Attribute: attrX, Max: 100}, {Attribute: attrY, Max: 100}, {Attribute: attrHue, Max: 99, Cyclic: true}}
		a := newAttr(true, props, map[datatype.AttributeID]float64{attrX: 0, attrY: 0, attrHue: 90})

		_ = a.engine.Start(transition.Transition{Attribute: attrX, Rate: 1, Target: 50})
		a.engine.Stop(attrX)
		if a.engine.Active(attrX) || len(a.settled) != 0 {
			t.Error("Stop reported or left the transition running")
		}

		_ = a.engine.Start(transition.Transition{Attribute: attrX, Rate: 1, Target: 50})
		_ = a.engine.Start(transition.Transition{Attribute: attrY, Rate: 1, Target: 60})
		a.engine.Finish(attrX)
		if a.engine.Active(attrX) || !a.engine.Active(attrY) {
			t.Error("Finish(x) did not end x alone")
		}
		a.engine.FinishAll()
		if a.engine.Active(attrY) || !slices.Equal(a.settled, []datatype.AttributeID{attrX, attrY}) {
			t.Errorf("FinishAll left y running or settled %v", a.settled)
		}
		if got := a.reported(); !slices.Equal(got, []int{500, 600, 0}) {
			t.Errorf("RemainingTime reports %v, want [500 600 0]", got)
		}

		// The default cyclic distance: 90 up to 10 on the wheel 0..99 runs
		// 20 units (matter.js calculateCyclicDistance), 2 s at 10/s.
		_ = a.engine.Start(transition.Transition{Attribute: attrHue, Rate: 10, Target: 10})
		if got := a.engine.RemainingTime(); got != 20 {
			t.Errorf("cyclic RemainingTime = %d, want 20", got)
		}
		sleep(10 * time.Second)
		if v := a.value(attrHue); v != 10 {
			t.Errorf("h = %v, want 10", v)
		}

		// Already at the target; and a null value cannot step.
		_ = a.engine.Start(transition.Transition{Attribute: attrHue, Rate: 10, Target: 10})
		a.mu.Lock()
		a.known[attrX] = false
		a.mu.Unlock()
		_ = a.engine.Start(transition.Transition{Attribute: attrX, Rate: 1, Target: 50})
		if a.engine.Active(attrHue) || a.engine.Active(attrX) {
			t.Error("a transition started at its target, or from a null value")
		}
		// A null value is still set by an immediate transition.
		_ = a.engine.Start(transition.Transition{Attribute: attrX, Target: 7})
		if v := a.value(attrX); v != 7 {
			t.Errorf("x = %v, want 7", v)
		}

		quiet := transition.New(transition.Config{
			Manage:     true,
			Properties: []transition.Property{{Attribute: attrB, Max: 10}},
			Read:       func(datatype.AttributeID) (float64, bool) { return 0, true },
			Apply:      func([]transition.Change) error { return nil },
		})
		_ = quiet.Start(transition.Transition{Attribute: attrB, Rate: 10, Target: 10})
		quiet.CancelAll()
		_ = quiet.Start(transition.Transition{Attribute: attrB, Rate: 10, NoTarget: true})
		sleep(2 * time.Second)
		_ = quiet.Close(t.Context())
	})
}

// TestAddWithOverflow is matter.js addValueWithOverflow
// (packages/general/src/util/Number.ts:62-65 at 2fc8945be): a modulo over
// a range that includes both bounds, so one above the maximum is the
// minimum. The last six cases are those of matter.js
// packages/general/test/util/NumberTest.ts "addValueWithOverflow" that
// wrap.
func TestAddWithOverflow(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ value, add, min, max, want float64 }{
		{10, -20, 0, 254, 245},
		{250, 10, 0, 254, 5},
		{100, 54, 0, 254, 154}, // inside
		{0, 254, 0, 254, 254},  // at the bound
		{8, 5, 0, 10, 2},
		{2, -5, 0, 10, 8},
		{254, 1, 0, 254, 0},  // "continues from the minimum one above the maximum"
		{0, -1, 0, 254, 254}, // "continues from the maximum one below the minimum"
		{9, 3, 5, 10, 6},     // "wraps a range that does not start at zero"
		{3, -24, 0, 10, 1},   // "wraps more than one full range"
	} {
		if got := transition.AddWithOverflow(v.value, v.add, v.min, v.max); got != v.want {
			t.Errorf("AddWithOverflow(%v, %v, %v, %v) = %v, want %v", v.value, v.add, v.min, v.max, got, v.want)
		}
	}
}

var xy = []transition.Property{{Attribute: attrX, Min: 0, Max: 0xFEFF}, {Attribute: attrY, Min: 0, Max: 0xFEFF}}

// TestStartAppliesOneCommandTogether: the transitions of one command
// started as one — matter.js starts them inside the command's transaction
// (moveToColorLogic, ColorControlServer.ts:857-861 at 2fc8945be), so the
// immediate ones reach the state in one commit; a step applies every
// property together (Transitions.ts:755-803). Issue #84.
func TestStartAppliesOneCommandTogether(t *testing.T) {
	t.Run("immediate: one Apply with both values", func(t *testing.T) {
		a := newAttr(false, xy, map[datatype.AttributeID]float64{attrX: 13102, attrY: 22196})
		if err := a.engine.Start(
			transition.Transition{Attribute: attrX, Rate: 1, Target: 45914},
			transition.Transition{Attribute: attrY, Rate: 1, Target: 19615},
		); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.applies != 1 || len(a.applied) != 2 {
			t.Fatalf("Apply calls = %d with %d changes, want 1 call with 2", a.applies, len(a.applied))
		}
		if a.values[attrX] != 45914 || a.values[attrY] != 19615 {
			t.Errorf("values = %v", a.values)
		}
	})
	t.Run("one already at its target: one Apply with the other", func(t *testing.T) {
		a := newAttr(false, xy, map[datatype.AttributeID]float64{attrX: 45914, attrY: 22196})
		if err := a.engine.Start(
			transition.Transition{Attribute: attrX, Rate: 1, Target: 45914},
			transition.Transition{Attribute: attrY, Rate: 1, Target: 19615},
		); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.applies != 1 || len(a.applied) != 1 || a.applied[0].id != attrY {
			t.Fatalf("applies = %d, applied = %v", a.applies, a.applied)
		}
	})
	t.Run("nothing to do: no Apply", func(t *testing.T) {
		a := newAttr(false, xy, map[datatype.AttributeID]float64{attrX: 1, attrY: 2})
		if err := a.engine.Start(transition.Transition{Attribute: attrX, Rate: 1, Target: 1}); err != nil {
			t.Fatal(err)
		}
		if a.applies != 0 {
			t.Fatalf("applies = %d", a.applies)
		}
	})
	t.Run("gradual: both run and each step applies both", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a := newAttr(true, xy, map[datatype.AttributeID]float64{attrX: 0, attrY: 0})
			if err := a.engine.Start(
				transition.Transition{Attribute: attrX, Rate: 1000, Target: 1000},
				transition.Transition{Attribute: attrY, Rate: 2000, Target: 2000},
			); err != nil {
				t.Fatal(err)
			}
			if !a.engine.Active(attrX) || !a.engine.Active(attrY) {
				t.Fatal("both transitions should run")
			}
			sleep(100 * time.Millisecond)
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.applies != 1 || len(a.applied) != 2 {
				t.Fatalf("after one step: Apply calls = %d with %d changes, want 1 with 2", a.applies, len(a.applied))
			}
		})
	})
	t.Run("Apply error is returned", func(t *testing.T) {
		a := newAttr(false, xy, map[datatype.AttributeID]float64{attrX: 0, attrY: 0})
		a.applyErr = errors.New("refused")
		if err := a.engine.Start(transition.Transition{Attribute: attrX, Rate: 1, Target: 5}); !errors.Is(err, a.applyErr) {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestReplaceWithoutAGradualTransitionEndsAsACancel: a command that ends a
// running transition without starting a gradual one — an immediate move,
// or one already at its target — reports at its conclusion the name's
// value and then RemainingTime 0 (matter.js Transitions.start,
// Transitions.ts:150-173, #reportCommandEnd :215-221 at 2fc8945be).
// connectedhomeip forces RemainingTime 0 too, but before it sets the new
// level (StopTransition, LevelControlCluster.cpp:731-735, called at :351
// ahead of SetCurrentLevel at :388, at 043d5633).
func TestReplaceWithoutAGradualTransitionEndsAsACancel(t *testing.T) {
	for name, next := range map[string]transition.Transition{
		"immediate":         {Attribute: attrLevel, Target: 50},
		"at its target now": {Attribute: attrLevel, Rate: 10, TargetFrom: func(current float64) float64 { return current }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
				if err := a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 253.0 / 15, Target: 254}); err != nil {
					t.Fatal(err)
				}
				sleep(time.Second)
				if err := a.engine.Start(next); err != nil {
					t.Fatal(err)
				}
				if got := a.reported(); !slices.Equal(got, []int{150, 0}) {
					t.Errorf("RemainingTime reports %v, want [150 0]", got)
				}
				a.mu.Lock()
				settled := slices.Clone(a.settled)
				a.mu.Unlock()
				if !slices.Equal(settled, []datatype.AttributeID{attrLevel}) {
					t.Errorf("settled %v, want [level]", settled)
				}
				if a.engine.Active(attrLevel) {
					t.Error("the replaced transition still runs")
				}
			})
		})
	}
	// A replace by a gradual transition reports its own RemainingTime and
	// settles nothing.
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 253.0 / 15, Target: 254})
		sleep(time.Second)
		_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: -253.0 / 30, Target: 1})
		a.mu.Lock()
		settled := slices.Clone(a.settled)
		a.mu.Unlock()
		if len(settled) != 0 {
			t.Errorf("a gradual replace settled %v", settled)
		}
		if got := a.reported(); len(got) != 2 || got[1] == 0 {
			t.Errorf("RemainingTime reports %v, want the new transition's", got)
		}
	})
}

// TestApplyErrorEndsAsACancel: a step the host refuses ends the running
// transition — Settled called, RemainingTime 0 reported — so a
// subscriber holds no RemainingTime above 0 for a transition that no
// longer runs. Ahead of matter.js, whose step error removes the
// transitions without a report (Transitions.ts:856-868, #remove :447-460
// at 2fc8945be; BD-Matter-Transition-StepErrorEndsAsCancel).
func TestApplyErrorEndsAsACancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAttr(true, level, map[datatype.AttributeID]float64{attrLevel: 1})
		_ = a.engine.Start(transition.Transition{Attribute: attrLevel, Rate: 253.0 / 15, Target: 254})
		sleep(time.Second)
		a.mu.Lock()
		a.applyErr = errors.New("device gone")
		a.mu.Unlock()
		sleep(time.Second)
		if got := a.reported(); !slices.Equal(got, []int{150, 0}) {
			t.Errorf("RemainingTime reports %v, want [150 0]", got)
		}
		a.mu.Lock()
		settled := slices.Clone(a.settled)
		a.mu.Unlock()
		if !slices.Equal(settled, []datatype.AttributeID{attrLevel}) {
			t.Errorf("settled %v, want [level]", settled)
		}
		if a.engine.Active(attrLevel) || a.engine.RemainingTime() != 0 {
			t.Error("the transition survived a failed step")
		}
	})
}
