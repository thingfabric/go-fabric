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
//     below SupportedSensitivityLevels (connectedhomeip
//     BooleanStateConfigurationCluster.cpp:324, the file of the lines below).
//   - AlarmsEnabled is a subset of AlarmsSupported; an alarm it disables
//     leaves AlarmsActive and AlarmsSuppressed, as EnableDisableAlarm's
//     state change does without its delegate calls (.cpp:156-211).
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
	return s.change(ctx, func() error {
		held := s.stateLocked()
		next := held
		next.FromAttributeValues(func(id datatype.AttributeID) (any, bool) {
			v, named := checked[id]
			return v, named
		})
		named := func(id datatype.AttributeID) bool {
			_, ok := checked[id]
			return ok
		}
		for _, fixed := range []struct {
			id         datatype.AttributeID
			held, next uint8
		}{
			{def.AttrSupportedSensitivityLevels, held.SupportedSensitivityLevels, next.SupportedSensitivityLevels},
			{def.AttrDefaultSensitivityLevel, held.DefaultSensitivityLevel, next.DefaultSensitivityLevel},
			{def.AttrAlarmsSupported, uint8(held.AlarmsSupported), uint8(next.AlarmsSupported)},
		} {
			if fixed.next != fixed.held {
				return fmt.Errorf("%w: boolcfg: attribute 0x%04X is fixed at %v", specserver.ErrNotHeld, fixed.id, fixed.held)
			}
		}
		if named(def.AttrCurrentSensitivityLevel) && next.CurrentSensitivityLevel >= s.supported {
			return fmt.Errorf("%w: CurrentSensitivityLevel %d ≥ %d", ErrInvalidConfig, next.CurrentSensitivityLevel, s.supported)
		}
		if named(def.AttrAlarmsEnabled) {
			if next.AlarmsEnabled&^s.alarmsSup != 0 {
				return fmt.Errorf("%w: AlarmsEnabled 0x%02X outside AlarmsSupported 0x%02X", ErrInvalidConfig, next.AlarmsEnabled, s.alarmsSup)
			}
			if !named(def.AttrAlarmsActive) {
				next.AlarmsActive &= next.AlarmsEnabled
			}
			if !named(def.AttrAlarmsSuppressed) {
				next.AlarmsSuppressed &= next.AlarmsEnabled
			}
		}
		if next.AlarmsActive&^next.AlarmsEnabled != 0 {
			return fmt.Errorf("%w: 0x%02X (enabled 0x%02X)", ErrNotEnabled, next.AlarmsActive, next.AlarmsEnabled)
		}
		if next.AlarmsSuppressed&^next.AlarmsActive != 0 {
			return fmt.Errorf("%w: AlarmsSuppressed 0x%02X outside AlarmsActive 0x%02X", ErrInvalidConfig, next.AlarmsSuppressed, next.AlarmsActive)
		}
		// One change of what the call named and what follows from it. A
		// level the call does not name is left alone: a controller's write
		// of it does not wait for mu.
		change := def.Patch{AlarmsEnabled: &next.AlarmsEnabled, AlarmsActive: &next.AlarmsActive, AlarmsSuppressed: &next.AlarmsSuppressed}
		if named(def.AttrCurrentSensitivityLevel) {
			change.CurrentSensitivityLevel = &next.CurrentSensitivityLevel
		}
		if named(def.AttrSensorFault) {
			change.SensorFault = &next.SensorFault
		}
		tell := s.storeLocked(ctx, contract.OriginHostSet, change)
		if s.hasAlarms() && (held.AlarmsActive != next.AlarmsActive || held.AlarmsSuppressed != next.AlarmsSuppressed) {
			s.told.Add(s.alarmsStateChangedLocked(ctx))
		}
		if named(def.AttrSensorFault) {
			s.told.Add(s.sensorFaultEvent(ctx, next.SensorFault))
		}
		s.told.Add(tell)
		return nil
	})
}
