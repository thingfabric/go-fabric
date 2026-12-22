// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces ([specserver.AttributeSetter],
// [specserver.CommandRegistrar], [specserver.EventEmitting], [specserver.BeforeWriteSetter]);
// [ThermostatUIServer] takes them from its embedded [specserver.Server].
var (
	_ specserver.AttributeSetter   = (*ThermostatServer)(nil)
	_ specserver.CommandRegistrar  = (*ThermostatServer)(nil)
	_ specserver.EventEmitting     = (*ThermostatServer)(nil)
	_ specserver.BeforeWriteSetter = (*ThermostatServer)(nil)
	_ contract.EventReceiver       = (*ThermostatServer)(nil)

	_ specserver.AttributeSetter   = (*ThermostatUIServer)(nil)
	_ specserver.CommandRegistrar  = (*ThermostatUIServer)(nil)
	_ specserver.EventEmitting     = (*ThermostatUIServer)(nil)
	_ specserver.BeforeWriteSetter = (*ThermostatUIServer)(nil)
)

// setpointKeys names each setpoint and user limit as the reconcile's
// "changed" set does, and whether it is a heating one.
var setpointKeys = map[datatype.AttributeID]struct {
	key                     string
	heat, limit, unoccupied bool
}{
	thermoAttrOccupiedHeatingSetpoint:   {spOccupiedHeating, true, false, false},
	thermoAttrOccupiedCoolingSetpoint:   {spOccupiedCooling, false, false, false},
	thermoAttrUnoccupiedHeatingSetpoint: {spUnoccHeating, true, false, true},
	thermoAttrUnoccupiedCoolingSetpoint: {spUnoccCooling, false, false, true},
	thermoAttrMinHeatSetpointLimit:      {spMinHeatLimit, true, true, false},
	thermoAttrMaxHeatSetpointLimit:      {spMaxHeatLimit, true, true, false},
	thermoAttrMinCoolSetpointLimit:      {spMinCoolLimit, false, true, false},
	thermoAttrMaxCoolSetpointLimit:      {spMaxCoolLimit, false, true, false},
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing, each value checked against its attribute's type,
// constraint and the selection's enum values, stored without the [Sink]
// and reported — no write veto. LocalTemperature (null included),
// LocalTemperatureCalibration, SystemMode, with OCC Occupancy, and the
// served TemperatureSetpointHold, TemperatureSetpointHoldDuration and
// ThermostatRunningState are stored as given. A setpoint or user setpoint limit is held to its
// limits as a write is and runs the reconcile a write runs (matter.js #reconcileSetpoints on the attribute's $Changing),
// so a companion may move with it and is reported too; an absolute limit
// is held to the user limits as [ThermostatServer.SetAbsoluteSetpointLimit]
// holds it. The call is one change: each value's constraint is judged
// against the call's own values ahead of the stored ones, and the limits
// are applied before the setpoints, so a lower limit and a setpoint inside
// it may come together (R2-P6-err-1561). A combination the reconcile
// cannot fit is refused and nothing is stored. A changed occupied (unoccupied) setpoint ends the active
// preset in effect, as a local direct change does (ThermostatServer.ts:753-773
// at effbe2151).
//
// Presets and ActivePresetHandle, which the host owns too, go through
// [ThermostatServer.SetPresets] and [ThermostatServer.SetActivePresetHandle]
// — validated against the preset rules and persisted through the
// [tdef.PresetStore] under the command queue — and then Schedules and
// ActiveScheduleHandle through [ThermostatServer.SetSchedules] and
// [ThermostatServer.SetActiveScheduleHandle], before the other attributes,
// in that order. The limits and setpoints are judged on a candidate
// state before any of these runs, so their refusal stores nothing
// (R2-P6-err-1560); a refusal by a preset or schedule setter leaves the
// attributes after it unset.
// ControlSequenceOfOperation is derived from the features, and
// MinSetpointDeadBand, PresetTypes, NumberOfPresets, ScheduleTypes and the
// three schedule counts are the configuration's: [specserver.ErrNotHeld] for a
// value other than the one they read (any value for the lists and counts).
//
// With TSUGGEST, ThermostatSuggestionNotFollowingReason is the device's
// own reasons for not following the current suggestion (null for none,
// the hold's OngoingHold is the server's): the served value is them, with
// OngoingHold while a hold is on, while there is a current suggestion, and
// a change re-evaluates the suggestions. ThermostatSuggestions is the
// application's to replace, held to the attribute's own constraints only
// — at most MaxThermostatSuggestions entries, a PresetHandle of at most 16
// bytes —, not to AddThermostatSuggestion's checks: an entry naming no
// preset is kept until the next start drops it. A changed list is saved
// and re-evaluated, after the call's setpoints, so a setpoint of the
// occupancy in effect the same call writes overrides the entry it makes
// current. Mirrors matter.js ThermostatServer.ts:2274, :2280-2291 at
// effbe2151 (#reevaluateOnSuggestionsChange: a local write re-evaluates and
// checks nothing; the schema's constraint, thermostat-cluster.element.ts:
// 271-272 and the struct's :660-666, is the datasource's).
// MaxThermostatSuggestions is the configuration's, CurrentThermostatSuggestion
// the server's own state: [specserver.ErrNotHeld].
//
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it: the setters the set runs, its listeners and its events see
// the entered context.
func (s *ThermostatServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	checked, presets, err := s.checkSet(values)
	if err != nil {
		return err
	}
	if err := s.checkCandidate(checked); err != nil {
		return err
	}
	// One set, one commit: every setter the set runs collects in tx, and
	// the set is told once when it closes tx, after s.mu is released
	// (F-db91886c-10).
	tx := changetx.Begin(ctx, &s.changes)
	defer tx.Close()
	if err := s.setPresetAttributes(ctx, tx, presets); err != nil {
		return err
	}
	if len(checked) == 0 {
		s.setSuggestionsAlone(ctx, tx, presets)
		return nil
	}
	a, err := s.applyHeld(checked, presets)
	if err != nil {
		return err
	}
	s.emitChanges(ctx, a.before, a.after)
	if a.reevaluate {
		s.scheduleSuggestionReevaluation(ctx)
	}
	if len(a.changed) > 0 {
		slices.Sort(a.changed)
		tx.NotifyFrom(ctx, contract.OriginHostSet, a.changed...)
	}
	if a.setpoints {
		s.clearActivePresetAfterSet(ctx, tx, a.direct)
	}
	return nil
}

// heldSet is what [ThermostatServer.applyHeld] stored of a SetAttributes:
// the event state before and after, the attributes that changed, the
// setpoints written directly, and whether the setpoints moved and the
// suggestions are to be re-evaluated.
type heldSet struct {
	before, after         eventState
	changed, direct       []datatype.AttributeID
	setpoints, reevaluate bool
}

// applyHeld stores the held attributes of a SetAttributes under s.mu —
// released by a deferred unlock, so a panic cannot leave it held — and
// returns what changed; it tells no listener.
func (s *ThermostatServer) applyHeld(checked map[datatype.AttributeID]any, presets presetValues) (a heldSet, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.before = s.eventStateLocked()
	st := s.setpointState()
	a.direct = directSetpointWrites(st, checked)
	setpoints, err := st.applySet(checked)
	if err != nil {
		return a, err
	}
	a.setpoints = setpoints

	note := func(id datatype.AttributeID, moved bool) {
		if moved {
			a.changed = append(a.changed, id)
		}
	}
	s.storeAbsLimitsLocked(st, note)
	moved := s.commitSetpoints(st)
	a.changed = append(a.changed, moved...)
	if v, ok := checked[thermoAttrLocalTemperature]; ok {
		var t *int16
		if n, isInt := v.(int16); isInt {
			t = &n
		}
		note(thermoAttrLocalTemperature, s.features&tdef.FeatureLocalTemperatureNotExposed == 0 && !equalTemperature(s.localTemp, t))
		s.localTemp = t
	}
	if n, ok := checked[thermoAttrLocalTemperatureCalibration].(int8); ok {
		note(thermoAttrLocalTemperatureCalibration, s.localTempCalib != int16(n))
		s.localTempCalib = int16(n)
	}
	if n, ok := checked[thermoAttrSystemMode].(uint8); ok {
		moved := s.systemMode != n
		note(thermoAttrSystemMode, moved)
		s.systemMode = n
		if moved {
			note(tdef.AttrThermostatRunningMode, s.followSystemModeLocked(n))
		}
	}
	if n, ok := checked[thermoAttrOccupancy].(uint8); ok {
		occupied := n&1 != 0
		note(thermoAttrOccupancy, s.occupied != occupied)
		s.occupied = occupied
	}
	s.setOptionalLocked(checked, note)
	listChanged := presets.hasSuggestions && s.setSuggestionsLocked(presets.suggestions, note)
	a.reevaluate = s.setSuggestionReasonLocked(checked) || slices.Contains(a.changed, thermoAttrTemperatureSetpointHold) || listChanged
	if a.reevaluate && s.features&tdef.FeatureThermostatSuggestions != 0 && s.currentOccupancyWrittenLocked(a.direct) {
		// The re-evaluation this change schedules belongs to the same
		// change as the setpoint written here (suggest.setpointWritten).
		s.suggest.setpointWritten = true
	}
	a.after = s.eventStateLocked()
	return a, nil
}

// storeAbsLimitsLocked stores the absolute limits of st, noting each
// change. The caller holds s.mu.
func (s *ThermostatServer) storeAbsLimitsLocked(st setpointState, note func(id datatype.AttributeID, moved bool)) {
	for _, f := range []struct {
		dst *int16
		v   int
		id  datatype.AttributeID
	}{
		{&s.absMinHeat, st.absMinHeat, thermoAttrAbsMinHeatSetpointLimit},
		{&s.absMaxHeat, st.absMaxHeat, thermoAttrAbsMaxHeatSetpointLimit},
		{&s.absMinCool, st.absMinCool, thermoAttrAbsMinCoolSetpointLimit},
		{&s.absMaxCool, st.absMaxCool, thermoAttrAbsMaxCoolSetpointLimit},
	} {
		note(f.id, int(*f.dst) != f.v)
		*f.dst = int16(f.v) //nolint:gosec // an int16 given
	}
}

// directSetpointWrites are the occupied and unoccupied setpoints a
// SetAttributes sets to a value other than the stored one: the setpoints
// whose $Changing matter.js runs with the application's value. A setpoint
// only the reconcile moves is not among them.
func directSetpointWrites(st setpointState, checked map[datatype.AttributeID]any) []datatype.AttributeID {
	var direct []datatype.AttributeID
	for _, id := range []datatype.AttributeID{thermoAttrOccupiedHeatingSetpoint, thermoAttrOccupiedCoolingSetpoint, thermoAttrUnoccupiedHeatingSetpoint, thermoAttrUnoccupiedCoolingSetpoint} {
		if n, ok := checked[id].(int16); ok && int(n) != st.value(id) {
			direct = append(direct, id)
		}
	}
	return direct
}

// currentOccupancyWrittenLocked reports whether direct holds a setpoint of
// the occupancy in effect: the occupied pair when occupied, the unoccupied
// pair otherwise. Mirrors matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:787-792 at
// effbe2151 (#setpointChangedInTransaction looks only at the two setpoints
// of the current occupancy). The caller holds s.mu.
func (s *ThermostatServer) currentOccupancyWrittenLocked(direct []datatype.AttributeID) bool {
	heat, cool := thermoAttrOccupiedHeatingSetpoint, thermoAttrOccupiedCoolingSetpoint
	if !s.occupiedLocked() {
		heat, cool = thermoAttrUnoccupiedHeatingSetpoint, thermoAttrUnoccupiedCoolingSetpoint
	}
	return slices.Contains(direct, heat) || slices.Contains(direct, cool)
}

// clearActivePresetAfterSet ends the active preset in effect for each
// occupied or unoccupied setpoint a SetAttributes wrote directly, as a
// local direct change does; a setpoint that only moved to keep the limits
// or the deadband keeps it. Mirrors matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:748-773 at
// effbe2151 (#leavePresetOnSetpointWrite skips a value
// #noteReconciledSetpoints recorded, :1431-1466).
func (s *ThermostatServer) clearActivePresetAfterSet(ctx context.Context, tx *changetx.Tx, direct []datatype.AttributeID) {
	reevaluate := false
	for _, id := range direct {
		switch id {
		case thermoAttrOccupiedHeatingSetpoint, thermoAttrOccupiedCoolingSetpoint:
			reevaluate = s.clearActivePresetOnDirectWrite(ctx, tx, false) || reevaluate
		case thermoAttrUnoccupiedHeatingSetpoint, thermoAttrUnoccupiedCoolingSetpoint:
			reevaluate = s.clearActivePresetOnDirectWrite(ctx, tx, true) || reevaluate
		}
	}
	if reevaluate {
		s.scheduleSuggestionReevaluation(ctx)
	}
}

// checkCandidate judges the limits and setpoints of a SetAttributes on a
// candidate state: their refusal must come before the preset setters
// store anything (R2-P6-err-1560).
func (s *ThermostatServer) checkCandidate(checked map[datatype.AttributeID]any) error {
	if len(checked) == 0 {
		return nil
	}
	s.mu.RLock()
	candidate := s.setpointState()
	s.mu.RUnlock()
	_, err := candidate.applySet(checked)
	return err
}

// setOptionalLocked stores the hold, its duration and the running state
// checked holds, noting each change; the caller holds s.mu.
func (s *ThermostatServer) setOptionalLocked(checked map[datatype.AttributeID]any, note func(id datatype.AttributeID, moved bool)) {
	if n, ok := checked[thermoAttrTemperatureSetpointHold].(uint8); ok {
		note(thermoAttrTemperatureSetpointHold, s.hold != n)
		s.hold = n
	}
	if v, ok := checked[thermoAttrTemperatureSetpointHoldDur]; ok {
		var d *uint16
		if n, isUint := v.(uint16); isUint {
			d = &n
		}
		note(thermoAttrTemperatureSetpointHoldDur, !equalDuration(s.holdDuration, d))
		s.holdDuration = d
	}
	if n, ok := checked[thermoAttrThermostatRunningState].(uint16); ok {
		note(thermoAttrThermostatRunningState, s.runningState != n)
		s.runningState = n
	}
}

// setSuggestionReasonLocked stores the device's own reasons for not
// following the current suggestion (ThermostatSuggestionNotFollowingReason,
// null for none) when checked holds them, and reports whether they changed;
// the served value follows at the re-evaluation (suggestions.go). The caller
// holds s.mu.
func (s *ThermostatServer) setSuggestionReasonLocked(checked map[datatype.AttributeID]any) bool {
	v, ok := checked[tdef.AttrThermostatSuggestionNotFollowingReason]
	if !ok {
		return false
	}
	var bits uint16
	switch n := v.(type) {
	case uint16:
		bits = n
	case uint64:
		bits = uint16(n) //nolint:gosec // a map16 per CheckSet
	}
	changed := s.suggest.hostReason != bits
	s.suggest.hostReason = bits
	return changed
}

// presetValues are the Presets and ActivePresetHandle a
// [ThermostatServer.SetAttributes] sets, each when given.
type presetValues struct {
	presets    []tdef.PresetStruct
	hasPresets bool
	handle     []byte
	hasHandle  bool

	// schedules and scheduleHandle are Schedules and ActiveScheduleHandle
	// (MSCH), each when given.
	schedules         []tdef.ScheduleStruct
	hasSchedules      bool
	scheduleHandle    []byte
	hasScheduleHandle bool

	// suggestions is ThermostatSuggestions (TSUGGEST), when given; it is
	// set with the call's other attributes, not through a setter.
	suggestions    []tdef.ThermostatSuggestionStruct
	hasSuggestions bool
}

// suggestionsValue is a ThermostatSuggestions value as CheckSet returns it
// (spec.List), or a host's plain slice.
func suggestionsValue(v any) ([]tdef.ThermostatSuggestionStruct, error) {
	switch x := v.(type) {
	case spec.List[tdef.ThermostatSuggestionStruct]:
		return []tdef.ThermostatSuggestionStruct(x), nil
	case []tdef.ThermostatSuggestionStruct:
		return x, nil
	}
	return nil, spec.Errorf(contract.StatusConstraintError, "thermo: ThermostatSuggestions value %T is not a list of ThermostatSuggestionStruct", v)
}

// setSuggestionsLocked replaces ThermostatSuggestions with a copy of list
// and reports whether it changed, noting the change. CurrentThermostatSuggestion
// is left to the re-evaluation, which announces it once with its final
// value, as matter.js evaluates in the writing transaction and its
// observers see only that value (ThermostatServer.ts:2280-2291 at
// effbe2151); until it runs a read of an entry that left the list is null.
// The caller holds s.mu and re-evaluates when it changed.
func (s *ThermostatServer) setSuggestionsLocked(list []tdef.ThermostatSuggestionStruct, note func(id datatype.AttributeID, moved bool)) bool {
	if bytes.Equal(encodeSuggestions(list), encodeSuggestions(s.suggest.list)) {
		return false
	}
	s.suggest.list = cloneSuggestions(list)
	note(tdef.AttrThermostatSuggestions, true)
	return true
}

// setSuggestionsAlone is setSuggestionsLocked for a SetAttributes that
// sets no other held attribute: it announces the change and schedules the
// re-evaluation itself, under ctx. Without ThermostatSuggestions in p it
// does nothing.
func (s *ThermostatServer) setSuggestionsAlone(ctx context.Context, tx *changetx.Tx, p presetValues) {
	if !p.hasSuggestions {
		return
	}
	var changed []datatype.AttributeID
	s.mu.Lock()
	moved := s.setSuggestionsLocked(p.suggestions, func(id datatype.AttributeID, moved bool) {
		if moved {
			changed = append(changed, id)
		}
	})
	s.mu.Unlock()
	if !moved {
		return
	}
	slices.Sort(changed)
	tx.NotifyFrom(ctx, contract.OriginHostSet, changed...)
	s.scheduleSuggestionReevaluation(ctx)
}

// setPresetAttributes applies p through the preset setters, Presets first,
// as a part of the host set tx collects (internal/changetx).
func (s *ThermostatServer) setPresetAttributes(ctx context.Context, tx *changetx.Tx, p presetValues) error {
	if p.hasPresets {
		if err := s.setPresets(ctx, tx, p.presets); err != nil {
			return err
		}
	}
	if p.hasHandle {
		if err := s.setActivePresetHandle(ctx, tx, p.handle); err != nil {
			return err
		}
	}
	if p.hasSchedules {
		if err := s.setSchedules(ctx, tx, p.schedules); err != nil {
			return err
		}
	}
	if p.hasScheduleHandle {
		return s.setActiveScheduleHandle(ctx, tx, p.scheduleHandle)
	}
	return nil
}

// checkSet checks every value of a [ThermostatServer.SetAttributes] and
// returns the held ones in their stored form, the preset attributes apart.
func (s *ThermostatServer) checkSet(values map[datatype.AttributeID]any) (map[datatype.AttributeID]any, presetValues, error) {
	var presets presetValues
	checked := make(map[datatype.AttributeID]any, len(values))
	// A constraint naming a sibling reads the call's own value of it first:
	// the call is one change (R2-P6-err-1561).
	peers := func(id datatype.AttributeID) (any, bool) {
		if v, ok := values[id]; ok {
			return v, true
		}
		return s.readPlain(id)
	}
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.inst.CheckSet(id, values[id], peers)
		if err != nil {
			return nil, presets, err
		}
		switch id {
		case tdef.AttrPresets:
			list, err := presetsValue(v)
			if err != nil {
				return nil, presets, err
			}
			presets.presets, presets.hasPresets = list, true
			continue
		case tdef.AttrActivePresetHandle:
			handle, _ := v.([]byte) // octstr per CheckSet; nil is null
			presets.handle, presets.hasHandle = handle, true
			continue
		case tdef.AttrSchedules:
			list, err := schedulesValue(v)
			if err != nil {
				return nil, presets, err
			}
			presets.schedules, presets.hasSchedules = list, true
			continue
		case tdef.AttrActiveScheduleHandle:
			handle, _ := v.([]byte) // octstr per CheckSet; nil is null
			presets.scheduleHandle, presets.hasScheduleHandle = handle, true
			continue
		case tdef.AttrPresetTypes, tdef.AttrNumberOfPresets, tdef.AttrScheduleTypes, tdef.AttrNumberOfSchedules,
			tdef.AttrNumberOfScheduleTransitions, tdef.AttrNumberOfScheduleTransitionPerDay, tdef.AttrMaxThermostatSuggestions:
			return nil, presets, fmt.Errorf("%w: thermostat: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		case tdef.AttrThermostatSuggestions:
			list, err := suggestionsValue(v)
			if err != nil {
				return nil, presets, err
			}
			presets.suggestions, presets.hasSuggestions = list, true
			continue
		case tdef.AttrCurrentThermostatSuggestion:
			return nil, presets, fmt.Errorf("%w: thermostat: attribute 0x%04X is the suggestions' own state", specserver.ErrNotHeld, id)
		case thermoAttrControlSequenceOfOperation, thermoAttrMinSetpointDeadBand:
			if cur, _ := s.readPlain(id); v != cur {
				return nil, presets, fmt.Errorf("%w: thermostat: attribute 0x%04X is fixed at %v", specserver.ErrNotHeld, id, cur)
			}
			continue
		}
		checked[id] = v
	}
	return checked, presets, nil
}

// applySet puts the absolute limits, user limits and setpoints checked
// holds onto st: each setpoint or user limit held to its limits as a
// write is (#assertSetpointWithinLimits, #assertLimitWithinAbs) and
// reconciled, the absolute limits held to the user limits
// (#assertUserSetpointLimits). The limits go before the setpoints, so a
// setpoint is held to the limits of the same call (R2-P6-err-1561).
// setpoints reports whether a setpoint or user limit was given.
func (st *setpointState) applySet(checked map[datatype.AttributeID]any) (setpoints bool, err error) {
	absHeat, absCool := false, false
	ids := slices.Sorted(maps.Keys(checked))
	slices.SortStableFunc(ids, func(a, b datatype.AttributeID) int {
		return cmp.Compare(applyRank(a), applyRank(b))
	})
	for _, id := range ids {
		n, isInt := checked[id].(int16)
		switch id {
		case thermoAttrAbsMinHeatSetpointLimit:
			st.absMinHeat, absHeat = int(n), true
		case thermoAttrAbsMaxHeatSetpointLimit:
			st.absMaxHeat, absHeat = int(n), true
		case thermoAttrAbsMinCoolSetpointLimit:
			st.absMinCool, absCool = int(n), true
		case thermoAttrAbsMaxCoolSetpointLimit:
			st.absMaxCool, absCool = int(n), true
		default:
			k, ok := setpointKeys[id]
			if !ok || !isInt {
				continue
			}
			assert := st.assertSetpointWithinLimits(k.heat, k.unoccupied, int(n))
			if k.limit {
				assert = st.assertLimitWithinAbs(k.heat, int(n))
			}
			if assert != nil {
				return false, fmt.Errorf("%w: %w", specserver.ErrInvalidValue, assert)
			}
			st.assign(id, int(n))
			if err := st.reconcile(k.key); err != nil {
				return false, err
			}
			setpoints = true
		}
	}
	if absHeat {
		if err := st.assertUserSetpointLimits(true); err != nil {
			return false, err
		}
	}
	if absCool {
		if err := st.assertUserSetpointLimits(false); err != nil {
			return false, err
		}
	}
	return setpoints, nil
}

// applyRank orders applySet: the user setpoint limits before the
// setpoints, every other attribute in its id order.
func applyRank(id datatype.AttributeID) int {
	if k, ok := setpointKeys[id]; ok && !k.limit {
		return 1
	}
	return 0
}

func equalTemperature(a, b *int16) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Handle implements [specserver.CommandRegistrar]; fn runs outside the server's
// queue. A command the selection does not accept (SetActivePresetRequest
// and AtomicRequest without PRES) is refused with [specserver.ErrNotAccepted].
func (s *ThermostatServer) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.inst, cmdID, fn)
}

// EmitEvent emits eventID on the endpoint the server is mounted on
// ([specserver.Events.EmitEvent]) — the call the typed Record<Event> makes.
// ctx is the host's, entered as a host call (internal/hostcall.Enter); the
// event emitter gets the entered context.
func (s *ThermostatServer) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.inst, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *ThermostatServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.events.SetEmitter(emitter)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write after the definition's checks and before the
// server's rules, the [Sink] and the store, with the value in its stored
// form (an int16 temperature, an int8 calibration or deadband, a uint8
// enum, the presets as a []Preset).
func (s *ThermostatServer) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
