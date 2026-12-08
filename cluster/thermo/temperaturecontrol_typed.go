// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package thermo

import (
	"context"
	"fmt"
	"maps"
	"slices"

	tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// The typed server's optional interfaces: Handle ([specserver.SelfHeld]), Emit
// ([specserver.Events]) and SetBeforeWrite ([specserver.WriteVeto]); SetAttributes is
// the setters'.
var (
	_ specserver.AttributeSetter   = (*TemperatureControlServer)(nil)
	_ specserver.CommandRegistrar  = (*TemperatureControlServer)(nil)
	_ specserver.EventEmitting     = (*TemperatureControlServer)(nil)
	_ specserver.BeforeWriteSetter = (*TemperatureControlServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// change, all or nothing — TemperatureSetpoint
// ([TemperatureControlServer.SetTemperatureSetpoint], TN) and
// SelectedTemperatureLevel
// ([TemperatureControlServer.SetSelectedTemperatureLevel], TL), each
// checked against the cluster's rules before either is applied. The
// limits, Step and SupportedTemperatureLevels are the configuration's
// ([specserver.ErrNotHeld]).
func (s *TemperatureControlServer) SetAttributes(patch specserver.Patch) error {
	values := patch.AttributeValues()
	var apply []func() error
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case tc.AttrTemperatureSetpoint:
			t, _ := v.(int16)
			if err := s.checkTarget(t); err != nil {
				return fmt.Errorf("%w: %w", ErrTemperatureControlValue, err)
			}
			apply = append(apply, func() error { return s.SetTemperatureSetpoint(t) })
		case tc.AttrSelectedTemperatureLevel:
			l, _ := v.(uint8)
			if err := s.checkLevel(l); err != nil {
				return fmt.Errorf("%w: %w", ErrTemperatureControlValue, err)
			}
			apply = append(apply, func() error { return s.SetSelectedTemperatureLevel(l) })
		default:
			return fmt.Errorf("%w: thermo: TemperatureControl attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
	}
	for _, fn := range apply {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar] ([specserver.SelfHeld.Handle]).
func (s *TemperatureControlServer) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. TemperatureControl defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
func (s *TemperatureControlServer) EmitEvent(eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(s.Elements, eventID, data)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter] ([specserver.WriteVeto]).
func (s *TemperatureControlServer) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
