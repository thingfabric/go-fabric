// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package transition_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/datatype"
)

// journal is an engine whose callbacks write one ordered log: "settle:x",
// "end:x" (an OnEnd hook), "time:n" (a RemainingTime report) and
// "apply:x=v".
type journal struct {
	mu      sync.Mutex
	values  map[datatype.AttributeID]float64
	log     []string
	applied map[int64]map[datatype.AttributeID]float64
	start   time.Time
	fail    bool
	engine  *transition.Engine
}

func newJournal(props []transition.Property, values map[datatype.AttributeID]float64) *journal {
	j := &journal{values: values, applied: map[int64]map[datatype.AttributeID]float64{}, start: time.Now()}
	j.engine = transition.New(transition.Config{
		Manage:     true,
		Properties: props,
		Read: func(id datatype.AttributeID) (float64, bool) {
			j.mu.Lock()
			defer j.mu.Unlock()
			v, ok := j.values[id]
			return v, ok
		},
		Apply: func(changes []transition.Change) error {
			j.mu.Lock()
			defer j.mu.Unlock()
			if j.fail {
				return errors.New("refused")
			}
			ms := time.Since(j.start).Milliseconds()
			for _, c := range changes {
				j.values[c.Attribute] = c.Value
				if j.applied[ms] == nil {
					j.applied[ms] = map[datatype.AttributeID]float64{}
				}
				j.applied[ms][c.Attribute] = c.Value
			}
			return nil
		},
		RemainingTimeChanged: func() { j.add(fmt.Sprintf("time:%d", j.engine.RemainingTime())) },
		Settled:              func(id datatype.AttributeID) { j.add("settle:" + names[id]) },
	})
	return j
}

func (j *journal) add(entry string) {
	j.mu.Lock()
	j.log = append(j.log, entry)
	j.mu.Unlock()
}

func (j *journal) hook(name string) func() { return func() { j.add("end:" + name) } }

func (j *journal) entries() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.log)
}

func (j *journal) reset() {
	j.mu.Lock()
	j.log = nil
	j.mu.Unlock()
}

// names are the attributes' names in the log.
var names = map[datatype.AttributeID]string{attrA: "a", attrB: "b", attrHue: "hue"}

var twoLevels = []transition.Property{{Attribute: attrA, Min: 0, Max: 254}, {Attribute: attrB, Min: 0, Max: 254}}

// TestOnEndRunsAtEveryEnd pins the table of matter.js Transition.onEnd
// (Transitions.ts:1104-1122 at 2fc8945be): after the value when the target
// is reached; at the conclusion of a cancelling or replacing command,
// after the values and before RemainingTime; before Stop returns; never on
// Close or a failing step.
func TestOnEndRunsAtEveryEnd(t *testing.T) {
	t.Run("reached", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 20, OnEnd: j.hook("a")})
			sleep(3 * time.Second)
			if got, want := j.entries(), []string{"time:20", "settle:a", "end:a", "time:0"}; !slices.Equal(got, want) {
				t.Errorf("log %v, want %v", got, want)
			}
		})
	})
	t.Run("cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200, OnEnd: j.hook("a")})
			sleep(time.Second)
			j.reset()
			j.engine.Cancel(attrA)
			if got, want := j.entries(), []string{"settle:a", "end:a", "time:0"}; !slices.Equal(got, want) {
				t.Errorf("log %v, want %v", got, want)
			}
		})
	})
	t.Run("replaced without a gradual transition", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200, OnEnd: j.hook("a")})
			sleep(time.Second)
			j.reset()
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Target: 50})
			if got, want := j.entries(), []string{"settle:a", "end:a", "time:0"}; !slices.Equal(got, want) {
				t.Errorf("log %v, want %v", got, want)
			}
		})
	})
	t.Run("replaced by a gradual transition with its own hook", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200, OnEnd: j.hook("old")})
			sleep(time.Second)
			j.reset()
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 1, Target: 200, OnEnd: j.hook("new")})
			if got := j.entries(); slices.Contains(got, "end:old") || slices.Contains(got, "settle:a") {
				t.Errorf("log %v: the replacement continues the movement, no end", got)
			}
		})
	})
	t.Run("replaced by a gradual transition without a hook", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200, OnEnd: j.hook("old")})
			sleep(time.Second)
			j.reset()
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 1, Target: 200})
			if got := j.entries(); !slices.Contains(got, "end:old") || slices.Contains(got, "settle:a") {
				t.Errorf("log %v: the replaced hook runs, the value is not settled", got)
			}
		})
	})
	t.Run("stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200, OnEnd: j.hook("a")})
			j.reset()
			j.engine.Stop(attrA)
			if got, want := j.entries(), []string{"end:a"}; !slices.Equal(got, want) {
				t.Errorf("log %v, want %v", got, want)
			}
		})
	})
	t.Run("close and step error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0, attrB: 0})
			_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200, OnEnd: j.hook("a")})
			_ = j.engine.Close(t.Context())
			_ = j.engine.Start(transition.Transition{Attribute: attrB, Rate: 10, Target: 200, OnEnd: j.hook("b")})
			j.mu.Lock()
			j.fail = true
			j.mu.Unlock()
			sleep(time.Second)
			if got := j.entries(); slices.Contains(got, "end:a") || slices.Contains(got, "end:b") {
				t.Errorf("log %v: Close and a failing step run no hook", got)
			}
		})
	})
}

