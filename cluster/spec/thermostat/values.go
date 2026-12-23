// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package thermostat is the generated definition of the Matter Thermostat
// cluster (definition_gen.go, server_gen.go) and the value helpers a host
// encoding its temperatures needs (values.go).
package thermostat

import "math"

// CelsiusToInt16 converts a Celsius temperature to the Matter wire
// encoding (int16 × 0.01 °C). Clamps to [−27315, 32766] rather than
// the raw int16 limits: the range MinMeasuredValue allows
// (Matter §2.3.4.1), from absolute zero, −273.15 °C, to 327.66 °C.
// −32768, the null of a nullable int16, lies below it.
// Mirrors matter.js packages/model/src/standard/elements/
// temperature-measurement.element.ts:19-22 at effbe2151 and
// connectedhomeip src/app/clusters/temperature-measurement-server/
// TemperatureMeasurementCluster.cpp:26, TemperatureMeasurementCluster.cpp:28 at 043d5633
// (kMinMeasuredValueRange, kMaxMeasuredValueRange).
//
// One encoder for the thermostat setpoints and limits and the
// TemperatureMeasurement server (cluster/measurement calls it): two
// encoders for one wire format can round a boundary differently without
// anything failing. It lives in the generated package, beside the
// definition, so a declaration-only host reaches it without a server
// package.
func CelsiusToInt16(c float64) int16 {
	v := math.Round(c * 100)
	if v > 32766 { // chip kMaxMeasuredValueRange; a nullable int16's null is -32768
		return 32766
	}
	if v < -27315 { // −273.15 °C absolute-zero floor per chip kMinMeasuredValueRange
		return -27315
	}
	return int16(v)
}
