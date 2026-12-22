// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo

import (
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/surface"
)

// Ahead declares the Thermostat server's elements that implement rows of
// the "Ahead of matter.js" register (notes/parity/by_design.md): a host
// that selects one of these features enables its row in
// surface.Policies.Extensions, or the device layer refuses the composition
// (surface.ErrExtensionNotEnabled, ADR 0030 decision 3).
//
//   - BD-chip-Thermostat-Events: the Events feature
//     ([tdef.FeatureEvents]). The register's matter.js marker:
//     "`ThermostatServer.ts:262` at `effbe2151`: implemented in matter.js
//     behind a forward gate, not released" (the `thermostat-events` gate
//     line; owner decision 291).
//
// ThermostatSuggestions ([tdef.FeatureThermostatSuggestions]) is no row: matter.js
// serves it (packages/node/src/behaviors/thermostat/ThermostatServer.ts:2245-2277
// at effbe2151, #setupSuggestions), and its row
// BD-chip-Thermostat-Suggestions closed caught up (owner decision 336).
// MatterScheduleConfiguration ([tdef.FeatureMatterScheduleConfiguration]) is no row either:
// matter.js released it (#5044; no forward gate in ThermostatServer.ts's
// initialize at effbe2151), and its row BD-chip-Thermostat-Schedules closed
// caught up; the ID is no extension any more.
//
// The features' attributes, commands and events follow from the feature
// bits; the rows add no further optional element.
var Ahead = surface.AheadSet{
	"BD-chip-Thermostat-Events": {Features: uint32(tdef.FeatureEvents)},
}
