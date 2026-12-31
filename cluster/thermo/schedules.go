// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// Parts of this file are ported from matter.js:
//   - packages/node/src/behaviors/thermostat/ThermostatServer.ts: the checks of the schedule types, with their error texts.

// The MatterScheduleConfiguration feature (MSCH): the device's stored week
// programs, the active one, SetActiveScheduleRequest and the atomic write
// of Schedules. matter.js implements it in
// packages/node/src/behaviors/thermostat/ThermostatServer.ts, released
// since #5044 (no forward gate at 2fc8945be); the server mirrors that
// implementation, selected by the feature bit alone (the extension
// BD-chip-Thermostat-Schedules is gone). The SchedulePort, the device's own storage of its
// programs, has no matter.js counterpart; it follows connectedhomeip's
// ThermostatSchedules::Delegate.

// ErrSchedules reports a ThermostatConfig whose schedule configuration the
// server refuses: ScheduleTypes or a count outside its constraints, or
// configured schedules the write rules refuse.
var ErrSchedules = errors.New("thermo: schedule configuration refused")

// schedulesValue is a Schedules value as the server handles it: the
// bridge decodes a write as spec.List, a host may pass a plain slice.
func schedulesValue(v any) ([]tdef.ScheduleStruct, error) {
	switch x := v.(type) {
	case spec.List[tdef.ScheduleStruct]:
		return []tdef.ScheduleStruct(x), nil
	case []tdef.ScheduleStruct:
		return x, nil
	}
	return nil, spec.Errorf(contract.StatusConstraintError, "thermo: Schedules value %T is not a list of ScheduleStruct", v)
}

// scheduleWithHandle is the schedule of list whose handle is h, if any.
func scheduleWithHandle(list []tdef.ScheduleStruct, h []byte) (tdef.ScheduleStruct, bool) {
	for _, sc := range list {
		if !sc.ScheduleHandle.Null && bytes.Equal(sc.ScheduleHandle.Value, h) {
			return sc, true
		}
	}
	return tdef.ScheduleStruct{}, false
}

// seedSchedules takes the MSCH configuration as matter.js's initialize
// does (ThermostatServer.ts:311-356 at 2fc8945be): the schedule types
// (#assertScheduleTypes) and counts (each checked against its attribute),
// the configured schedules held to the content rules (:312-324, the
// host's list as in [ThermostatServer.SetSchedules]) and normalised — a
// handle issued where null, a null BuiltIn false — the active handle
// (one that names no schedule is cleared with a warning, :343-356), and
// the port.
func (s *ThermostatServer) seedSchedules(cfg ThermostatConfig) error {
	if _, err := s.inst.CheckValue(tdef.AttrScheduleTypes, spec.List[tdef.ScheduleTypeStruct](cfg.ScheduleTypes), nil); err != nil {
		return fmt.Errorf("%w: ScheduleTypes: %w", ErrSchedules, err)
	}
	if err := assertScheduleTypes(cfg.ScheduleTypes); err != nil {
		return fmt.Errorf("%w: %w", ErrSchedules, err)
	}
	s.scheduleTypes = slices.Clone(cfg.ScheduleTypes)
	s.numberOfSchedules = cfg.NumberOfSchedules
	s.numberOfScheduleTransitions = cfg.NumberOfScheduleTransitions
	if p := cfg.NumberOfScheduleTransitionPerDay; p != nil {
		v := *p
		s.transitionsPerDay = &v
	}
	for _, id := range []datatype.AttributeID{tdef.AttrNumberOfSchedules, tdef.AttrNumberOfScheduleTransitions, tdef.AttrNumberOfScheduleTransitionPerDay} {
		v, _ := s.readPlain(id)
		if _, err := s.inst.CheckValue(id, v, specserver.LocalRead(s)); err != nil {
			return fmt.Errorf("%w: attribute 0x%04X: %w", ErrSchedules, id, err)
		}
	}
	s.schedulePort = cfg.SchedulePort
	configured := cfg.Schedules
	if configured == nil {
		configured = []tdef.ScheduleStruct{}
	}
	schedules, err := s.validateHostSchedules(configured, configured)
	if err != nil {
		return fmt.Errorf("%w: configured schedules are invalid: %w", ErrSchedules, err)
	}
	if err := issueScheduleHandles(schedules); err != nil {
		return fmt.Errorf("%w: %w", ErrSchedules, err)
	}
	s.schedules = schedules
	active := bytes.Clone(cfg.ActiveScheduleHandle)
	if active != nil && !scheduleHandleIn(schedules, active) {
		s.logger().Warn("matter.thermostat.active_schedule_cleared",
			slog.String("schedule_handle", handleKey(active)), slog.String("reason", "matches no schedule"))
		// The clear is a change of the handle at the start: its event goes
		// out with the start's, as the preset twin's
		// (ThermostatEventsTest.ts:485-505 at 2fc8945be). The schedule clear
		// has no test of its own; it takes the same path of the start.
		s.queueStartupEventLocked(tdef.EventActiveScheduleChange, activeScheduleChange(active, nil))
		active = nil
	}
	s.activeScheduleHandle = active
	return nil
}

