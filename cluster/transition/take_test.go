// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package transition

import (
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
)

// TestTakeDecidesOnTheTransitionThatRuns: a target that is not taken leaves the
// transition of its property running, and nothing is reported of it; one that is taken
// ends it. Take is asked for a value the property has as well, and never for a
// transition over time.
func TestTakeDecidesOnTheTransitionThatRuns(t *testing.T) {
	t.Parallel()
	const attr = datatype.AttributeID(1)
	clk := clocktest.New(time.Unix(1000, 0))
	value, reports := 0.0, 0
	e := New(Config{
		Manage: true, Clock: clk,
		Properties: []Property{{Attribute: attr, Min: 0, Max: 254}},
		Read:       func(datatype.AttributeID) (float64, bool) { return value, true },
		Apply: func(changes []Change) error {
			value = changes[0].Value
			return nil
		},
		RemainingTimeChanged: func() { reports++ },
		Settled:              func(datatype.AttributeID) { reports++ },
	})
	var asked []float64
	refused := errors.New("refused")
	var answer error
	take := func(v float64) error {
		asked = append(asked, v)
		if !e.Active(attr) {
			t.Error("the transition ended before its successor was taken")
		}
		if answer == nil {
			value = v
		}
		return answer
	}
	if err := e.Start(Transition{Attribute: attr, Rate: 10, Target: 100, Take: take}); err != nil || len(asked) != 0 {
		t.Fatalf("a transition over time: %v, asked %v", err, asked)
	}
	clk.Advance(time.Second)
	left := e.RemainingTime()
	reports, answer = 0, refused
	for _, target := range []float64{50, value} {
		if err := e.Start(Transition{Attribute: attr, Target: target, Take: take}); !errors.Is(err, refused) {
			t.Errorf("to %v: %v, want the refusal", target, err)
		}
	}
	func() {
		defer func() { _ = recover() }()
		_ = e.Start(Transition{Attribute: attr, Target: 50, Take: func(float64) error { panic("broken") }})
	}()
	if !e.Active(attr) || e.RemainingTime() != left || reports != 0 {
		t.Errorf("running %t, %d left, %d reports; want it running with %d and none", e.Active(attr), e.RemainingTime(), reports, left)
	}
	before := value
	clk.Advance(time.Second)
	if value <= before {
		t.Errorf("at %v a second later, want more than %v", value, before)
	}
	answer = nil
	if err := e.Start(Transition{Attribute: attr, Target: 50, Take: take}); err != nil || e.Active(attr) || value != 50 {
		t.Errorf("taken: %v, running %t at %v, want it ended at 50", err, e.Active(attr), value)
	}
	if want := []float64{50, before, 50}; !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
}
