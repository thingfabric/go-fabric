// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package transition_test

import (
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/transition"
)

// TestAPanicOfAStepEndsTheTransitions: a panic below Apply during a step
// ends the transitions as a refused step does — RemainingTime 0 is
// reported — and the engine runs the next one.
func TestAPanicOfAStepEndsTheTransitions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newMarkEngine()
		attr := level[0].Attribute
		m.e.Start(transition.Transition{Attribute: attr, Rate: 10, Target: 200})
		m.mu.Lock()
		m.onApply = func() { panic("the lamp's driver") }
		m.mu.Unlock()
		before := m.reported()
		time.Sleep(time.Second)
		synctest.Wait()
		if m.e.Active(attr) || m.e.RemainingTime() != 0 || m.reported() != before+1 {
			t.Fatalf("active %v, RemainingTime %d, %d reports; want an ended transition and one report", m.e.Active(attr), m.e.RemainingTime(), m.reported()-before)
		}
		m.mu.Lock()
		m.onApply = nil
		m.mu.Unlock()
		m.e.Start(transition.Transition{Attribute: attr, Rate: 100, Target: 200})
		time.Sleep(5 * time.Second)
		synctest.Wait()
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.value != 200 {
			t.Fatalf("the next transition ended at %v, want 200", m.value)
		}
	})
}
