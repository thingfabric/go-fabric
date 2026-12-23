// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package transition_test

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/datatype"
)

// markEngine is a managed engine over one "level" property that counts
// the RemainingTime reports and runs onApply inside Apply.
type markEngine struct {
	mu      sync.Mutex
	value   float64
	reports int
	onApply func()
	e       *transition.Engine
}

func newMarkEngine() *markEngine {
	m := &markEngine{value: 10}
	m.e = transition.New(transition.Config{
		Manage:     true,
		Properties: level,
		Read: func(datatype.AttributeID) (float64, bool) {
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.value, true
		},
		Apply: func(cs []transition.Change) error {
			m.mu.Lock()
			for _, c := range cs {
				m.value = c.Value
			}
			f := m.onApply
			m.mu.Unlock()
			if f != nil {
				f()
			}
			return nil
		},
		RemainingTimeChanged: func() {
			m.mu.Lock()
			m.reports++
			m.mu.Unlock()
		},
	})
	return m
}

func (m *markEngine) reported() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reports
}

// TestCancelAllAt: a cancel requested at a mark and carried out later ends
// what ran at the mark — CancelAll where nothing started since — and
// neither a transition a later command started nor anything after Close;
// prepare runs only when the cancel does something (opus review F1, F4).
func TestCancelAllAt(t *testing.T) {
	gradual := func(target float64) transition.Transition {
		return transition.Transition{Attribute: attrLevel, Rate: 10, Target: target}
	}
	t.Run("nothing started since: CancelAll", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := newMarkEngine()
			if err := m.e.Start(gradual(200)); err != nil {
				t.Fatal(err)
			}
			at := m.e.Mark()
			prepared := 0
			m.e.CancelAllAt(at, func() { prepared++ })
			if m.e.Active(attrLevel) || m.e.RemainingTime() != 0 || prepared != 1 {
				t.Errorf("active %v remaining %d prepared %d, want the transition cancelled once", m.e.Active(attrLevel), m.e.RemainingTime(), prepared)
			}
		})
	})
	t.Run("a later command's transition survives", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := newMarkEngine()
			if err := m.e.Start(gradual(200)); err != nil {
				t.Fatal(err)
			}
			at := m.e.Mark()
			sleep(time.Second)
			if err := m.e.Start(gradual(250)); err != nil {
				t.Fatal(err)
			}
			before := m.e.RemainingTime()
			prepared := 0
			m.e.CancelAllAt(at, func() { prepared++ })
			if !m.e.Active(attrLevel) || m.e.RemainingTime() != before || prepared != 0 {
				t.Errorf("active %v remaining %d (was %d) prepared %d, want the later transition untouched", m.e.Active(attrLevel), m.e.RemainingTime(), before, prepared)
			}
		})
	})
	t.Run("an immediate command since: nothing runs, nothing is reported", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := newMarkEngine()
			at := m.e.Mark()
			if err := m.e.Start(transition.Transition{Attribute: attrLevel, Target: 50}); err != nil {
				t.Fatal(err)
			}
			n := m.reported()
			prepared := 0
			m.e.CancelAllAt(at, func() { prepared++ })
			if m.reported() != n || prepared != 0 {
				t.Errorf("reports %d → %d, prepared %d; want none", n, m.reported(), prepared)
			}
		})
	})
	t.Run("after Close nothing is reported", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := newMarkEngine()
			if err := m.e.Start(gradual(200)); err != nil {
				t.Fatal(err)
			}
			at := m.e.Mark()
			m.e.Close()
			n := m.reported()
			m.e.CancelAllAt(at, nil)
			if m.reported() != n {
				t.Errorf("a cancel at a mark before Close reported RemainingTime (%d → %d reports)", n, m.reported())
			}
		})
	})
	t.Run("TryCancelAllAt does not wait for a running operation", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := newMarkEngine()
			if err := m.e.Start(gradual(200)); err != nil {
				t.Fatal(err)
			}
			at := m.e.Mark()
			tried, ok := false, true
			m.mu.Lock()
			m.onApply = func() {
				m.mu.Lock()
				m.onApply = nil
				m.mu.Unlock()
				tried, ok = true, m.e.TryCancelAllAt(at, nil) // inside the step's operation
			}
			m.mu.Unlock()
			sleep(time.Second)
			if !tried || ok || !m.e.Active(attrLevel) {
				t.Fatalf("tried %v ok %v active %v: want false from inside a step, the transition running", tried, ok, m.e.Active(attrLevel))
			}
			if !m.e.TryCancelAllAt(at, nil) || m.e.Active(attrLevel) {
				t.Error("TryCancelAllAt on a free engine did not cancel")
			}
		})
	})
	t.Run("a command's CancelAll reports at its conclusion", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := newMarkEngine()
			if err := m.e.Start(gradual(200)); err != nil {
				t.Fatal(err)
			}
			n := m.reported()
			c := m.e.Command()
			c.CancelAll()
			if m.e.Active(attrLevel) || m.reported() != n {
				t.Fatalf("active %v, reports %d → %d before the conclusion; want ended, none yet", m.e.Active(attrLevel), n, m.reported())
			}
			c.Conclude()
			if m.reported() != n+1 || m.e.RemainingTime() != 0 {
				t.Errorf("reports %d → %d, remaining %d after the conclusion; want RemainingTime 0 reported once", n, m.reported(), m.e.RemainingTime())
			}
		})
	})
}
