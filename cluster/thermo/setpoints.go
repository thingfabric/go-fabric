// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/thermostat/ThermostatServer.ts (matter.js) — the order of its steps is the behaviour, held by TestParityMatterJS_Thermostat_ReconcileSequences.

package thermo

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"

	"thingfabric.dev/go-fabric/datatype"
)

// setpointState is the part of the Thermostat state the setpoint and
// setpoint-limit writes reconcile, in 0.01 °C: a value, so a write is tried
// on a copy and the copy stored only when the result is valid
// ([ThermostatServer.commitSetpoints]).
//
// Ported from matter.js packages/node/src/behaviors/thermostat/
// ThermostatServer.ts — #reconcileSetpoints and its helpers
// (#fixUserLimits, #fixLimitDeadband, #fixSetpointRange,
// #setpointViolation), themselves ports of chip's FixUserLimits /
// FixUserLimitDeadband / FixRange.
type setpointState struct {
	// def is the definition of the server's version.
	def        *spec.Cluster
	heat, cool modeSetpoints
	auto       bool
	// occ is the Occupancy feature: the Unoccupied setpoints take part
	// (matter.js #setpointViolation and #fixSetpoints skip them without
	// it, ThermostatServer.ts:1392-1394, :1528-1531 at 2fc8945be).
	occ bool
	// deadband is MinSetpointDeadBand (matter.js setpointDeadBand:
	// minSetpointDeadBand * 10; 0 without AUTO).
	deadband int
}

// modeSetpoints are the limits and setpoints of heating or of cooling.
type modeSetpoints struct {
	served         bool // the mode's feature
	absMin, absMax int
	min, max       int // the user limits
	// occupied and unoccupied are the setpoints; the second is served with
	// OCC only.
	occupied, unoccupied int
}

// setpointRole is what a setpoint or limit attribute stands for.
type setpointRole struct {
	heat bool
	kind setpointKind
}

type setpointKind uint8

const (
	absMinLimit setpointKind = iota
	absMaxLimit
	userMinLimit
	userMaxLimit
	occupiedSetpoint
	unoccupiedSetpoint
)

// setpoint reports whether the attribute is a setpoint, not a limit.
func (r setpointRole) setpoint() bool { return r.kind >= occupiedSetpoint }

// absolute reports whether the attribute is an absolute limit.
func (r setpointRole) absolute() bool { return r.kind <= absMaxLimit }

var setpointRoles = map[datatype.AttributeID]setpointRole{
	tdef.AttrAbsMinHeatSetpointLimit:   {true, absMinLimit},
	tdef.AttrAbsMaxHeatSetpointLimit:   {true, absMaxLimit},
	tdef.AttrAbsMinCoolSetpointLimit:   {false, absMinLimit},
	tdef.AttrAbsMaxCoolSetpointLimit:   {false, absMaxLimit},
	tdef.AttrMinHeatSetpointLimit:      {true, userMinLimit},
	tdef.AttrMaxHeatSetpointLimit:      {true, userMaxLimit},
	tdef.AttrMinCoolSetpointLimit:      {false, userMinLimit},
	tdef.AttrMaxCoolSetpointLimit:      {false, userMaxLimit},
	tdef.AttrOccupiedHeatingSetpoint:   {true, occupiedSetpoint},
	tdef.AttrOccupiedCoolingSetpoint:   {false, occupiedSetpoint},
	tdef.AttrUnoccupiedHeatingSetpoint: {true, unoccupiedSetpoint},
	tdef.AttrUnoccupiedCoolingSetpoint: {false, unoccupiedSetpoint},
}

// setpointAttrs are the attributes of setpointRoles in the order a change is
// stored, told to the [Sink] and logged in: the limits, then the setpoints.
var setpointAttrs = []datatype.AttributeID{
	tdef.AttrAbsMinHeatSetpointLimit, tdef.AttrAbsMaxHeatSetpointLimit,
	tdef.AttrAbsMinCoolSetpointLimit, tdef.AttrAbsMaxCoolSetpointLimit,
	tdef.AttrMinHeatSetpointLimit, tdef.AttrMaxHeatSetpointLimit,
	tdef.AttrMinCoolSetpointLimit, tdef.AttrMaxCoolSetpointLimit,
	tdef.AttrOccupiedHeatingSetpoint, tdef.AttrOccupiedCoolingSetpoint,
	tdef.AttrUnoccupiedHeatingSetpoint, tdef.AttrUnoccupiedCoolingSetpoint,
}

