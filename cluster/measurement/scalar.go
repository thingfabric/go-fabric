// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import (
	"context"
	"errors"
	"fmt"
	"math"

	"thingfabric.dev/go-fabric/cluster/spec"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// ErrNoSource is a constructor's refusal of a configuration without the
// source its server reads.
var ErrNoSource = errors.New("measurement: the server needs a Source")

// readOnly is what the servers of this package have in common beside their
// reads: every attribute is "R V", no cluster has a command, and the
// description names the served attributes that move.
type readOnly struct {
	elements *specserver.Elements
	moving   []datatype.AttributeID
}

// boundServer is the common part over what bound holds in p's version; of
// moving, the attributes a change of the source changes, those it serves are
// reported.
func boundServer(p *schema.VersionProfile, bound elements, moving ...datatype.AttributeID) (*readOnly, error) {
	inst, err := bound.At(p)
	if err != nil {
		return nil, err
	}
	return readOnlyServer(inst, moving...), nil
}

// readOnlyServer is a server over elements; moving as in [boundServer].
func readOnlyServer(elements *specserver.Elements, moving ...datatype.AttributeID) *readOnly {
	r := &readOnly{elements: elements}
	for _, id := range moving {
		if elements.Serves(id) {
			r.moving = append(r.moving, id)
		}
	}
	return r
}

// MatterWrite refuses the write as the definition answers it (see
// refuseWrite).
func (r *readOnly) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return nil, refuseWrite(r.elements, attrID, value)
}

// MatterInvoke refuses every command: the cluster has none.
func (r *readOnly) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterDescribe implements [contract.ClusterServer].
func (r *readOnly) MatterDescribe() contract.ClusterDescription {
	d := r.elements.MatterDescribe()
	d.Reportable = r.moving
	return d
}

// scalarServer is a cluster of one reading: MeasuredValue from a source,
// null while the source has none, between a fixed MinMeasuredValue and
// MaxMeasuredValue, with Tolerance 0. matter.js adds nothing to the
// generated behavior of these clusters (packages/node/src/behaviors/
// flow-measurement/FlowMeasurementServer.ts and its siblings at
// 2fc8945be): every attribute is host state. Nothing is cached here; the
// source is asked on every read.
//
// It keeps no [contract.DataVersionTracker], as no server of this package
// does: it holds no value of its own to know a change by. The endpoint
// keeps the cluster's version, on the root and the Aggregator as on a
// bridged endpoint, and the bridge advances it when the source notifies
// (OnMatterValueChanged).
type scalarServer struct {
	*readOnly
	src contract.FloatMeasurementSource
	scale
}

// scale is a cluster's wire range and unit.
type scale struct {
	// lowest and highest are MinMeasuredValue and MaxMeasuredValue, of the
	// attribute's type; wire brings a reading into that type and range.
	lowest, highest any
	wire            func(reading float64) any
}

func newScalar(p *schema.VersionProfile, bound elements, src contract.FloatMeasurementSource, s scale) (scalarServer, error) {
	if src == nil {
		return scalarServer{}, ErrNoSource
	}
	inst, err := bound.At(p)
	if err != nil {
		return scalarServer{}, err
	}
	return scalarServer{readOnly: readOnlyServer(inst, attrMeasuredValue), src: src, scale: s}, nil
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by forwarding
// the source's notifier.
func (s *scalarServer) OnMatterValueChanged(cb func(ctx context.Context)) func() {
	return onSourceChanged(s.src, cb)
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *scalarServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrMeasuredValue:
		if v, ok := reading(ctx, s.src); ok {
			return s.wire(v), true
		}
		return nil, true
	case attrMinMeasuredValue:
		return s.lowest, true
	case attrMaxMeasuredValue:
		return s.highest, true
	case attrTolerance:
		return uint16(0), true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.elements.ReadGlobal(attrID)
	}
	return nil, false
}

// reading is src's current value; a NaN reading is no reading.
//
// A server without one answers a nullable attribute with null (nil, true),
// so the dispatcher encodes TLV null and Success: the value is unknown for now.
// (nil, false) would say that the server does not have the attribute, which its
// definition lists.
func reading(ctx context.Context, src contract.FloatMeasurementSource) (float64, bool) {
	v, ok := src.MatterFloatValue(ctx)
	return v, ok && !math.IsNaN(v)
}