// TestCommandReportsItsEndsOnce ports the meaning of matter.js
// ColorControlServerTest.ts "reports zero once where StopMoveStep ends
// several transitions" and "reports the end of level and hue transitions
// that one transaction replaces" onto the engine: the ends of one
// command's operations are reported at its conclusion, the values first,
// RemainingTime once (Transitions.ts #commandEndOf :178-207 at 2fc8945be).
func TestCommandReportsItsEndsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0, attrB: 0})
		_ = j.engine.Start(
			transition.Transition{Attribute: attrA, Rate: 10, Target: 200},
			transition.Transition{Attribute: attrB, Rate: 10, Target: 100},
		)
		sleep(time.Second)
		j.reset()
		cmd := j.engine.Command()
		cmd.Cancel(attrA)
		cmd.Cancel(attrB)
		if got := j.entries(); len(got) != 0 {
			t.Fatalf("log %v before the conclusion", got)
		}
		cmd.Conclude()
		if got, want := j.entries(), []string{"settle:a", "settle:b", "time:0"}; !slices.Equal(got, want) {
			t.Errorf("log %v, want %v", got, want)
		}
	})
	// A cancel of one axis and a gradual start of the other in one command
	// reports the new remaining time once, not 0 in between (matter.js
	// MoveColor holding an idle axis, #moveXy and #holdAxis,
	// ColorControlServer.ts:968-983 at 2fc8945be).
	synctest.Test(t, func(t *testing.T) {
		j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0, attrB: 0})
		_ = j.engine.Start(transition.Transition{Attribute: attrB, Rate: 10, Target: 200})
		sleep(time.Second)
		j.reset()
		cmd := j.engine.Command()
		cmd.Cancel(attrB)
		_ = cmd.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 250})
		cmd.Conclude()
		if got, want := j.entries(), []string{"time:250", "settle:b"}; !slices.Equal(got, want) {
			t.Errorf("log %v, want %v", got, want)
		}
	})
}

// TestCancelAllSettlesInTheOrderOfTheConfiguration: a cancel of everything
// settles the configured properties in their order, whichever of them move
// (matter.js cancel without names walks #config.properties first,
// Transitions.ts:550-551 at 2fc8945be).
func TestCancelAllSettlesInTheOrderOfTheConfiguration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		props := []transition.Property{{Attribute: attrB, Max: 254}, {Attribute: attrA, Max: 254}}
		j := newJournal(props, map[datatype.AttributeID]float64{attrA: 0, attrB: 0})
		_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200})
		sleep(time.Second)
		j.reset()
		j.engine.CancelAll()
		if got, want := j.entries(), []string{"settle:b", "settle:a", "time:0"}; !slices.Equal(got, want) {
			t.Errorf("log %v, want %v", got, want)
		}
	})
}

// TestLastStepLandsAtTheEnd ports matter.js ColorControlServerTest.ts
// "runs a transition to the hue minimum for the requested time" and
// LevelControlServerTest.ts "takes the requested time moving up" by
// meaning: the step timer comes earlier where a transition reaches its
// end before the next interval, so the transition ends at its transition
// time, not on the next interval (#scheduleStep, #nextStepDelay
// Transitions.ts:401-426 at 2fc8945be).
func TestLastStepLandsAtTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
		// 25 units at 100/s: 250 ms.
		_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 100, Target: 25})
		sleep(time.Second)
		j.mu.Lock()
		defer j.mu.Unlock()
		for _, ms := range []int64{100, 200, 250} {
			if _, ok := j.applied[ms]; !ok {
				t.Errorf("no step at %d ms (steps %v)", ms, j.applied)
			}
		}
		if got := j.applied[250][attrA]; got != 25 {
			t.Errorf("value at 250 ms = %v, want the target 25", got)
		}
		if len(j.applied) != 3 {
			t.Errorf("steps %v, want three", j.applied)
		}
	})
}

// TestCyclicWithoutTargetStartsAtItsBound: a cyclic property without a
// target moves up from its maximum and wraps to its minimum — matter.js
// applies the bound check to bounded properties only (`!cyclic &&`,
// Transitions.ts:292-296 at 2fc8945be; #5074).
func TestCyclicWithoutTargetStartsAtItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		props := []transition.Property{{Attribute: attrHue, Min: 0, Max: 254, Cyclic: true}}
		j := newJournal(props, map[datatype.AttributeID]float64{attrHue: 254})
		_ = j.engine.Start(transition.Transition{Attribute: attrHue, Rate: 10, NoTarget: true})
		sleep(100 * time.Millisecond)
		j.mu.Lock()
		got := j.values[attrHue]
		j.mu.Unlock()
		// 254 + 1 wraps to the minimum.
		if got != 0 {
			t.Errorf("hue after one step from 254 up = %v, want 0", got)
		}
		_ = j.engine.Close(t.Context())
	})
}

// TestZeroAfterAShortTransitionWhereSomethingWasReported: RemainingTime 0 is
// reported once nothing steps wherever the last reported value is above 0,
// also at the end of a transition shorter than one second (matter.js
// #reportEndIfNoStepsLeft Transitions.ts:487-492;
// suppressReportingRemainingTimeOnFinish is no longer read, :1171-1174 at
// 2fc8945be).
func TestZeroAfterAShortTransitionWhereSomethingWasReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		j := newJournal(twoLevels, map[datatype.AttributeID]float64{attrA: 0})
		_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 200})
		sleep(time.Second)
		// A gradual replacement of half a second: its start is not
		// reported, its end is.
		_ = j.engine.Start(transition.Transition{Attribute: attrA, Rate: 10, Target: 15})
		sleep(time.Second)
		if got, want := j.entries(), []string{"time:200", "settle:a", "time:0"}; !slices.Equal(got, want) {
			t.Errorf("log %v, want %v", got, want)
		}
	})
}