// setpointAttr is the attribute of the heating or cooling setpoint of the
// occupied or the unoccupied pair.
func setpointAttr(heat, unoccupied bool) datatype.AttributeID {
	switch {
	case heat && unoccupied:
		return tdef.AttrUnoccupiedHeatingSetpoint
	case heat:
		return tdef.AttrOccupiedHeatingSetpoint
	case unoccupied:
		return tdef.AttrUnoccupiedCoolingSetpoint
	}
	return tdef.AttrOccupiedCoolingSetpoint
}

// userLimitAttrs are the attributes of the heating or cooling user limits.
func userLimitAttrs(heat bool) (minID, maxID datatype.AttributeID) {
	if heat {
		return tdef.AttrMinHeatSetpointLimit, tdef.AttrMaxHeatSetpointLimit
	}
	return tdef.AttrMinCoolSetpointLimit, tdef.AttrMaxCoolSetpointLimit
}

// name is the attribute's name in the error texts, the
// name of the state property.
func (st *setpointState) name(id datatype.AttributeID) string {
	name := st.def.Attribute(id).Name
	return strings.ToLower(name[:1]) + name[1:]
}

// mode are the heating or the cooling values.
func (st *setpointState) mode(heat bool) *modeSetpoints {
	if heat {
		return &st.heat
	}
	return &st.cool
}

// at is where st holds the attribute id of setpointRoles.
func (st *setpointState) at(id datatype.AttributeID) *int {
	r := setpointRoles[id]
	m := st.mode(r.heat)
	switch r.kind {
	case absMinLimit:
		return &m.absMin
	case absMaxLimit:
		return &m.absMax
	case userMinLimit:
		return &m.min
	case userMaxLimit:
		return &m.max
	case occupiedSetpoint:
		return &m.occupied
	default:
		return &m.unoccupied
	}
}

// setpoint is where the heating or cooling setpoint of the occupied or the
// unoccupied pair is held.
func (st *setpointState) setpoint(heat, unoccupied bool) *int {
	return st.at(setpointAttr(heat, unoccupied))
}

// assignMoved is st with every setpoint of set that next moves against
// cur assigned next's value, reconciled with those setpoints as the
// changed ones, in set's order.
func (st setpointState) assignMoved(cur, next setpointState, set []datatype.AttributeID) (setpointState, error) {
	var moved []datatype.AttributeID
	for _, id := range set {
		if v := *next.at(id); v != *cur.at(id) {
			*st.at(id) = v
			moved = append(moved, id)
		}
	}
	for _, id := range moved {
		if err := st.reconcile(id); err != nil {
			return st, err
		}
	}
	return st, nil
}

// commitSetpoints makes st the server's and returns the attributes whose
// value it changed, in setpointAttrs' order, for
// [ThermostatServer.noteSetpoints]. The caller holds s.mu.
func (s *ThermostatServer) commitSetpoints(st setpointState) []contract.AttributeValue {
	var changed []contract.AttributeValue
	for _, id := range setpointAttrs {
		if was, is := wireSetpoint(*s.setpoints.at(id)), wireSetpoint(*st.at(id)); was != is {
			changed = append(changed, contract.AttributeValue{ID: id, New: is, Old: was, HasOld: true})
		}
	}
	s.setpoints = st
	return changed
}

// noteSetpoints queues in hold, the caller's hold of s.mu, the change of the
// setpoints and limits [ThermostatServer.commitSetpoints] made, from origin, and
// their SetpointChange events behind it, in the order of changed. It reports
// whether there is one. changed is its own from here on.
func (s *ThermostatServer) noteSetpoints(ctx context.Context, hold *cluster.Storing, origin contract.Origin, changed []contract.AttributeValue) bool {
	events := s.setpointEvents(changed)
	hold.NotifyValues(ctx, origin, changed)
	s.thenEmit(ctx, hold, events)
	return len(changed) > 0
}