// onSourceChanged subscribes cb to src's notifier: the server of a source
// that is a [contract.ChangeNotifier] reports the source's changes as its
// own, on an endpoint that does not know the source — the root, the
// Aggregator — as well. It returns a no-op unsubscribe when src cannot
// notify; cb gets the context the source notifies under.
func onSourceChanged(src any, cb func(ctx context.Context)) func() {
	if n, ok := src.(contract.ChangeNotifier); ok && n != nil {
		return n.OnMatterValueChanged(cb)
	}
	return func() {}
}

// boundedInt64 rounds v and holds it inside [lo, hi], so an implausible or
// infinite reading reads as the attribute's bound and never reaches a
// float-to-integer conversion outside int64's range. lo and hi must be
// exact as float64 (a power of two, or below 2^53); v must not be NaN.
func boundedInt64(v float64, lo, hi int64) int64 {
	v = math.Round(v)
	if v >= float64(hi) {
		return hi
	}
	if v <= float64(lo) {
		return lo
	}
	return int64(v)
}

// boundedUint16 is boundedInt64 for an attribute that is a uint16.
func boundedUint16(v float64, lo, hi uint16) uint16 {
	return uint16(boundedInt64(v, int64(lo), int64(hi))) //nolint:gosec // held to [lo, hi]
}

// The wire ranges.
//
// Temperature: absolute zero, and chip's ceiling
// (TemperatureMeasurementCluster.cpp:27-28 at 043d5633,
// kMaxMeasuredValueRange). The null of a nullable int16 is -32768, the
// bottom of the range, not 32767.
//
// Humidity: 0 to 100 percent in hundredths.
//
// Illuminance: 1 is the smallest value that is a reading — 0 stands for
// too low to be measured — and 0xFFFF the null.
//
// Pressure: 0 hPa, the vacuum, rather than int16's bottom, which misleads
// a strict controller; 32766, within MaxMeasuredValue's
// "minMeasuredValue + 1 to 32767" (matter.js
// pressure-measurement.element.ts:31-33 at 2fc8945be). chip holds the
// minimum to 32766 (PressureMeasurementCluster.cpp:26 at 043d5633).
const (
	temperatureMin int16  = -27315
	temperatureMax int16  = 32766
	humidityMin    uint16 = 0
	humidityMax    uint16 = 10000
	illuminanceMin uint16 = 1
	illuminanceMax uint16 = 0xFFFE
	pressureMin    int16  = 0
	pressureMax    int16  = 32766
)

// --- TemperatureMeasurement (0x0402) -----------------------------------

// TemperatureServer projects a [contract.FloatMeasurementSource]
// onto Matter TemperatureMeasurement. The model unit is °C; the wire
// unit is int16 in 0.01 °C per Matter §2.3.4.1. Saturates at int16
// boundaries; an absent observation reads null.
type TemperatureServer struct{ scalarServer }

// TemperatureConfig carries the construction parameters of [NewTemperature].
type TemperatureConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the reading the server projects.
	Source contract.FloatMeasurementSource
}

// NewTemperature is a TemperatureServer over cfg.Source; [ErrNoSource]
// without one.
func NewTemperature(cfg TemperatureConfig) (*TemperatureServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.TemperatureConfig"); err != nil {
		return nil, err
	}
	s, err := newScalar(cfg.Version, tempInst, cfg.Source, scale{
		lowest: temperatureMin, highest: temperatureMax,
		// The one encoder the thermostat attributes share with this cluster.
		wire: func(celsius float64) any { return thermostatdef.CelsiusToInt16(celsius) },
	})
	if err != nil {
		return nil, err
	}
	return &TemperatureServer{s}, nil
}

// --- RelativeHumidityMeasurement (0x0405) ------------------------------

// HumidityServer projects a [contract.FloatMeasurementSource]
// onto Matter RelativeHumidityMeasurement. Model unit: percent (0-100);
// wire unit: uint16 in 0.01 % per Matter §2.6.4.1. Clamped to
// [0, 10000] to keep the value valid even when the source DP reports
// a slightly out-of-range humidity.
type HumidityServer struct{ scalarServer }

