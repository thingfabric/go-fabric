// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package transition

import (
	"math"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// movement is one gradual transition: a value on its way to its end. It
// knows no engine, clock or callback; the engine tells it the time.
type movement struct {
	attr datatype.AttributeID
	prop Property

	value     float64 // unrounded
	perMs     float64 // signed, never 0
	steppedAt time.Time

	// ends says that the movement has an end, the value end. Only a cyclic
	// one without a target has none.
	ends bool
	end  float64
	// left is the distance a cyclic movement still covers to its end; a
	// bounded one has it from value and end.
	left float64

	onStep func(value float64)
	onEnd  func()
	// seq is the engine's mark when the movement started ([Mark]).
	seq uint64
}

// newMovement is the movement t starts at current, or nil when there is
// nothing to cover.
//
// A cyclic property with a target covers the distance its direction
// implies; without one it turns until stopped, its bounds included. A
// bounded property ends at its target, or at the bound in the direction of
// travel when it has none or the target lies beyond that bound; at that
// bound already it does not move (matter.js Transitions.ts:277-296,
// :880-905 at effbe2151).
func newMovement(t Transition, prop Property, current float64, now time.Time) *movement {
	m := &movement{
		attr: t.Attribute, prop: prop,
		value: current, perMs: t.Rate / 1000, steppedAt: now,
		ends: !t.NoTarget, end: t.Target,
		onStep: t.OnStep, onEnd: t.OnEnd,
	}
	if prop.Cyclic {
		if !m.ends {
			return m
		}
		if t.CyclicDistance != nil {
			m.left = math.Abs(t.CyclicDistance(current, t.Target))
		} else {
			m.left = math.Abs(DirectionalDistance(current, t.Target, t.Rate, prop.Min, prop.Max))
		}
		if m.left == 0 {
			return nil
		}
		return m
	}
	bound, beyond := prop.Max, t.Target > prop.Max
	if m.perMs < 0 {
		bound, beyond = prop.Min, t.Target < prop.Min
	}
	if current == bound {
		return nil
	}
	if t.NoTarget || beyond {
		m.ends, m.end = true, bound
	}
	return m
}

// advance moves the value to now and reports whether it reached the end. A
// remainder the rate covers in under half a millisecond is taken for the
// rounding of the steps (matter.js step, reachTolerance).
func (m *movement) advance(now time.Time) (done bool) {
	change := m.perMs * m.millisSince(now)
	m.steppedAt = now
	tolerance := math.Abs(m.perMs) / 2
	switch {
	case m.prop.Cyclic:
		m.value = AddWithOverflow(m.value, change, m.prop.Min, m.prop.Max)
		if m.ends {
			m.left -= math.Abs(change)
			done = m.left <= tolerance
		}
	case m.perMs < 0:
		m.value = m.crop(m.value + change)
		done = m.value <= m.end+tolerance
	default:
		m.value = m.crop(m.value + change)
		done = m.value >= m.end-tolerance
	}
	if done {
		m.value, m.left = m.end, 0
	}
	return done
}

func (m *movement) crop(v float64) float64 { return min(max(v, m.prop.Min), m.prop.Max) }

// rounded is the value the attribute takes.
func (m *movement) rounded() float64 {
	v := jsRound(m.value)
	if m.prop.Cyclic {
		v = AddWithOverflow(v, 0, m.prop.Min, m.prop.Max)
	}
	return v
}

// millisLeft is the time the movement still takes, counted from its last
// step; ok is false when it has no end.
func (m *movement) millisLeft() (ms float64, ok bool) {
	distance := m.left
	if !m.prop.Cyclic {
		distance = m.value - m.end
	}
	return math.Abs(distance / m.perMs), m.ends
}

// millisSince is the time from the last step to now.
func (m *movement) millisSince(now time.Time) float64 {
	return float64(now.Sub(m.steppedAt)) / float64(time.Millisecond)
}

// immediate reports whether a rate applies its target at once (matter.js
// `!changePerS || !Number.isFinite(changePerS)`).
func immediate(rate float64) bool {
	return rate == 0 || math.IsNaN(rate) || math.IsInf(rate, 0)
}

// DirectionalDistance is matter.js Transitions.calculateCyclicDistance
// (Transitions.ts:125-134 at effbe2151): the distance from current to
// target moving in the direction of rate on a wheel whose range includes
// both bounds.
func DirectionalDistance(current, target, rate, minValue, maxValue float64) float64 {
	change := current - target
	if rate > 0 {
		change = target - current
	}
	return AddWithOverflow(change, 0, 0, maxValue-minValue)
}

// AddWithOverflow is matter.js addValueWithOverflow
// (packages/general/src/util/Number.ts:62-65 at effbe2151): value plus add
// in the cyclic range minValue..maxValue, both included — one above
// maxValue is minValue, one below minValue is maxValue; a fractional
// result lies in [minValue, maxValue+1). What a cyclic step (ColorControl
// StepHue) aims at. math.Mod keeps the dividend's sign, as JavaScript's %
// does.
func AddWithOverflow(value, add, minValue, maxValue float64) float64 {
	span := maxValue - minValue + 1
	return math.Mod(math.Mod(value+add-minValue, span)+span, span) + minValue
}

// jsRound rounds half up, as JavaScript's Math.round does (Go's
// math.Round rounds half away from zero).
func jsRound(v float64) float64 { return math.Floor(v + 0.5) }