// assertScheduleTypes is matter.js #assertScheduleTypes
// (ThermostatServer.ts:2639-2660 at 2fc8945be): every schedule type names
// Auto, Heat or Cool, no mode twice, and supports presets or setpoints.
func assertScheduleTypes(types []tdef.ScheduleTypeStruct) error {
	seen := map[tdef.SystemModeEnum]bool{}
	for _, t := range types {
		switch t.SystemMode {
		case tdef.SystemModeAuto, tdef.SystemModeHeat, tdef.SystemModeCool:
		default:
			return fmt.Errorf("thermo: ScheduleTypes names SystemMode %d, which is none of Auto, Heat and Cool", t.SystemMode)
		}
		if seen[t.SystemMode] {
			return fmt.Errorf("thermo: ScheduleTypes has two entries for SystemMode %d", t.SystemMode)
		}
		seen[t.SystemMode] = true
		if t.ScheduleTypeFeatures&(tdef.ScheduleTypeFeaturesSupportsPresets|tdef.ScheduleTypeFeaturesSupportsSetpoints) == 0 {
			return fmt.Errorf("thermo: the schedule type of SystemMode %d has neither SupportsPresets nor SupportsSetpoints", t.SystemMode)
		}
	}
	return nil
}

// validateHostSchedules holds the host's schedules to the Schedules
// attribute's schema — its literal bounds; "max numberOfSchedules" is the
// write rules' count, which answers RESOURCE_EXHAUSTED after every
// schedule's own rules, as on the wire (MatterWrite) — and to the
// content rules against stored, with the stored presets, and returns them
// normalised. The caller holds s.mu or owns s.
func (s *ThermostatServer) validateHostSchedules(stored, list []tdef.ScheduleStruct) ([]tdef.ScheduleStruct, error) {
	if _, err := s.inst.CheckValue(tdef.AttrSchedules, spec.List[tdef.ScheduleStruct](list), nil); err != nil {
		return nil, spec.Errorf(contract.StatusConstraintError, "thermo: Schedules: %w", err)
	}
	rules := s.scheduleRules(s.presets)
	rules.host = true
	return rules.validateSchedules(stored, list)
}