// wireSetpoint is a value of a setpointState as the attribute carries it:
// what was given is an int16, and reconciled values stay within the
// absolute limits.
func wireSetpoint(v int) int16 { return int16(v) } //nolint:gosec // see above

// setpointDiff lists what next changes against cur, in setpointAttrs'
// order.
func setpointDiff(cur, next setpointState) []tdef.SetpointChange {
	var out []tdef.SetpointChange
	for _, id := range setpointAttrs {
		if v := *next.at(id); v != *cur.at(id) {
			out = append(out, tdef.SetpointChange{AttrID: id, Value: wireSetpoint(v)})
		}
	}
	return out
}

// effectiveLimits is matter.js heatSetpointMinimum / …Maximum: the user
// limit, bounded by the absolute one.
func (m *modeSetpoints) effectiveLimits() (minV, maxV int) {
	return max(m.min, m.absMin), min(m.max, m.absMax)
}

// scope names the mode in the error texts.
func scope(heat bool) string {
	if heat {
		return "Heat"
	}
	return "Cool"
}

// assertLimitWithinAbs answers CONSTRAINT_ERROR to a written limit outside
// [absMin, absMax]; the reconcile comes after it. Mirrors matter.js
// #assertLimitWithinAbs (ThermostatServer.ts:1345-1352 at 2fc8945be) and
// chip's ChangeLimits.
func (st *setpointState) assertLimitWithinAbs(heat bool, v int) error {
	if m := st.mode(heat); v < m.absMin || v > m.absMax {
		return spec.Errorf(contract.StatusConstraintError, "%sSetpointLimit %d outside the absolute limits [%d, %d]", scope(heat), v, m.absMin, m.absMax)
	}
	return nil
}

// assertSetpointWithinLimits is matter.js #assertSetpointWithinLimits
// (ThermostatServer.ts:1326-1339 at 2fc8945be): a directly written setpoint
// within the effective limits.
//
// A setpoint or SystemMode write that violates limit constraints answers
// CONSTRAINT_ERROR. Mirrors matter.js
// ThermostatServer.ts:#assertSetpointWithinLimits and
// #assertSystemModeChanging which both throw ConstraintErrorError.
func (st *setpointState) assertSetpointWithinLimits(heat, unoccupied bool, v int) error {
	lo, hi := st.mode(heat).effectiveLimits()
	mode, kind := scope(heat), "Occupied"
	if unoccupied {
		kind = "Unoccupied"
	}
	if v < lo {
		return spec.Errorf(contract.StatusConstraintError, "%s%sSetpoint %d below min%sSetpointLimit %d", mode, kind, v, mode, lo)
	}
	if v > hi {
		return spec.Errorf(contract.StatusConstraintError, "%s%sSetpoint %d above max%sSetpointLimit %d", mode, kind, v, mode, hi)
	}
	return nil
}

// assertUserSetpointLimits is matter.js #assertUserSetpointLimits
// (ThermostatServer.ts:1266-1289 at 2fc8945be): an absolute limit a device
// changes keeps absMin <= min <= max <= absMax. The texts are matter.js's.
func (st *setpointState) assertUserSetpointLimits(heat bool) error {
	m, mode := st.mode(heat), scope(heat)
	switch {
	case m.absMin > m.min:
		return spec.Errorf(contract.StatusConstraintError, "absMin%sSetpointLimit %d above min%sSetpointLimit %d", mode, m.absMin, mode, m.min)
	case m.min > m.max:
		return spec.Errorf(contract.StatusConstraintError, "min%sSetpointLimit %d above max%sSetpointLimit %d", mode, m.min, mode, m.max)
	case m.max > m.absMax:
		return spec.Errorf(contract.StatusConstraintError, "max%sSetpointLimit %d above absMax%sSetpointLimit %d", mode, m.max, mode, m.absMax)
	}
	return nil
}