// HumidityConfig carries the construction parameters of [NewHumidity].
type HumidityConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the reading the server projects.
	Source contract.FloatMeasurementSource
}

// NewHumidity is a HumidityServer over cfg.Source; [ErrNoSource] without
// one.
func NewHumidity(cfg HumidityConfig) (*HumidityServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.HumidityConfig"); err != nil {
		return nil, err
	}
	s, err := newScalar(cfg.Version, humidityInst, cfg.Source, scale{
		lowest: humidityMin, highest: humidityMax,
		wire: func(percent float64) any { return boundedUint16(percent*100, humidityMin, humidityMax) },
	})
	if err != nil {
		return nil, err
	}
	return &HumidityServer{s}, nil
}

// --- IlluminanceMeasurement (0x0400) -----------------------------------

// IlluminanceServer projects a [contract.FloatMeasurementSource]
// onto Matter IlluminanceMeasurement. Model unit: lux. Wire unit:
// uint16 = round(10000 * log10(lux) + 1), bounded to [1, 0xFFFE]
// per Matter §2.2.5.1. Sub-lux readings, zero and negative input map to 1.
type IlluminanceServer struct{ scalarServer }

// IlluminanceConfig carries the construction parameters of [NewIlluminance].
type IlluminanceConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the reading the server projects.
	Source contract.FloatMeasurementSource
}

// NewIlluminance is an IlluminanceServer over cfg.Source; [ErrNoSource]
// without one.
func NewIlluminance(cfg IlluminanceConfig) (*IlluminanceServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.IlluminanceConfig"); err != nil {
		return nil, err
	}
	s, err := newScalar(cfg.Version, illuminanceInst, cfg.Source, scale{
		lowest: illuminanceMin, highest: illuminanceMax,
		wire: func(lux float64) any {
			return boundedUint16(10000*math.Log10(max(lux, 1))+1, illuminanceMin, illuminanceMax)
		},
	})
	if err != nil {
		return nil, err
	}
	return &IlluminanceServer{s}, nil
}

// --- PressureMeasurement (0x0403) --------------------------------------

// PressureServer projects a [contract.FloatMeasurementSource]
// onto Matter PressureMeasurement. Model unit: hPa (= mbar = 100 Pa).
// Wire unit: int16 deci-kPa — Matter §2.4.5.1 defines
// `MeasuredValue = 10 x Pressure [kPa]`, so one wire unit is 0.1 kPa =
// 100 Pa = exactly 1 hPa and the model value passes through rounded.
// Mirrors matter.js
// `packages/model/src/standard/resources/pressure-measurement.resource.ts:27`.
//
// The value is held to the range the server advertises: MeasuredValue is
// "minMeasuredValue to maxMeasuredValue" (pressure-measurement.element.ts
// :24-25 at 2fc8945be), and a value below it used to reach the wire —
// -32768 is a nullable int16's null. Typical atmospheric pressure
// (950-1050 hPa) maps to 950-1050 wire units.
type PressureServer struct{ scalarServer }

// PressureConfig carries the construction parameters of [NewPressure].
type PressureConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the reading the server projects.
	Source contract.FloatMeasurementSource
}

// NewPressure is a PressureServer over cfg.Source; [ErrNoSource] without
// one.
func NewPressure(cfg PressureConfig) (*PressureServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.PressureConfig"); err != nil {
		return nil, err
	}
	s, err := newScalar(cfg.Version, pressureInst, cfg.Source, scale{
		lowest: pressureMin, highest: pressureMax,
		wire: func(hPa float64) any {
			return int16(boundedInt64(hPa, int64(pressureMin), int64(pressureMax))) //nolint:gosec // held to the range
		},
	})
	if err != nil {
		return nil, err
	}
	return &PressureServer{s}, nil
}

// Every scalar server is a cluster server and forwards its source's
// notifier.
var (
	_ contract.ClusterServer  = (*scalarServer)(nil)
	_ contract.ChangeNotifier = (*scalarServer)(nil)
)