// SetSchedules is the host's authoritative replace of the schedules — the
// device's own programs, the host being their source of truth (by_design
// BD-Thermostat-HostSchedules). The list is held to the content rules
// matter.js's write holds a controller to (#validateScheduleWriteRequest,
// #validateScheduleTransitions, ThermostatServer.ts:2666-2976 at
// 2fc8945be: the schedule types and counts, names, presets, transitions,
// limits and deadband, each handle once) and normalised (:3001-3022: a
// null handle gets one, a null BuiltIn takes the stored schedule's or
// false). matter.js's lifecycle rules of a Matter write do not apply: a
// handle the device never issued is a new schedule, a schedule may arrive
// built in or change its BuiltIn, and a built-in schedule may be dropped.
// An active schedule the list drops is cleared, as a start clears an
// active handle that names no schedule (:343-356): the host's list says
// the program is gone, and the ActiveScheduleHandle never names a missing
// schedule; with TEVT the clear emits ActiveScheduleChange. The list is
// stored and reported through the change notifier, without the port. The
// error is the refusal, with its IM status (UNSUPPORTED_ATTRIBUTE without
// MSCH); schedules is not modified. ctx is the host's, entered as
// [ThermostatServer.SetLocalTemperature] enters it.
func (s *ThermostatServer) SetSchedules(ctx context.Context, schedules []tdef.ScheduleStruct) error {
	defer s.changes.PauseChanges()()
	return s.setSchedules(hostcall.Enter(ctx), nil, schedules)
}