// changedSet is the reconcile's "changed" set: the attributes whose value
// the reconcile preserves, moving the others (matter.js passes the names of
// the state properties).
type changedSet []datatype.AttributeID

func (c changedSet) has(ids ...datatype.AttributeID) bool {
	return slices.ContainsFunc(ids, func(id datatype.AttributeID) bool { return slices.Contains(c, id) })
}

// violation describes the first violated setpoint invariant, "" when all
// hold. Mirrors matter.js packages/node/src/behaviors/thermostat/
// ThermostatServer.ts:1377-1422 at 2fc8945be (#setpointViolation, chip
// Setpoints::Valid()): per served mode, ordered absolute limits, user
// limits ordered and nested in them, the occupied — and with OCC the
// unoccupied — setpoint within the user limits; with AUTO, the deadband
// between the max limits, the min limits and each setpoint pair. The texts
// are matter.js's.
func (st *setpointState) violation() string {
	for _, heat := range []bool{true, false} {
		m, mode := st.mode(heat), scope(heat)
		if !m.served {
			continue
		}
		if m.absMin > m.absMax {
			return fmt.Sprintf("absMin%sSetpointLimit (%d) is above absMax%sSetpointLimit (%d)", mode, m.absMin, mode, m.absMax)
		}
		if m.min > m.max || m.min < m.absMin || m.max > m.absMax {
			return fmt.Sprintf("%s setpoint limits [%d, %d] against absolute limits [%d, %d]", mode, m.min, m.max, m.absMin, m.absMax)
		}
		for _, unocc := range st.pairs() {
			if v := *st.setpoint(heat, unocc); v < m.min || v > m.max {
				return fmt.Sprintf("%s (%d) is outside %s setpoint limits [%d, %d]", st.name(setpointAttr(heat, unocc)), v, mode, m.min, m.max)
			}
		}
	}
	if !st.auto {
		return ""
	}
	tooClose := func(coolID, heatID datatype.AttributeID) string {
		cool, heat := *st.at(coolID), *st.at(heatID)
		if cool-heat >= st.deadband {
			return ""
		}
		return fmt.Sprintf("%s (%d) - %s (%d) is below the deadband (%d)", st.name(coolID), cool, st.name(heatID), heat, st.deadband)
	}
	if v := tooClose(tdef.AttrMaxCoolSetpointLimit, tdef.AttrMaxHeatSetpointLimit); v != "" {
		return v
	}
	if v := tooClose(tdef.AttrMinCoolSetpointLimit, tdef.AttrMinHeatSetpointLimit); v != "" {
		return v
	}
	for _, unocc := range st.pairs() {
		if v := tooClose(setpointAttr(false, unocc), setpointAttr(true, unocc)); v != "" {
			return v
		}
	}
	return ""
}

// pairs are the setpoint pairs that take part: the occupied one, and the
// unoccupied one with OCC (false for occupied, true for unoccupied).
func (st *setpointState) pairs() []bool {
	if st.occ {
		return []bool{false, true}
	}
	return []bool{false}
}

// reconcile is matter.js #reconcileSetpoints: repair what a write left
// inconsistent by moving the values the write did not touch, and refuse
// with ConstraintError when no repair fits.
func (st *setpointState) reconcile(changed datatype.AttributeID) error {
	violation := st.violation()
	if violation == "" {
		return nil
	}
	st.fixSetpoints(changedSet{changed})
	if remaining := st.violation(); remaining != "" {
		return spec.Errorf(contract.StatusConstraintError, "thermo: no adjustment satisfies the configured limits: %s; adjusted, still %s", violation, remaining)
	}
	return nil
}

