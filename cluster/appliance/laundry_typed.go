// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes holds the
// servers' rules.
var (
	_ specserver.AttributeSetter   = (*WasherServer)(nil)
	_ specserver.CommandRegistrar  = (*WasherServer)(nil)
	_ specserver.EventEmitting     = (*WasherServer)(nil)
	_ specserver.BeforeWriteSetter = (*WasherServer)(nil)
	_ specserver.AttributeSetter   = (*DryerServer)(nil)
	_ specserver.CommandRegistrar  = (*DryerServer)(nil)
	_ specserver.EventEmitting     = (*DryerServer)(nil)
	_ specserver.BeforeWriteSetter = (*DryerServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change
// of SpinSpeedCurrent and NumberOfRinses, all or nothing, checked as
// [WasherServer.SetSpinSpeedCurrent] and [WasherServer.SetNumberOfRinses]
// check them, stored and reported; the Listener is not called.
// SpinSpeeds and SupportedRinses are the configuration's: a different
// value is refused ([specserver.ErrNotHeld]). ctx is the host's, entered
// as [WasherServer.SetSpinSpeedCurrent] enters it.
func (s *WasherServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case lwc.AttrSpinSpeeds, lwc.AttrSupportedRinses:
			if !s.isConfigured(id, v) {
				return fmt.Errorf("%w: laundrywashercontrols: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
			}
		case lwc.AttrSpinSpeedCurrent:
			var spin *uint8
			if n, ok := v.(uint8); ok {
				spin = &n
			}
			if err := s.checkSpin(spin); err != nil {
				return err
			}
		case lwc.AttrNumberOfRinses:
			n, _ := v.(uint8)
			if err := s.checkRinses(lwc.NumberOfRinsesEnum(n)); err != nil {
				return err
			}
		}
	}
	return s.srv.SetAttributes(ctx, specbase.Values(values))
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change
// of SelectedDrynessLevel, checked as [DryerServer.SetSelectedDrynessLevel]
// checks it, stored and reported; the Listener is not called.
// SupportedDrynessLevels is the configuration's: a different value is
// refused ([specserver.ErrNotHeld]). ctx is the host's, entered as
// [WasherServer.SetSpinSpeedCurrent] enters it.
func (s *DryerServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case ldc.AttrSupportedDrynessLevels:
			if !s.isConfigured(uint32(id), v) {
				return fmt.Errorf("%w: laundrydryercontrols: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
			}
		case ldc.AttrSelectedDrynessLevel:
			var level *ldc.DrynessLevelEnum
			if n, ok := v.(uint8); ok {
				l := ldc.DrynessLevelEnum(n)
				level = &l
			}
			if err := s.checkLevel(level); err != nil {
				return err
			}
		}
	}
	return s.srv.SetAttributes(ctx, specbase.Values(values))
}

// isConfigured reports whether v, a value [specserver.Elements.CheckSet]
// returned for SpinSpeeds or SupportedRinses, is the configured list:
// compared entry by entry, whether it arrives as the plain slice or in the
// list form the server stores.
func (s *WasherServer) isConfigured(id datatype.AttributeID, v any) bool {
	if id == lwc.AttrSpinSpeeds {
		got, ok := v.([]string)
		return ok && slices.Equal(got, s.speeds)
	}
	got, ok := listOf[lwc.NumberOfRinsesEnum](v)
	return ok && slices.Equal(got, s.rinses)
}

// isConfigured is [WasherServer.isConfigured] for SupportedDrynessLevels.
func (s *DryerServer) isConfigured(_ uint32, v any) bool {
	got, ok := listOf[ldc.DrynessLevelEnum](v)
	return ok && slices.Equal(got, s.levels)
}

// listOf is a list of T as a host gives it ([]T) or as the server stores
// it (uintList[T]).
func listOf[T spec.Unsigned](v any) ([]T, bool) {
	switch l := v.(type) {
	case []T:
		return l, true
	case uintList[T]:
		return []T(l), true
	default:
		return nil, false
	}
}
