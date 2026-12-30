// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// --- FlowMeasurement (0x0404) ------------------------------------------

// Flow wire range. MeasuredValue, MinMeasuredValue and MaxMeasuredValue
// are nullable uint16 (quality X, matter.js
// packages/model/src/standard/elements/flow-measurement.element.ts:15-27),
// so 0xFFFF is the null sentinel and 65534 is the largest value the wire
// can carry. MinMeasuredValue is constrained "max 65533" and
// MaxMeasuredValue "min minMeasuredValue + 1"; 0 / 65534 is the widest
// pair both constraints allow.
const (
	flowMinMeasuredValue uint16 = 0
	flowMaxMeasuredValue uint16 = 65534
)

// FlowServer projects a [contract.FloatMeasurementSource] onto Matter
// FlowMeasurement (0x0404), the one mandatory application cluster of the
// FlowSensor device type (0x0306) and an optional one on Pump (0x0303).
//
// Model unit: m³/h. Wire unit: uint16 with `MeasuredValue = 10 x Flow`
// (matter.js packages/model/src/standard/resources/flow-measurement.resource.ts:19-24),
// so one wire unit is 0.1 m³/h. The value is rounded and clamped to
// [0, 65534]: a flow cannot be negative on this cluster, and 65535 is the
// null sentinel a real reading must never collide with.
type FlowServer struct{ scalarServer }

// FlowConfig carries the construction parameters of [NewFlow].
type FlowConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the reading the server projects.
	Source contract.FloatMeasurementSource
}

// NewFlow is a FlowServer over cfg.Source; [ErrNoSource] without one.
func NewFlow(cfg FlowConfig) (*FlowServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.FlowConfig"); err != nil {
		return nil, err
	}
	s, err := newScalar(cfg.Version, flowInst, cfg.Source, scale{
		lowest: flowMinMeasuredValue, highest: flowMaxMeasuredValue,
		wire: func(m3h float64) any { return boundedUint16(m3h*10, flowMinMeasuredValue, flowMaxMeasuredValue) },
	})
	if err != nil {
		return nil, err
	}
	return &FlowServer{s}, nil
}