// reconcileInitial runs the reconcile of a write over the configuration, as
// if one side had been written, heating, or cooling on a server without HEAT:
// its user limits and occupied setpoint and MinCoolSetpointLimit are the
// "changed" set. It returns the violation found ("" when the configuration
// was valid) and the adjustments as "key before -> after"; an error when a
// violation remains. Mirrors matter.js 2fc8945be
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:1474-1501
// (#reconcileInitialSetpoints). The changed set names the kept side's
// unoccupied setpoint too; without OCC it takes no part ([setpointState]
// occ).
func (st *setpointState) reconcileInitial() (violation string, adjusted []string, err error) {
	violation = st.violation()
	if violation == "" {
		return "", nil, nil
	}
	before := *st
	kept := st.heat.served // heating, or cooling without HEAT
	minID, maxID := userLimitAttrs(kept)
	st.fixSetpoints(changedSet{minID, maxID, setpointAttr(kept, false), setpointAttr(kept, true), tdef.AttrMinCoolSetpointLimit})
	if remaining := st.violation(); remaining != "" {
		return violation, nil, fmt.Errorf("%w: %s; after adjusting, %s", ErrSetpoints, violation, remaining)
	}
	for _, id := range setpointAttrs {
		if was, is := *before.at(id), *st.at(id); was != is {
			adjusted = append(adjusted, fmt.Sprintf("%s %d -> %d", st.name(id), was, is))
		}
	}
	return violation, adjusted, nil
}

// adjustedText joins reconcileInitial's adjustments as matter.js's warning
// does.
func adjustedText(adjusted []string) string { return strings.Join(adjusted, ", ") }

// fixSetpoints is matter.js #fixSetpoints (ThermostatServer.ts:1517-1532
// at 2fc8945be): user limits, then the AUTO limit deadband (max, then min),
// then the occupied setpoint range and, with OCC, the unoccupied one.
func (st *setpointState) fixSetpoints(changed changedSet) {
	for _, heat := range []bool{true, false} {
		if st.mode(heat).served {
			st.fixUserLimits(heat, changed)
		}
	}
	if st.auto {
		st.fixLimitDeadband(true, changed)
		st.fixLimitDeadband(false, changed)
	}
	for _, unoccupied := range st.pairs() {
		st.fixSetpointRange(unoccupied, changed)
	}
}

// fixUserLimits is matter.js #fixUserLimits (chip FixUserLimits).
func (st *setpointState) fixUserLimits(heat bool, changed changedSet) {
	m := st.mode(heat)
	if m.absMin > m.absMax {
		return
	}
	if m.min < m.absMin || m.min > m.absMax {
		m.min = m.absMin
	}
	if m.max < m.absMin || m.max > m.absMax {
		m.max = m.absMax
	}
	if m.min <= m.max {
		return
	}
	switch minID, maxID := userLimitAttrs(heat); {
	case changed.has(minID):
		m.max = m.min
	case changed.has(maxID):
		m.min = m.max
	}
}

// fixLimitDeadband is matter.js #fixLimitDeadband (chip
// FixUserLimitDeadband) for the max (upper=true) or min limit pair.
func (st *setpointState) fixLimitDeadband(upper bool, changed changedSet) {
	heat, cool := &st.heat.min, &st.cool.min
	heatEnd, coolEnd := st.heat.absMin, st.cool.absMin
	if upper {
		heat, cool = &st.heat.max, &st.cool.max
		heatEnd, coolEnd = st.heat.absMax, st.cool.absMax
	}
	if *cool-*heat >= st.deadband {
		return
	}
	switch {
	case changed.has(userLimits(true)...):
		*cool = *heat + st.deadband
		if *cool < st.cool.absMin || *cool > st.cool.absMax {
			*cool, *heat = coolEnd, coolEnd-st.deadband
		}
	case changed.has(userLimits(false)...):
		*heat = *cool - st.deadband
		if *heat < st.heat.absMin || *heat > st.heat.absMax {
			*heat, *cool = heatEnd, heatEnd+st.deadband
		}
	}
}

// userLimits are the ids of userLimitAttrs, and of the setpoints named, as
// the ids changedSet.has takes.
func userLimits(heat bool, setpoints ...datatype.AttributeID) []datatype.AttributeID {
	minID, maxID := userLimitAttrs(heat)
	return append(setpoints, minID, maxID)
}

