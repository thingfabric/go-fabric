// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg

import (
	"context"
	"fmt"
	"maps"
	"slices"

	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes keeps chip's state
// machine.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing — every value is checked against its attribute's type and
// the server's rules before any is applied — and no Delegate is asked.
//   - CurrentSensitivityLevel is [Server.SetCurrentSensitivityLevel]'s:
//     below SupportedSensitivityLevels (chip .cpp:324).
//   - AlarmsEnabled is a subset of AlarmsSupported; an alarm it disables
//     leaves AlarmsActive and AlarmsSuppressed, as EnableDisableAlarm's
//     state change does without its delegate calls (.cpp:155-206).
//   - AlarmsActive is [Server.SetAlarmsActive]'s: enabled alarms only
//     (.cpp:339-357); AlarmsSuppressed is a subset of AlarmsActive, with
//     SPRS.
//   - SensorFault is [Server.SetSensorFault]'s: the SensorFault event goes
//     out with it (.cpp:302-319).
//
// A change of the alarm state emits AlarmsStateChanged. SupportedSensitivityLevels,
// DefaultSensitivityLevel and AlarmsSupported are the configuration's: a
// different value is refused ([specserver.ErrNotHeld]). ctx is the host's,
// entered as [Server.SetCurrentSensitivityLevel] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids := slices.Sorted(maps.Keys(values))
	checked := make(map[datatype.AttributeID]any, len(ids))
	for _, id := range ids {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		checked[id] = v
	}
	for _, id := range ids {
		switch id {
		case def.AttrSupportedSensitivityLevels, def.AttrDefaultSensitivityLevel, def.AttrAlarmsSupported:
			if fixed, _ := s.srv.Value(id); !sameUint8(checked[id], fixed) {
				return fmt.Errorf("%w: boolcfg: attribute 0x%04X is fixed at %v", specserver.ErrNotHeld, id, fixed)
			}
		}
	}
	// The state is read, judged and stored under one hold of s.mu, so a
	// command's change that lands meanwhile is neither reverted by a value
	// this call did not name nor judged against a stale one
	// (R2-P6-conc-1586).
	s.mu.Lock()
	level, enabled, active, suppressed := s.current, s.enabled, s.active, s.suppressed
	var fault *def.SensorFaultBitmap
	for _, id := range ids {
		switch v := checked[id]; id {
		case def.AttrCurrentSensitivityLevel:
			level, _ = v.(uint8)
			if level >= s.supported {
				s.mu.Unlock()
				return fmt.Errorf("%w: CurrentSensitivityLevel %d ≥ %d", ErrInvalidConfig, level, s.supported)
			}
		case def.AttrAlarmsEnabled:
			enabled = def.AlarmModeBitmap(asUint8(v))
		case def.AttrAlarmsActive:
			active = def.AlarmModeBitmap(asUint8(v))
		case def.AttrAlarmsSuppressed:
			suppressed = def.AlarmModeBitmap(asUint8(v))
		case def.AttrSensorFault:
			n, _ := v.(uint16) // a map16 per CheckSet
			f := def.SensorFaultBitmap(n)
			fault = &f
		}
	}
	if err := s.checkAlarms(checked, &enabled, &active, &suppressed); err != nil {
		s.mu.Unlock()
		return err
	}
	alarmsMoved := s.active != active || s.suppressed != suppressed
	s.current, s.enabled, s.active, s.suppressed = level, enabled, active, suppressed
	s.mu.Unlock()
	// Only what the call named, and the alarms an AlarmsEnabled moves.
	stored := map[datatype.AttributeID]any{
		def.AttrCurrentSensitivityLevel: level,
		def.AttrAlarmsEnabled:           enabled,
		def.AttrAlarmsActive:            active,
		def.AttrAlarmsSuppressed:        suppressed,
	}
	_, enabledSet := checked[def.AttrAlarmsEnabled]
	for id := range stored {
		_, named := checked[id]
		derived := enabledSet && (id == def.AttrAlarmsActive || id == def.AttrAlarmsSuppressed)
		if !named && !derived {
			delete(stored, id)
		}
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it (F-db91886c-10).
	tx := s.srv.Begin(ctx)
	defer tx.Commit()
	s.publish(ctx, tx, contract.OriginHostSet, stored)
	if alarmsMoved && s.hasAlarms() {
		s.alarmsStateChanged(ctx)
	}
	if fault != nil {
		s.setSensorFault(ctx, tx, *fault)
	}
	return nil
}

// checkAlarms applies the AlarmsEnabled rule to the alarm values of a
// SetAttributes and checks the three against each other; the caller holds
// s.mu.
func (s *Server) checkAlarms(checked map[datatype.AttributeID]any, enabled, active, suppressed *def.AlarmModeBitmap) error {
	if _, set := checked[def.AttrAlarmsEnabled]; set {
		if *enabled&^s.alarmsSup != 0 {
			return fmt.Errorf("%w: AlarmsEnabled 0x%02X outside AlarmsSupported 0x%02X", ErrInvalidConfig, *enabled, s.alarmsSup)
		}
		if _, a := checked[def.AttrAlarmsActive]; !a {
			*active &= *enabled
		}
		if _, sp := checked[def.AttrAlarmsSuppressed]; !sp {
			*suppressed &= *enabled
		}
	}
	if *active&^*enabled != 0 {
		return fmt.Errorf("%w: 0x%02X (enabled 0x%02X)", ErrNotEnabled, *active, *enabled)
	}
	if *suppressed&^*active != 0 {
		return fmt.Errorf("%w: AlarmsSuppressed 0x%02X outside AlarmsActive 0x%02X", ErrInvalidConfig, *suppressed, *active)
	}
	return nil
}

// asUint8 is a checked 8-bit bitmap in its stored form.
func asUint8(v any) uint8 {
	n, _ := v.(uint8)
	return n
}

// sameUint8 compares a checked 8-bit value with a stored one of the
// attribute's Go type (a uint8 or the bitmap type the server stores).
func sameUint8(checked, stored any) bool {
	switch v := stored.(type) {
	case uint8:
		return checked == v
	case def.AlarmModeBitmap:
		return checked == uint8(v)
	default:
		return false
	}
}