// setSchedules is [ThermostatServer.SetSchedules] as a part of the host
// set tx collects (internal/changetx), nil outside one. It tells nothing: the
// caller does.
func (s *ThermostatServer) setSchedules(ctx context.Context, tx *changetx.Tx, schedules []tdef.ScheduleStruct) error {
	if s.features&tdef.FeatureMatterScheduleConfiguration == 0 {
		return spec.Errorf(contract.StatusUnsupportedAttribute, "thermo: Schedules needs the MatterScheduleConfiguration feature")
	}
	if schedules == nil {
		schedules = []tdef.ScheduleStruct{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.validateHostSchedules(s.schedules, schedules)
	if err == nil {
		err = issueScheduleHandles(list)
	}
	if err != nil {
		return err
	}
	s.noteSchedules(ctx, changetx.Or(tx, &s.changes).Locked(&s.mu), contract.OriginHostSet, list)
	return nil
}

// noteSchedules stores list in hold, the caller's hold of s.mu, clears an active
// schedule list no longer has, and queues the change from origin with the
// ActiveScheduleChange of the clear behind it. A list of the same encoding is no
// change of Schedules.
func (s *ThermostatServer) noteSchedules(ctx context.Context, hold *cluster.Storing, origin contract.Origin, list []tdef.ScheduleStruct) {
	previous := s.activeScheduleHandle
	s.noteStore(ctx, hold, origin, []datatype.AttributeID{tdef.AttrSchedules, tdef.AttrActiveScheduleHandle}, func() {
		if !schedulesTLVEqual(s.schedules, list) {
			s.schedules = list
		}
		if s.activeScheduleHandle != nil && !scheduleHandleIn(s.schedules, s.activeScheduleHandle) {
			s.activeScheduleHandle = nil
		}
	})
	s.thenEmit(ctx, hold, s.activeScheduleEvents(previous, s.activeScheduleHandle))
}

// noteActiveSchedule stores handle in hold, the caller's hold of s.mu, and
// queues the change from origin with its ActiveScheduleChange behind it.
func (s *ThermostatServer) noteActiveSchedule(ctx context.Context, hold *cluster.Storing, origin contract.Origin, handle []byte) {
	previous := s.activeScheduleHandle
	s.noteStore(ctx, hold, origin, []datatype.AttributeID{tdef.AttrActiveScheduleHandle}, func() { s.activeScheduleHandle = handle })
	s.thenEmit(ctx, hold, s.activeScheduleEvents(previous, handle))
}

// SetActiveScheduleHandle records the schedule the device follows now
// (nil for none), without the port: stored and reported through the change
// notifier, and with TEVT a change emits ActiveScheduleChange. A handle
// that names no stored schedule is refused ([specserver.ErrInvalidValue]).
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetActiveScheduleHandle(ctx context.Context, handle []byte) error {
	defer s.changes.PauseChanges()()
	return s.setActiveScheduleHandle(hostcall.Enter(ctx), nil, handle)
}

// setActiveScheduleHandle is [ThermostatServer.SetActiveScheduleHandle] as
// a part of the host set tx collects (internal/changetx), nil outside one. It
// tells nothing: the caller does.
func (s *ThermostatServer) setActiveScheduleHandle(ctx context.Context, tx *changetx.Tx, handle []byte) error {
	if s.features&tdef.FeatureMatterScheduleConfiguration == 0 {
		return spec.Errorf(contract.StatusUnsupportedAttribute, "thermo: ActiveScheduleHandle needs the MatterScheduleConfiguration feature")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if handle != nil {
		if _, ok := scheduleWithHandle(s.schedules, handle); !ok {
			return fmt.Errorf("%w: schedule handle %s names no schedule", specserver.ErrInvalidValue, handleKey(handle))
		}
	}
	s.noteActiveSchedule(ctx, changetx.Or(tx, &s.changes).Locked(&s.mu), contract.OriginHostSet, bytes.Clone(handle))
	return nil
}

// Schedules returns a copy of the stored schedules.
func (s *ThermostatServer) Schedules() []tdef.ScheduleStruct {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return deepcopy.Each(s.schedules)
}

// ActiveScheduleHandle returns the ActiveScheduleHandle, nil for null.
func (s *ThermostatServer) ActiveScheduleHandle() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return bytes.Clone(s.activeScheduleHandle)
}

// scheduleRequest normalises the SetActiveScheduleRequest payload: the
// bridge decodes it through the generated definition.
func scheduleRequest(fields any) (tdef.SetActiveScheduleRequestRequest, error) {
	switch v := fields.(type) {
	case tdef.SetActiveScheduleRequestRequest:
		return v, nil
	case *tdef.SetActiveScheduleRequestRequest:
		if v != nil {
			return *v, nil
		}
	}
	return tdef.SetActiveScheduleRequestRequest{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: SetActiveScheduleRequest carried %T", fields)
}

// handleSetActiveScheduleRequest is matter.js handleSetActiveScheduleRequest
// (ThermostatServer.ts:571-580 at 2fc8945be): a handle that names no stored
// schedule is INVALID_COMMAND, else the handle is stored. Before it is
// stored the [tdef.SchedulePort] switches the device (its refusal answers the
// command and stores nothing; chip's delegate, matter.js has no port); the
// handle is reported, and with the Events feature a changed handle emits
// ActiveScheduleChange with the previous and the new handle (events.go).
func (s *ThermostatServer) handleSetActiveScheduleRequest(ctx context.Context, fields any) error {
	req, err := scheduleRequest(fields)
	if err != nil {
		return err
	}
	defer s.command()()
	s.mu.RLock()
	_, known := scheduleWithHandle(s.schedules, req.ScheduleHandle)
	s.mu.RUnlock()
	if !known {
		return spec.Errorf(contract.StatusInvalidCommand, "thermo: schedule handle %s names no schedule", handleKey(req.ScheduleHandle))
	}
	handle := bytes.Clone(req.ScheduleHandle)
	if s.schedulePort != nil {
		if err := s.changes.CallPort(ctx, func(ctx context.Context) error {
			return s.schedulePort.SetActiveSchedule(ctx, bytes.Clone(handle))
		}); err != nil {
			return sinkError("SetActiveScheduleRequest", err)
		}
	}
	s.mu.Lock()
	// SetSchedules takes no op: a list the host stored while the port ran
	// may have dropped the handle, and a dangling one is never stored.
	if _, ok := scheduleWithHandle(s.schedules, handle); !ok {
		s.mu.Unlock()
		return spec.Errorf(contract.StatusInvalidCommand, "thermo: schedule handle %s was removed while the device switched to it", handleKey(handle))
	}
	s.noteActiveSchedule(ctx, s.changes.Locked(&s.mu), contract.OriginFrom(ctx), handle)
	s.mu.Unlock()
	s.logger().InfoContext(ctx, "matter.thermostat.active_schedule", slog.String("schedule_handle", handleKey(handle)))
	return nil
}