// fixSetpointRange is matter.js #fixSetpointRange (ThermostatServer.ts:1601-1642 at
// 2fc8945be; chip's FixRange) for the occupied or the
// unoccupied setpoints.
func (st *setpointState) fixSetpointRange(unoccupied bool, changed changedSet) {
	heat, cool := st.setpoint(true, unoccupied), st.setpoint(false, unoccupied)
	if st.heat.served {
		*heat = st.heat.crop(*heat)
	}
	if st.cool.served {
		*cool = st.cool.crop(*cool)
	}
	if !st.auto || *cool-*heat >= st.deadband {
		return
	}
	switch {
	case changed.has(userLimits(true, setpointAttr(true, unoccupied))...):
		*cool = *heat + st.deadband
		if !st.cool.holds(*cool) {
			*cool, *heat = st.cool.max, st.cool.max-st.deadband
		}
	case changed.has(userLimits(false, setpointAttr(false, unoccupied))...):
		*heat = *cool - st.deadband
		if !st.heat.holds(*heat) {
			*heat, *cool = st.heat.min, st.heat.min+st.deadband
		}
	}
}

// crop is v held to the user limits.
func (m *modeSetpoints) crop(v int) int { return min(max(v, m.min), m.max) }

// holds reports whether v lies within the user limits.
func (m *modeSetpoints) holds(v int) bool { return v >= m.min && v <= m.max }

// raiseLower is st with the setpoints in effect — the unoccupied pair when
// unoccupied — moved by delta as SetpointRaiseLower moves them (matter.js
// ThermostatServer.ts:406-492 at 2fc8945be), held to the user limits.
// delta is in 0.01 °C.
//
// Both moves heating and cooling together: each one's overshoot past its
// limit is computed and the more limiting one taken from both, so their
// spacing, and with it the deadband, is kept (ThermostatServer.ts:421-438). Heat or Cool moves
// one, and on an AUTO thermostat the other follows to keep the deadband or
// the command is refused (:447-489). Under the AUTO invariants the follower
// always fits ([setpointState.violation]); the refusal is matter.js's guard.
func (st setpointState) raiseLower(mode tdef.SetpointRaiseLowerModeEnum, delta int, unoccupied bool) (setpointState, error) {
	heat, cool := st.setpoint(true, unoccupied), st.setpoint(false, unoccupied)
	refused := func(format string, args ...any) (setpointState, error) {
		return st, spec.Errorf(contract.StatusInvalidCommand, "thermo: SetpointRaiseLower "+format, args...)
	}
	switch mode {
	case tdef.SetpointRaiseLowerModeBoth:
		switch {
		case st.heat.served && st.cool.served:
			c, h := *cool+delta, *heat+delta
			over := c - st.cool.crop(c)
			if o := h - st.heat.crop(h); absInt(over) <= absInt(o) {
				over = o
			}
			*cool, *heat = st.cool.crop(c-over), st.heat.crop(h-over)
		case st.cool.served:
			*cool = st.cool.crop(*cool + delta)
		default:
			*heat = st.heat.crop(*heat + delta)
		}
	case tdef.SetpointRaiseLowerModeHeat:
		if !st.heat.served {
			return refused("mode=Heat requires HEAT feature")
		}
		*heat = st.heat.crop(*heat + delta)
		if st.auto && *cool-*heat < st.deadband {
			if *cool = *heat + st.deadband; !st.cool.holds(*cool) {
				return refused("could not adjust the cooling setpoint to maintain the deadband")
			}
		}
	case tdef.SetpointRaiseLowerModeCool:
		if !st.cool.served {
			return refused("mode=Cool requires COOL feature")
		}
		*cool = st.cool.crop(*cool + delta)
		if st.auto && *cool-*heat < st.deadband {
			if *heat = *cool - st.deadband; !st.heat.holds(*heat) {
				return refused("could not adjust the heating setpoint to maintain the deadband")
			}
		}
	default:
		return refused("unsupported mode %d", mode)
	}
	return st, nil
}

// absInt is |x|.
func absInt(x int) int { return max(x, -x) }
