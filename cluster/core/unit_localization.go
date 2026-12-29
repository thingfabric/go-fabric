// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"fmt"
	"slices"

	unitdef "thingfabric.dev/go-fabric/cluster/spec/unitlocalization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// UnitLocalizationConfig carries the construction parameters of a
// UnitLocalization server.
type UnitLocalizationConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// TemperatureUnit is the unit the node starts with: the one the host
	// persisted from an earlier write, say. nil is nothing configured:
	// Celsius when SupportedTemperatureUnits holds it, else its first
	// unit. A unit SupportedTemperatureUnits does not hold is refused.
	TemperatureUnit *unitdef.TempUnitEnum
	// SupportedTemperatureUnits lists the units a controller may choose
	// (2 to 3 of them, each once); empty (nil or zero length) is
	// [Celsius, Fahrenheit].
	SupportedTemperatureUnits []unitdef.TempUnitEnum
	// OnWrite, when set, is handed a controller-written TemperatureUnit
	// that passed the checks, before it is stored; the host persists it
	// here. An error refuses the write.
	OnWrite func(ctx context.Context, unit unitdef.TempUnitEnum) error
}

// NewUnitLocalization builds a UnitLocalization (0x002D) server on the
// generated definition (cluster/spec/unitlocalization, ADR 0013), with the
// TemperatureUnit feature.
//
// Mirrors matter.js packages/node/src/behaviors/unit-localization/
// UnitLocalizationServer.ts at 2fc8945be: the behavior
// .with("TemperatureUnit") (:16); initialize (:17-38) seeds
// SupportedTemperatureUnits with [Celsius, Fahrenheit] when it is empty or
// unset (:18-23), keeps a TemperatureUnit that is set and supported
// (:24-27), and otherwise starts at Celsius when the list holds it, else
// at the list's first unit (:29-31, :37). One rule departs, the same for
// the three localization servers: matter.js replaces a set unit the list
// lacks, with a warning (:32-36); here a configured TemperatureUnit is the
// host's explicit statement, and one the list lacks is refused with
// [ErrLocalizationConfig] — this layer holds no stored value of its own
// that could have gone stale (notes/parity/by_design.md
// BD-Matter-Localization-ConfiguredStartValueRefused).
//
// A written TemperatureUnit that SupportedTemperatureUnits does not hold
// is CONSTRAINT_ERROR: the model constraint is "in
// supportedTemperatureUnits" (matter.js packages/model/src/standard/
// elements/unit-localization.element.ts:24-27 at 2fc8945be), enforced by
// matter.js's validator (packages/node/src/behavior/state/validation/
// constraint.ts:157-168 at 2fc8945be) and by the generated runtime before
// the sink sees the value (specserver.Elements.ValidateWrite).
func NewUnitLocalization(cfg UnitLocalizationConfig) (*specserver.Server, error) {
	if err := versiondef.Check(cfg.Version, "core.UnitLocalizationConfig"); err != nil {
		return nil, err
	}
	supported := slices.Clone(cfg.SupportedTemperatureUnits)
	if len(supported) == 0 {
		supported = []unitdef.TempUnitEnum{unitdef.TempUnitCelsius, unitdef.TempUnitFahrenheit}
	}
	// Each unit once, as the model's text for the attribute has it (matter.js unit-localization.resource.ts:43-45
	// at 2fc8945be); neither matter.js's constraint ("2 to 3",
	// unit-localization.element.ts:29-35 at 2fc8945be) nor connectedhomeip
	// (UnitLocalizationCluster.cpp:52-66 at 043d5633, the size alone)
	// checks it.
	if sorted := slices.Sorted(slices.Values(supported)); len(slices.Compact(sorted)) != len(supported) {
		return nil, fmt.Errorf("%w: UnitLocalization: SupportedTemperatureUnits %v lists a unit twice", ErrLocalizationConfig, supported)
	}
	var unit unitdef.TempUnitEnum
	switch {
	case cfg.TemperatureUnit != nil:
		unit = *cfg.TemperatureUnit
		if !slices.Contains(supported, unit) {
			return nil, fmt.Errorf("%w: UnitLocalization: TemperatureUnit %d not in SupportedTemperatureUnits %v", ErrLocalizationConfig, unit, supported)
		}
	case slices.Contains(supported, unitdef.TempUnitCelsius):
		unit = unitdef.TempUnitCelsius
	default:
		unit = supported[0]
	}
	srv, err := specserver.New(unitdef.Definition(cfg.Version), specserver.Selection{Features: uint32(unitdef.FeatureTemperatureUnit)}, specserver.Config{
		Sink: unitSink{onWrite: cfg.OnWrite},
		Initial: map[datatype.AttributeID]any{
			unitdef.AttrTemperatureUnit:           unit,
			unitdef.AttrSupportedTemperatureUnits: enumList[unitdef.TempUnitEnum](supported),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("core: UnitLocalization: %w", err)
	}
	return srv, nil
}

// unitSink hands a written TemperatureUnit to the host. Membership in
// SupportedTemperatureUnits is the runtime's "in" constraint, refused
// before the sink is called.
type unitSink struct {
	onWrite func(ctx context.Context, unit unitdef.TempUnitEnum) error
}

// MatterWriteAttribute implements [specserver.Sink]; TemperatureUnit, stored as
// a uint8, is the only writable attribute.
func (s unitSink) MatterWriteAttribute(ctx context.Context, _ datatype.AttributeID, value any) error {
	v, _ := value.(uint8)
	if s.onWrite != nil {
		if err := s.onWrite(ctx, unitdef.TempUnitEnum(v)); err != nil {
			return fmt.Errorf("core: UnitLocalization: %w", err)
		}
	}
	return nil
}
