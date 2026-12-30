// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import "thingfabric.dev/go-fabric/contract"

// HasBuiltinMaterializer reports whether this package installed a
// materialiser for the built-in class, for the external tests.
func HasBuiltinMaterializer(class contract.MeasurementClass) bool {
	_, ok := builtinMaterializers[class]
	return ok
}

// VersionOf is the profile a materialiser builds its servers at.
var VersionOf = version

// WhToMilliWattHours exposes the energy conversion's bounds to the tests.
var WhToMilliWattHours = whToMilliWattHours

// SourcedBooleanState and SourcedOccupancy build the servers the boolean
// measurement classes materialise, typed, for the external tests.
var (
	SourcedBooleanState = sourcedBooleanState
	SourcedOccupancy    = sourcedOccupancy
)
