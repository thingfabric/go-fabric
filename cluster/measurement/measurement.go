// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package measurement contains generic, Source-driven cluster server
// implementations for the read-only Matter measurement clusters
// (Temperature, Humidity, Illuminance, Pressure, Flow, BooleanState,
// OccupancySensing, AirQuality). They project a typed measurement source
// from the host's rich-model layer
// onto Matter wire format without depending on any specific source
// type — a single MatterFloatMeasurementSource backs Temperature /
// Humidity / Illuminance / Pressure indistinguishably.
//
// Materialisation: the bridge calls [Materialize] for an
// [endpoint.Endpoint] whose Measurement field is non-nil and gets
// back a slice of [contract.ClusterServer] ready to attach
// to the dispatch table.
package measurement

import (
	"context"
	"fmt"
	"math"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/sensing"
	"thingfabric.dev/go-fabric/cluster/spec"
	aqdef "thingfabric.dev/go-fabric/cluster/spec/airquality"
	booldef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	co2def "thingfabric.dev/go-fabric/cluster/spec/carbondioxideconcentrationmeasurement"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	flowdef "thingfabric.dev/go-fabric/cluster/spec/flowmeasurement"
	illdef "thingfabric.dev/go-fabric/cluster/spec/illuminancemeasurement"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	pm10def "thingfabric.dev/go-fabric/cluster/spec/pm10concentrationmeasurement"
	pm25def "thingfabric.dev/go-fabric/cluster/spec/pm25concentrationmeasurement"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	prsdef "thingfabric.dev/go-fabric/cluster/spec/pressuremeasurement"
	rhdef "thingfabric.dev/go-fabric/cluster/spec/relativehumiditymeasurement"
	tmpdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// Cluster IDs handled by this package. Each one is its generated
// definition's (cluster/spec/<name>, ADR 0013); servers expose them via
// [contract.ClusterServer.MatterClusterID].
const (
	ClusterTemperatureMeasurement = tmpdef.ClusterID
	ClusterHumidityMeasurement    = rhdef.ClusterID
	ClusterIlluminanceMeasurement = illdef.ClusterID
	ClusterPressureMeasurement    = prsdef.ClusterID
	ClusterFlowMeasurement        = flowdef.ClusterID
	ClusterBooleanState           = booldef.ClusterID
	ClusterOccupancySensing       = occdef.ClusterID
	ClusterAirQuality             = aqdef.ClusterID   // mandatory on AirQualitySensor (0x002C)
	ClusterCO2Concentration       = co2def.ClusterID  // ADR 0012 §"Tier P2"
	ClusterPM25Concentration      = pm25def.ClusterID // ADR 0012 §"Tier P2"
	ClusterPM10Concentration      = pm10def.ClusterID // ADR 0012 §"Tier P2"
	ClusterPowerSource            = psdef.ClusterID
	ClusterElectricalPower        = epmdef.ClusterID // ADR 0012 §"Tier P2"
	ClusterElectricalEnergy       = eemdef.ClusterID // ADR 0012 §"Tier P2"
)

// Common attribute IDs. The single-value measurement clusters
// (Temperature, Humidity, Illuminance, Pressure, Flow) share the layout
// MeasuredValue (0x0000), MinMeasuredValue (0x0001), MaxMeasuredValue
// (0x0002), Tolerance (0x0003); the ids are TemperatureMeasurement's.
const (
	attrMeasuredValue    = tmpdef.AttrMeasuredValue
	attrMinMeasuredValue = tmpdef.AttrMinMeasuredValue
	attrMaxMeasuredValue = tmpdef.AttrMaxMeasuredValue
	attrTolerance        = tmpdef.AttrTolerance

	// BooleanState (0x0045) attribute IDs.
	attrBoolStateValue = booldef.AttrStateValue

	// OccupancySensing (0x0406) attribute IDs.
	attrOccupancy           = occdef.AttrOccupancy
	attrOccupancySensorType = occdef.AttrOccupancySensorType
	attrOccupancySensorBmp  = occdef.AttrOccupancySensorTypeBitmap
)

// concentrationClusterRevision is the revision the concentration clusters
// share, the generated CO2 definition's (matter.js HEAD).
const concentrationClusterRevision = co2def.Revision

// AirQuality (0x005B) attribute ID per Matter §2.9.6.1.
const attrAirQualityLevel = aqdef.AttrAirQuality

// airQualityUnknown is the AirQualityEnum member of a source without a
// reading or a pollutant without a grading scale. Unknown, Good and Poor
// carry conformance "M" (air-quality.element.ts); Fair, Moderate,
// VeryPoor and ExtremelyPoor are each gated on an optional FeatureMap bit
// (FAIR / MOD / VPOOR / XPOOR) the source's selection names.
const airQualityUnknown = uint8(aqdef.AirQualityUnknown)

// Concentration Measurement (CO2 / PM2.5 / PM10) attribute IDs; the
// three clusters share the layout of the base cluster.
const (
	attrConcMeasuredValue     = co2def.AttrMeasuredValue
	attrConcMinMeasuredValue  = co2def.AttrMinMeasuredValue
	attrConcMaxMeasuredValue  = co2def.AttrMaxMeasuredValue
	attrConcMeasurementUnit   = co2def.AttrMeasurementUnit
	attrConcMeasurementMedium = co2def.AttrMeasurementMedium
)

// Concentration cluster MeasurementUnit and MeasurementMedium values.
const (
	concUnitPPM                    = uint8(co2def.MeasurementUnitPpm)
	concUnitMicroGramPerCubicMeter = uint8(co2def.MeasurementUnitUgm3)
	concMediumAir                  = uint8(co2def.MeasurementMediumAir)
)

// PowerSource (0x002F) attribute IDs. EndpointList (0x001F) is mandatory:
// the list identifies which endpoints this power source serves.
const (
	attrPwrStatus              = psdef.AttrStatus
	attrPwrOrder               = psdef.AttrOrder
	attrPwrDescription         = psdef.AttrDescription
	attrPwrBatPercentRemaining = psdef.AttrBatPercentRemaining
	// attrPwrBatChargeLevel and the two IDs below it are conformance
	// "BAT" (unconditionally mandatory once the BAT feature is set);
	// BatPercentRemaining above is conformance "[BAT]" (optional even
	// with BAT set) — only advertised by [PowerSourceServer] instances
	// constructed via [NewPowerSourceServerFromFloat].
	attrPwrWiredCurrentType     = psdef.AttrWiredCurrentType // WIRED: mandatory, quality F
	attrPwrBatChargeLevel       = psdef.AttrBatChargeLevel
	attrPwrBatReplacementNeeded = psdef.AttrBatReplacementNeeded
	attrPwrBatReplaceability    = psdef.AttrBatReplaceability
	attrPwrEndpointList         = psdef.AttrEndpointList // mandatory — list of endpoints served by this source
)

// PowerSource values the server reports.
const (
	pwrStatusActive  = uint8(psdef.PowerSourceStatusActive)
	batChargeOK      = uint8(psdef.BatChargeLevelOk)
	batChargeWarning = uint8(psdef.BatChargeLevelWarning)
)

// batReplaceability is the BatReplaceability a host's
// [contract.BatteryReplaceability] serves; the zero value, the default, is
// user-replaceable (R2-P6-doc-1465, decision 141).
func batReplaceability(r contract.BatteryReplaceability) uint8 {
	switch r {
	case contract.BatteryNotReplaceable:
		return uint8(psdef.BatReplaceabilityNotReplaceable)
	case contract.BatteryFactoryReplaceable:
		return uint8(psdef.BatReplaceabilityFactoryReplaceable)
	case contract.BatteryReplaceabilityUnspecified:
		return uint8(psdef.BatReplaceabilityUnspecified)
	default:
		return uint8(psdef.BatReplaceabilityUserReplaceable)
	}
}

// pwrFeatureBAT is the FeatureMap of a battery-backed source. RECHG and
// REPLC stay clear because each makes attributes mandatory that a
// low-battery projection cannot fill — REPLC requires
// BatReplacementDescription (0x13) and BatQuantity (0x19), neither of
// which the contract carries. BatReplaceability (0x10) is served under the BAT
// feature: matter.js records its conformance as "BAT", not "REPLC".
const pwrFeatureBAT = uint32(psdef.FeatureBattery)

// ElectricalPowerMeasurement (0x0090) attribute IDs.
const (
	attrElPwrPowerMode                = epmdef.AttrPowerMode
	attrElPwrNumberOfMeasurementTypes = epmdef.AttrNumberOfMeasurementTypes // count of AccuracyStruct entries in Accuracy list (NOT "number of phases")
	attrElPwrAccuracy                 = epmdef.AttrAccuracy
	attrElPwrActivePower              = epmdef.AttrActivePower   // int64 mW
	attrElPwrVoltage                  = epmdef.AttrVoltage       // int64 mV
	attrElPwrActiveCurrnt             = epmdef.AttrActiveCurrent // int64 mA
	attrElPwrFrequency                = epmdef.AttrFrequency     // int64 mHz (0x000A is ApparentPower)
)

// ElectricalEnergyMeasurement (0x0091) attribute IDs.
// CumulativeEnergyExported (0x0002) is deliberately absent: matter.js
// gates it on "EXPE & CUME" and [contract.ElectricalReadings] carries no
// exported energy, so serving it would advertise an attribute whose
// feature is clear.
const (
	attrElEnAccuracy           = eemdef.AttrAccuracy
	attrElEnCumulativeImported = eemdef.AttrCumulativeEnergyImported // int64 mWh, struct EnergyMeasurementStruct.energy
)

// elPwrFeatureAltC and elPwrFeatureDirC are the ElectricalPower
// FeatureMaps: ALTC (Alternating-Current) for a meter that states no kind
// of current or alternating current, DIRC (Direct-Current) for one that
// states direct current ([contract.ElectricalCurrentSource], decision 163).
const (
	elPwrFeatureAltC = uint32(epmdef.FeatureAlternatingCurrent)
	elPwrFeatureDirC = uint32(epmdef.FeatureDirectCurrent)
)

// ElectricalEnergy FeatureMap bits. Both IMPE and CUME are advertised: the
// imported/exported pair and the cumulative/periodic pair form two
// separate at-least-one-required choice groups, and
// CumulativeEnergyImported — the only value-bearing attribute the bridge
// serves — has conformance "IMPE & CUME". EXPE stays clear because
// [contract.ElectricalReadings] carries no exported energy, PERE because
// it carries no periodic accumulator.
const (
	elEnFeatureIMPE = uint32(eemdef.FeatureImportedEnergy)
	elEnFeatureCUME = uint32(eemdef.FeatureCumulativeEnergy)
)

// AccuracyRangeStruct is one range entry inside an [AccuracyStruct].
// Fields follow matter.js
// packages/model/src/standard/elements/measurement-accuracy-range-struct.element.ts:
// RangeMin(0) int64, RangeMax(1) int64, FixedMax(5) uint64. PercentMax(2)
// and FixedMax form an at-least-one-required choice group, so one of the
// two has to be present for the struct to be conformant; we carry
// FixedMax because the contract states no relative error of a meter.
type AccuracyRangeStruct struct {
	RangeMin int64
	RangeMax int64
	FixedMax uint64
}

// AccuracyStruct encodes one MeasurementAccuracyStruct entry — the
// payload of ElectricalPowerMeasurement.Accuracy (0x0090:0x0002) and
// ElectricalEnergyMeasurement.Accuracy (0x0091:0x0000). Field tag numbers
// and types follow matter.js
// packages/model/src/standard/elements/measurement-accuracy-struct.element.ts:
// MeasurementType(0) enum16, Measured(1) bool, MinMeasuredValue(2) int64,
// MaxMeasuredValue(3) int64, AccuracyRanges(4) list[AccuracyRangeStruct].
//
// Tags 2 and 3 are the measurement *range*, not an accuracy percentage —
// encoding them as unsigned made a typed decoder (chip's
// TLVReader::Get(int64_t&) rejects unsigned elements) fail on a
// conformance-M attribute of both clusters.
//
// The spec requires at least one AccuracyStruct in the Accuracy list and
// at least one range inside it. The contract carries no manufacturer
// uncertainty specification, so the entry mirrors the placeholder shape
// matter.js itself demonstrates in its measuring-socket template: the
// full permitted measurement range with a one-unit fixed accuracy.
type AccuracyStruct struct {
	MeasurementType  uint16 // MeasurementTypeEnum (measurement-type-enum.element.ts): 0x05 ActivePower, 0x0E ElectricalEnergy
	Measured         bool
	MinMeasuredValue int64
	MaxMeasuredValue int64
	AccuracyRanges   []AccuracyRangeStruct
}

// Measurement-range bounds for the stub accuracy entry. matter.js
// constrains MinMeasuredValue / MaxMeasuredValue / RangeMin / RangeMax to
// "-2^62 to 2^62"; math.MinInt64 / math.MaxInt64 sit outside that and are
// rejected by a constraint-checking controller.
const (
	accuracyRangeMin int64 = -(1 << 62)
	accuracyRangeMax int64 = 1 << 62
	// accuracyFixedMax claims a one-unit (mV, mA, mW, mHz, mWh) absolute
	// error. It is
	// the smallest non-vacuous claim that satisfies the PercentMax/FixedMax
	// choice group; matter.js uses the same placeholder.
	accuracyFixedMax uint64 = 1
)

// errReadOnly surfaces from MatterWrite — every server in this
// package is read-only at the cluster level (writes flow through the
// underlying DP via a different path).
var errReadOnly = spec.Errorf(im.StatusUnsupportedWrite, "measurement: cluster is read-only at the wire layer")

// errNoCommands surfaces from MatterInvoke — measurement clusters
// have no Matter commands.
var errNoCommands = spec.Errorf(im.StatusUnsupportedCommand, "measurement: cluster has no commands")

// --- TemperatureMeasurement (0x0402) -----------------------------------

// TemperatureServer projects a [contract.FloatMeasurementSource]
// onto Matter TemperatureMeasurement. The model unit is °C; the wire
// unit is int16 in 0.01 °C per Matter §2.3.5.1. Saturates at int16
// boundaries; absent observations surface as `(nil, true)` paired
// with the spec NULL sentinel (0x8000).
//
// TemperatureServer embeds [cluster.DataVersionTracker] and implements
// [contract.ClusterDataVersion]: on the root or the Aggregator the IM
// dispatcher stamps that tracker's version on every AttributeDataIB; on a
// bridged endpoint, and for a server without a tracker, the endpoint
// keeps the cluster's version and advances it on every change it sees
// (endpoint/dispatcher.go clusterDataVersionFor). Either way every
// cluster has a version of its own. See [cluster.DataVersionTracker] for
// the rationale.
type TemperatureServer struct {
	cluster.DataVersionTracker
	src contract.FloatMeasurementSource
}

// NewTemperatureServer wraps src.
func NewTemperatureServer(src contract.FloatMeasurementSource) *TemperatureServer {
	return &TemperatureServer{src: src}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the current per-cluster monotonic counter so the IM
// dispatcher stamps non-uniform DataVersions on AttributeDataIBs.
// Mirrors matter.js InteractionServer.ts DataVersion per-cluster init
// (packages/protocol/src/interaction/InteractionServer.ts).
func (s *TemperatureServer) MatterDataVersion() datatype.DataVersion {
	return s.Current()
}

// MatterClusterID returns the Matter Temperature Measurement cluster ID (0x0402).
func (s *TemperatureServer) MatterClusterID() datatype.ClusterID {
	return ClusterTemperatureMeasurement
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *TemperatureServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrMeasuredValue:
		// Value temporarily unavailable (e.g. the host lost the device): return
		// (nil, true) so the dispatcher encodes TLV null + Success. Apple Home
		// tolerates null as "transiently unknown" and continues building the HAP
		// service. (nil, false) would signal UnsupportedAttribute and abort the
		// HAP build with HAPErrorDomain Code=24. See climate/matter.go for the
		// full rationale.
		v, ok := s.src.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			return nil, true
		}
		return celsiusToInt16(v), true
	case attrMinMeasuredValue:
		return int16(-27315), true // -273.15 °C — physical absolute zero
	case attrMaxMeasuredValue:
		// chip's `TemperatureMeasurementCluster.cpp:27-28` defines
		// `kMaxMeasuredValueRange = 32766`. Keep saturated at that
		// ceiling, not the int16 max. (The null of a nullable int16 is
		// -32768, the bottom of the range, not 32767.)
		return int16(32766), true
	case attrTolerance:
		return uint16(0), true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return tempInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Temperature Measurement cluster is read-only at the wire layer.
func (s *TemperatureServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(tempInst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *TemperatureServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Temperature Measurement cluster has no commands.
func (s *TemperatureServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Temperature Measurement cluster reports on change.
func (s *TemperatureServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrMeasuredValue}
}

// MatterAttributes lists every TemperatureMeasurement (0x0402)
// attribute the server implements via MatterRead. Apple Home's HAP
// service rebuild reads the full attribute set; without this the
// dispatcher falls back to MatterReportable's single attribute.
func (s *TemperatureServer) MatterAttributes() []datatype.AttributeID {
	return tempInst.MatterAttributes()
}

// celsiusToInt16 converts a Celsius temperature to the Matter wire
// encoding through [thermostatdef.CelsiusToInt16], the one encoder the
// thermostat attributes share with this cluster.
func celsiusToInt16(c float64) int16 { return thermostatdef.CelsiusToInt16(c) }

// --- RelativeHumidityMeasurement (0x0405) ------------------------------

// HumidityServer projects a [contract.FloatMeasurementSource]
// onto Matter RelativeHumidityMeasurement. Model unit: percent (0-100);
// wire unit: uint16 in 0.01 % per Matter §2.6.5.1. Clamped to
// [0, 10000] to keep the value valid even when the source DP reports
// a slightly out-of-range humidity.
//
// HumidityServer embeds [cluster.DataVersionTracker] and implements
// [contract.ClusterDataVersion]. See TemperatureServer for the
// DataVersion tracking follows the same pattern as TemperatureServer.
type HumidityServer struct {
	cluster.DataVersionTracker
	src contract.FloatMeasurementSource
}

// Compile-time assertion: HumidityServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*HumidityServer)(nil)

// NewHumidityServer constructs a HumidityServer backed by src.
func NewHumidityServer(src contract.FloatMeasurementSource) *HumidityServer {
	return &HumidityServer{src: src}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *HumidityServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Relative Humidity Measurement cluster ID (0x0405).
func (s *HumidityServer) MatterClusterID() datatype.ClusterID { return ClusterHumidityMeasurement }

// MatterRead resolves an attribute by ID against the underlying source.
func (s *HumidityServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrMeasuredValue:
		// Value temporarily unavailable — return (nil, true); see TemperatureServer.MatterRead.
		v, ok := s.src.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			return nil, true
		}
		return humidityToUint16(v), true
	case attrMinMeasuredValue:
		return uint16(0), true
	case attrMaxMeasuredValue:
		return uint16(10000), true
	case attrTolerance:
		return uint16(0), true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return humidityInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Relative Humidity Measurement cluster is read-only at the wire layer.
func (s *HumidityServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(humidityInst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *HumidityServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Relative Humidity Measurement cluster has no commands.
func (s *HumidityServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Relative Humidity Measurement cluster reports on change.
func (s *HumidityServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrMeasuredValue}
}

// MatterAttributes lists every RelativeHumidityMeasurement (0x0405)
// attribute the server implements via MatterRead. Apple Home's HAP
// service rebuild reads the full attribute set; without this the
// dispatcher falls back to MatterReportable's single attribute.
func (s *HumidityServer) MatterAttributes() []datatype.AttributeID {
	return humidityInst.MatterAttributes()
}

func humidityToUint16(p float64) uint16 {
	v := math.Round(p * 100)
	if v < 0 {
		return 0
	}
	if v > 10000 {
		return 10000
	}
	return uint16(v)
}

// --- IlluminanceMeasurement (0x0400) -----------------------------------

// IlluminanceServer projects a [contract.FloatMeasurementSource]
// onto Matter IlluminanceMeasurement. Model unit: lux. Wire unit:
// uint16 = round(10000 * log10(lux) + 1), bounded to [1, 0xFFFE]
// per Matter §2.2.5.1. Sub-lux readings clamp to 1 (the spec's
// minimum representable non-null value); zero/negative input maps to
// 1 too. 0 is reserved as "below detection threshold"; 0xFFFF as null.
//
// IlluminanceServer embeds [cluster.DataVersionTracker] and implements
// [contract.ClusterDataVersion]. See TemperatureServer for the
// DataVersion tracking follows the same pattern as TemperatureServer.
type IlluminanceServer struct {
	cluster.DataVersionTracker
	src contract.FloatMeasurementSource
}

// Compile-time assertion: IlluminanceServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*IlluminanceServer)(nil)

// NewIlluminanceServer constructs an IlluminanceServer backed by src.
func NewIlluminanceServer(src contract.FloatMeasurementSource) *IlluminanceServer {
	return &IlluminanceServer{src: src}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *IlluminanceServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Illuminance Measurement cluster ID (0x0400).
func (s *IlluminanceServer) MatterClusterID() datatype.ClusterID {
	return ClusterIlluminanceMeasurement
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *IlluminanceServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrMeasuredValue:
		// Value temporarily unavailable — return (nil, true); see TemperatureServer.MatterRead.
		v, ok := s.src.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			return nil, true
		}
		return luxToMatter(v), true
	case attrMinMeasuredValue:
		return uint16(1), true
	case attrMaxMeasuredValue:
		return uint16(0xFFFE), true
	case attrTolerance:
		return uint16(0), true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return illuminanceInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Illuminance Measurement cluster is read-only at the wire layer.
func (s *IlluminanceServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(illuminanceInst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *IlluminanceServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Illuminance Measurement cluster has no commands.
func (s *IlluminanceServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Illuminance Measurement cluster reports on change.
func (s *IlluminanceServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrMeasuredValue}
}

// MatterAttributes lists every IlluminanceMeasurement (0x0400)
// attribute the server implements via MatterRead. Apple Home's HAP
// service rebuild reads the full attribute set; without this the
// dispatcher falls back to MatterReportable's single attribute.
func (s *IlluminanceServer) MatterAttributes() []datatype.AttributeID {
	return illuminanceInst.MatterAttributes()
}

func luxToMatter(lux float64) uint16 {
	if lux <= 1 {
		return 1
	}
	v := math.Round(10000*math.Log10(lux) + 1)
	if v > 0xFFFE {
		return 0xFFFE
	}
	if v < 1 {
		return 1
	}
	return uint16(v)
}

// --- PressureMeasurement (0x0403) --------------------------------------

// PressureServer projects a [contract.FloatMeasurementSource]
// onto Matter PressureMeasurement. Model unit: hPa (= mbar = 100 Pa).
// Wire unit: int16 deci-kPa — Matter §2.4.5.1 defines
// `MeasuredValue = 10 x Pressure [kPa]`, so one wire unit is 0.1 kPa =
// 100 Pa = exactly 1 hPa and the model value passes through rounded.
// Mirrors matter.js
// `packages/model/src/standard/resources/pressure-measurement.resource.ts:27`.
// Saturates at int16 boundaries.
//
// Typical atmospheric pressure (950-1050 hPa) maps to 950-1050 wire
// units, well within int16 range.
//
// PressureServer embeds [cluster.DataVersionTracker] and implements
// [contract.ClusterDataVersion]. See TemperatureServer for the
// DataVersion tracking follows the same pattern as TemperatureServer.
type PressureServer struct {
	cluster.DataVersionTracker
	src contract.FloatMeasurementSource
}

// Compile-time assertion: PressureServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*PressureServer)(nil)

// NewPressureServer constructs a PressureServer backed by src.
func NewPressureServer(src contract.FloatMeasurementSource) *PressureServer {
	return &PressureServer{src: src}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *PressureServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Pressure Measurement cluster ID (0x0403).
func (s *PressureServer) MatterClusterID() datatype.ClusterID { return ClusterPressureMeasurement }

// MatterRead resolves an attribute by ID against the underlying source.
func (s *PressureServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrMeasuredValue:
		// Value temporarily unavailable — return (nil, true); see TemperatureServer.MatterRead.
		v, ok := s.src.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			return nil, true
		}
		return hPaToMatter(v), true
	case attrMinMeasuredValue:
		// 0 maps to 0 hPa (vacuum lower bound for atmospheric use).
		// int16(-32768) is below the physical domain and misleads strict
		// controllers; 0 is a safe, spec-compliant lower bound.
		// matter.js `packages/model/src/standard/elements/
		// pressure-measurement.element.ts:29` — MinMeasuredValue
		// constraint "max 32766"; chip
		// `src/app/clusters/pressure-measurement-server/
		// PressureMeasurementCluster.cpp:26` kMinMeasuredValueMax=32766.
		return int16(0), true
	case attrMaxMeasuredValue:
		// 32766, within MaxMeasuredValue's "minMeasuredValue + 1 to
		// 32767" (pressure-measurement.element.ts:31-33 at db91886c).
		// The null of a nullable int16 is -32768, not 32767.
		return int16(32766), true
	case attrTolerance:
		return uint16(0), true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return pressureInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Pressure Measurement cluster is read-only at the wire layer.
func (s *PressureServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(pressureInst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *PressureServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Pressure Measurement cluster has no commands.
func (s *PressureServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Pressure Measurement cluster reports on change.
func (s *PressureServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrMeasuredValue}
}

// MatterAttributes lists every PressureMeasurement (0x0403)
// attribute the server implements via MatterRead. Apple Home's HAP
// service rebuild reads the full attribute set; without this the
// dispatcher falls back to MatterReportable's single attribute.
func (s *PressureServer) MatterAttributes() []datatype.AttributeID {
	return pressureInst.MatterAttributes()
}

// hPaToMatter converts hPa to the wire unit, held to the
// [MinMeasuredValue, MaxMeasuredValue] the server advertises (0, 32766):
// MeasuredValue is "minMeasuredValue to maxMeasuredValue"
// (pressure-measurement.element.ts:24-25 at db91886c), and a value below
// it used to reach the wire — -32768 is a nullable int16's null
// (W3-club1-08).
func hPaToMatter(hpa float64) int16 {
	v := math.Round(hpa) // 1 hPa = 0.1 kPa = 1 deci-kPa wire unit
	if v > pressureMaxMeasured {
		return pressureMaxMeasured
	}
	if v < pressureMinMeasured {
		return pressureMinMeasured
	}
	return int16(v)
}

// pressureMinMeasured and pressureMaxMeasured are the MinMeasuredValue and
// MaxMeasuredValue the PressureServer advertises.
const (
	pressureMinMeasured = 0
	pressureMaxMeasured = 32766
)

// --- BooleanState (0x0045) ---------------------------------------------

// BooleanStateServer projects a [contract.BoolMeasurementSource]
// onto Matter BooleanState. Used for ContactSensor and generic alarm
// endpoints (leak-class sensors also materialise as ContactSensor —
// see [contract.MeasurementClassDeviceType]).
// The polarity is set by the host's model-layer classifier, which picks
// the parameter set so the boolean matches Matter's expectation.
//
// BooleanStateServer embeds [cluster.DataVersionTracker] and implements
// [contract.ClusterDataVersion]. See TemperatureServer for the
// DataVersion tracking follows the same pattern as TemperatureServer.
type BooleanStateServer struct {
	cluster.DataVersionTracker
	src contract.BoolMeasurementSource
}

// Compile-time assertion: BooleanStateServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*BooleanStateServer)(nil)

// NewBooleanStateServer constructs a BooleanStateServer backed by src.
func NewBooleanStateServer(src contract.BoolMeasurementSource) *BooleanStateServer {
	return &BooleanStateServer{src: src}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *BooleanStateServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Boolean State cluster ID (0x0045).
func (s *BooleanStateServer) MatterClusterID() datatype.ClusterID { return ClusterBooleanState }

// MatterRead resolves an attribute by ID against the underlying source.
func (s *BooleanStateServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrBoolStateValue:
		// BooleanState.StateValue is type bool with conformance M and NO
		// quality X (not nullable) — matter.js `packages/model/src/standard/
		// elements/boolean-state.element.ts:29` + chip
		// `zzz_generated/app-common/clusters/BooleanState/Attributes.h`.
		// Encoding TLV-null for a non-nullable bool causes strict-validator
		// rejection (chip CHIP Error 0x26). Default to false (not active)
		// before the host's first report, matching the safe-state convention used
		// by OnOffServer for non-nullable bool attributes.
		v, _ := s.ObservedStateValue()
		return v, true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return booleanStateInst.ReadGlobal(attrID)
	}
	return nil, false
}

// ObservedStateValue returns StateValue as the source reads it and whether
// the source observes one. An unobserved source reads false on the wire
// ([BooleanStateServer.MatterRead]) but has taken no reading: the
// bridge's StateChange observer neither emits nor remembers it, as for
// [OccupancySensingServer.ObservedOccupancy].
func (s *BooleanStateServer) ObservedStateValue() (value, observed bool) {
	v, ok := s.src.MatterBoolValue()
	return v && ok, ok
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Boolean State cluster is read-only at the wire layer.
func (s *BooleanStateServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(booleanStateInst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *BooleanStateServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Boolean State cluster has no commands.
func (s *BooleanStateServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Boolean State cluster reports on change.
func (s *BooleanStateServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrBoolStateValue}
}

// MatterAttributes lists every BooleanState (0x0045) attribute the
// server implements via MatterRead. Apple Home's HAP service rebuild
// reads the full attribute set; without this the dispatcher falls back
// to MatterReportable's single attribute.
func (s *BooleanStateServer) MatterAttributes() []datatype.AttributeID {
	return booleanStateInst.MatterAttributes()
}

// BooleanStateEventStateChange is the StateChange event (0x00) the bridge
// emits on every StateValue change.
const BooleanStateEventStateChange = booldef.EventStateChange

// Compile-time assertion: BooleanStateServer lists its events.
var _ contract.ClusterEventLister = (*BooleanStateServer)(nil)

// MatterEvents implements [contract.ClusterEventLister]: StateChange, which
// the CHGEVENT feature the server advertises makes mandatory ("CHGEVENT, O",
// boolean-state.element.ts) and which the bridge emits on every StateValue
// change. Water Freeze Detector, Water Leak Detector and Rain Sensor require
// it of the endpoint (the device types' event requirement, M); matter.js
// BooleanStateServer emits it with the feature enabled by default.
func (s *BooleanStateServer) MatterEvents() []datatype.EventID {
	return booleanStateInst.MatterEvents()
}

// --- OccupancySensing (0x0406) -----------------------------------------

// OccupancySensingServer projects a [contract.BoolMeasurementSource]
// onto Matter OccupancySensing. The Occupancy attribute is a bitmap8
// where bit 0 = occupied. The feature selection is the source's
// [contract.OccupancySelection] when it states one
// ([contract.OccupancySelectionSource]), PassiveInfrared with the
// OccupancyEvent feature otherwise: from revision 5 on one sensor-type
// feature is required, and controllers that branch on it (matter.js
// OccupancySensingServer.ts `features.passiveInfrared`) classify the
// sensor from these bits alone. OccupancySensorType and its bitmap follow
// the detector features as matter.js's initialize sets them
// ([sensing.OccupancySensorTypeFor]).
//
// With OccupancyEvent the server lists OccupancyChanged, and the bridge
// emits it on each change of the reading, as it emits BooleanState's
// StateChange: the server is rebuilt on every dispatch and holds no
// state, so the change is observed where the host's notification arrives
// (matter.js packages/node/src/behaviors/occupancy-sensing/OccupancySensingServer.ts:67-74
// at db91886c: reactTo occupancy$Changed when the feature is set). HoldTime
// and the delay attributes it gates are not served: the hold timer needs
// state ([sensing.Occupancy], the device kit's server, has it).
//
// OccupancySensingServer embeds [cluster.DataVersionTracker] and
// implements [contract.ClusterDataVersion]. See TemperatureServer
// DataVersion tracking follows the same pattern as TemperatureServer.
type OccupancySensingServer struct {
	cluster.DataVersionTracker
	src contract.BoolMeasurementSource
}

// Compile-time assertions: OccupancySensingServer satisfies
// MatterClusterDataVersion and lists its events.
var (
	_ contract.ClusterDataVersion = (*OccupancySensingServer)(nil)
	_ contract.ClusterEventLister = (*OccupancySensingServer)(nil)
)

// NewOccupancySensingServer constructs an OccupancySensingServer backed by src.
func NewOccupancySensingServer(src contract.BoolMeasurementSource) *OccupancySensingServer {
	return &OccupancySensingServer{src: src}
}

// OccupancyFeatures is the OccupancySensing FeatureMap of a selection:
// its detector bits (FeatureMap bits 0-7), PassiveInfrared when it names
// none, and OccupancyEvent unless it leaves the event out.
func OccupancyFeatures(sel contract.OccupancySelection) uint32 {
	f := uint32(sel.Detectors)
	if f == 0 {
		f = uint32(occdef.FeaturePassiveInfrared)
	}
	if !sel.NoOccupancyEvent {
		f |= uint32(occdef.FeatureOccupancyEvent)
	}
	return f
}

// features is the FeatureMap of the source's selection.
func (s *OccupancySensingServer) features() uint32 {
	var sel contract.OccupancySelection
	if ss, ok := s.src.(contract.OccupancySelectionSource); ok {
		sel = ss.MatterOccupancySelection()
	}
	return OccupancyFeatures(sel)
}

// occupancyInsts holds one instance per feature selection; the server is
// rebuilt on every dispatch, its instance is not.
var occupancyInsts sync.Map // uint32 → *specserver.Elements

// inst is the definition bound to the source's selection.
func (s *OccupancySensingServer) inst() *specserver.Elements {
	f := s.features()
	if v, ok := occupancyInsts.Load(f); ok {
		if inst, isInst := v.(*specserver.Elements); isInst {
			return inst
		}
	}
	// Every detector combination with at least one bit is a selection the
	// definition's "O.a+" admits, and OCCEVENT is optional.
	inst := mustInstance(occdef.Definition, specserver.Selection{Features: f})
	occupancyInsts.Store(f, inst)
	return inst
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *OccupancySensingServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Occupancy Sensing cluster ID (0x0406).
func (s *OccupancySensingServer) MatterClusterID() datatype.ClusterID { return ClusterOccupancySensing }

// MatterRead resolves an attribute by ID against the underlying source.
func (s *OccupancySensingServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrOccupancy:
		// Occupancy is a map8 with conformance M and no quality X
		// (matter.js packages/model/src/standard/elements/
		// occupancy-sensing.element.ts:36 at b25ed960), so an unobserved
		// source reads 0, unoccupied — matter.js's default of a
		// non-nullable bitmap, `{}` with no bit set (packages/model/src/
		// logic/SelectDefaultValue.ts:164-180 at db91886c) — as
		// BooleanStateServer.MatterRead answers false.
		v, _ := s.ObservedOccupancy()
		return v, true
	case attrOccupancySensorType:
		// A type the features leave unset reads as the enum's
		// SelectDefaultValue, Pir (0), as the kit's server does.
		kind, _, _, _ := sensing.OccupancySensorTypeFor(sensing.OccupancyFeature(s.features()))
		return uint8(kind), true
	case attrOccupancySensorBmp:
		_, bitmap, _, _ := sensing.OccupancySensorTypeFor(sensing.OccupancyFeature(s.features()))
		return uint8(bitmap), true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return s.inst().ReadGlobal(attrID)
	}
	return nil, false
}

// ObservedOccupancy returns the Occupancy bitmap of the source's reading
// and whether the source observes one. An unobserved source reads 0 on
// the wire ([OccupancySensingServer.MatterRead]) but has taken no
// reading: the bridge's OccupancyChanged observer neither emits nor
// remembers it.
func (s *OccupancySensingServer) ObservedOccupancy() (bitmap uint8, observed bool) {
	v, ok := s.src.MatterBoolValue()
	if ok && v {
		return 1, true
	}
	return 0, ok
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Occupancy Sensing cluster is read-only at the wire layer.
func (s *OccupancySensingServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(s.inst(), attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *OccupancySensingServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Occupancy Sensing cluster has no commands.
func (s *OccupancySensingServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Occupancy Sensing cluster reports on change.
func (s *OccupancySensingServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrOccupancy}
}

// MatterAttributes lists every OccupancySensing (0x0406) attribute the
// server implements via MatterRead. Apple Home's HAP service rebuild
// reads the full attribute set; without this the dispatcher falls back
// to MatterReportable's single attribute.
func (s *OccupancySensingServer) MatterAttributes() []datatype.AttributeID {
	return s.inst().MatterAttributes()
}

// MatterEvents implements [contract.ClusterEventLister]: OccupancyChanged
// with the OccupancyEvent feature ("OCCEVENT, O",
// occupancy-sensing.element.ts:97), which the bridge emits on every change
// of the reading.
func (s *OccupancySensingServer) MatterEvents() []datatype.EventID { return s.inst().MatterEvents() }

// OccupancyEventChanged is the OccupancyChanged event (0x00).
const OccupancyEventChanged = occdef.EventOccupancyChanged

// OccupancyChangedEvent is OccupancyChanged's payload: the new Occupancy
// bitmap.
type OccupancyChangedEvent = occdef.OccupancyChangedEvent

// --- Materializer ------------------------------------------------------

// FromMeasurementClass returns the cluster server(s) that match the
// given measurement class, wrapping src as the value source. Returns
// nil when src is not the right typed flavour for class (e.g. a
// FloatMeasurementSource for an Occupancy class) and when the class has
// no measurement-cluster materialisation of its own (None, Power,
// Energy — see materializers.go for why each of the three is left
// empty).
//
// mc carries the endpoint the servers are being mounted on. It is a
// required argument rather than an optional one because a kind that
// needs the id has no other way to learn it — the servers are rebuilt
// on every dispatch, so nothing stamped after this call survives.
//
// The dispatch is a lookup, not a switch over the built-in constants:
// a built-in class reaches this package's own materialiser
// (materializers.go), and a host-registered kind
// ([contract.RegisterMeasurementKind]) reaches its own through exactly
// this call, which is what keeps the eligibility classifier's
// "exposable" verdict backed by an endpoint the bridge can actually
// build.
func FromMeasurementClass(class contract.MeasurementClass, src any, mc contract.MeasurementContext) []contract.ClusterServer {
	materialize, ok := builtinMaterializers[class]
	if !ok {
		materialize, ok = contract.MeasurementMaterializerFor(class)
	}
	if !ok {
		return nil
	}
	return materialize(src, mc)
}

// --- ElectricalPowerMeasurement (0x0090) ------------------------------

// ElectricalPowerServer projects a [contract.FloatMeasurementSource]
// onto Matter ElectricalPowerMeasurement. The model unit is Watts;
// the wire unit is int64 in milliWatts per Matter §2.13.6 (e.g.
// 1500.0 W → 1500000 wire units).
//
// ActivePower always comes from src. Voltage, ActiveCurrent and Frequency
// come from the optional readings surface, which a consolidated
// [generic.ElectricalGroup] supplies; without it those three attributes read
// as null, which is what a single-parameter source can honestly report.
//
// ElectricalPowerServer embeds [cluster.DataVersionTracker] and
// implements [contract.ClusterDataVersion]. See TemperatureServer
// DataVersion tracking follows the same pattern as TemperatureServer.
type ElectricalPowerServer struct {
	cluster.DataVersionTracker
	src contract.FloatMeasurementSource
	// readings is nil for a single-parameter source; when set it answers
	// Voltage / ActiveCurrent / Frequency as well.
	readings contract.ElectricalReadings
	// dc is a direct-current meter's server: DIRC, PowerMode DC, no
	// Frequency ([contract.ElectricalCurrentSource]).
	dc bool
}

// directCurrent reports whether src states direct current.
func directCurrent(src any) bool {
	c, ok := src.(contract.ElectricalCurrentSource)
	return ok && c.MatterElectricalCurrent() == contract.WiredCurrentDC
}

// inst is the server's instance: ALTC, or DIRC for a direct-current meter.
func (s *ElectricalPowerServer) inst() *specserver.Elements {
	if s.dc {
		return electricalPowerInstDC
	}
	return electricalPowerInst
}

// Compile-time assertion: ElectricalPowerServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*ElectricalPowerServer)(nil)

// NewElectricalPowerServer wraps src. Voltage / ActiveCurrent / Frequency
// read as null — use [NewElectricalPowerServerFromReadings] for a source that
// carries them.
func NewElectricalPowerServer(src contract.FloatMeasurementSource) *ElectricalPowerServer {
	return &ElectricalPowerServer{src: src, dc: directCurrent(src)}
}

// NewElectricalPowerServerFromReadings wraps a consolidated electrical group,
// so all four ElectricalPowerMeasurement readings the host provides reach
// the cluster instead of only ActivePower.
func NewElectricalPowerServerFromReadings(r ElectricalReadingsSource) *ElectricalPowerServer {
	return &ElectricalPowerServer{src: r, readings: r, dc: directCurrent(r)}
}

// ElectricalReadingsSource is a consolidated electrical group: the typed
// multi-attribute surface plus the single-value surface every measurement
// source carries (which reports the group's headline reading, active power).
type ElectricalReadingsSource interface {
	contract.ElectricalReadings
	contract.FloatMeasurementSource
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *ElectricalPowerServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Electrical Power Measurement cluster ID (0x0090).
func (s *ElectricalPowerServer) MatterClusterID() datatype.ClusterID { return ClusterElectricalPower }

// OnMatterValueChanged implements [contract.ChangeNotifier] by
// forwarding the wrapped source's notifier. On a metering switch the POWER
// sensor lives on a sibling meter channel and is attached cross-channel, so
// without this the endpoint's OnOff notifier (which filters to its own cluster)
// would never mark ActivePower dirty and the controller would only ever see the
// value on a read. Returns a no-op unsubscribe when the source cannot notify.
func (s *ElectricalPowerServer) OnMatterValueChanged(cb func()) func() {
	if n, ok := s.src.(contract.ChangeNotifier); ok && n != nil {
		return n.OnMatterValueChanged(cb)
	}
	return func() {}
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *ElectricalPowerServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrElPwrPowerMode:
		// The kind of current the feature names: DC under DIRC, AC under
		// ALTC.
		if s.dc {
			return uint8(epmdef.PowerModeDc), true
		}
		return uint8(epmdef.PowerModeAc), true
	case attrElPwrNumberOfMeasurementTypes:
		return uint8(len(elPwrAccuracy(s.dc))), true //nolint:gosec // at most four entries
	case attrElPwrAccuracy:
		return elPwrAccuracy(s.dc), true
	case attrElPwrActivePower:
		// Value temporarily unavailable — return (nil, true); see TemperatureServer.MatterRead.
		v, ok := s.src.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			return nil, true
		}
		return boundedInt64(v*1000, -elPwrReadingBound, elPwrReadingBound), true
	case attrElPwrVoltage:
		// Null rather than UnsupportedAttribute when the device does not
		// report the parameter: the attribute is specified for the cluster,
		// the reading is what is missing. See TemperatureServer.MatterRead.
		return s.scaled(func() (float64, bool) { return s.readings.Voltage() }, 1000, -elPwrReadingBound, elPwrReadingBound), true
	case attrElPwrActiveCurrnt:
		// CURRENT is reported in milliamperes and the attribute is
		// milliamperes (spec §2.13.6.5), so no scaling. Verified against the
		// reference stack, which types it UnitOfElectricCurrent.MILLIAMPERE.
		return s.scaled(func() (float64, bool) { return s.readings.Current() }, 1, -elPwrReadingBound, elPwrReadingBound), true
	case attrElPwrFrequency:
		if s.dc { // "[ALTC]": not served under DIRC
			return nil, false
		}
		return s.scaled(func() (float64, bool) { return s.readings.Frequency() }, 1000, 0, elPwrFrequencyMax), true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return s.inst().ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Electrical Power Measurement cluster is read-only at the wire layer.
func (s *ElectricalPowerServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(s.inst(), attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *ElectricalPowerServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Electrical Power Measurement cluster has no commands.
func (s *ElectricalPowerServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Electrical
// Power Measurement cluster reports on change: every reading it serves —
// Voltage, ActiveCurrent, ActivePower and Frequency, each of the quieter
// quality (packages/model/src/standard/elements/electrical-power-measurement.element.ts:54-55,
// :58-59, :70-71, :94-95 at db021da0), which the bridge reports through
// its throttle. A reading the source does not carry reads null and never
// changes.
func (s *ElectricalPowerServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrElPwrVoltage, attrElPwrActiveCurrnt, attrElPwrActivePower, attrElPwrFrequency}
}

// MatterAttributes lists every ElectricalPowerMeasurement (0x0090)
// attribute the server implements via MatterRead. Apple Home's HAP
// service rebuild reads the full attribute set; without this the
// dispatcher falls back to MatterReportable's single attribute.
func (s *ElectricalPowerServer) MatterAttributes() []datatype.AttributeID {
	return s.inst().MatterAttributes()
}

// Compile-time assertion: ElectricalPowerServer lists its events.
var _ contract.ClusterEventLister = (*ElectricalPowerServer)(nil)

// MatterEvents implements [contract.ClusterEventLister]: none.
// MeasurementPeriodRanges is mandatory with the optional Ranges attribute
// (matter.js
// packages/model/src/standard/elements/electrical-power-measurement.element.ts:124,
// :47 at db021da0), which the server does not serve, the server emits no
// event, and matter.js ElectricalPowerMeasurementServer emits none either
// (packages/node/src/behaviors/electrical-power-measurement/ElectricalPowerMeasurementServer.ts:18),
// so its cluster type carries no event
// (packages/node/src/node/integration/ProtocolService.ts:529-532). An event
// path on the cluster selects nothing (review II, R2-P4-nw-05).
func (s *ElectricalPowerServer) MatterEvents() []datatype.EventID { return s.inst().MatterEvents() }

// elPwrAccuracy is ElectricalPowerMeasurement's Accuracy: one entry per
// measurement type the server serves (its instance: Voltage,
// ActiveCurrent and Frequency beside ActivePower), in MeasurementType
// order, each over its attribute's constraint — the cluster's model text
// asks for "an entry for ActivePower, as well as any other measurement
// types implemented by this server", and NumberOfMeasurementTypes is the
// count (R2-P6-par-1466). Every AccuracyRanges carries one range, as
// Matter requires; see [AccuracyStruct] for the stub-entry rationale. Each
// read builds its own list, so no reader shares another's. A
// direct-current meter (dc) serves no Frequency and lists none.
func elPwrAccuracy(dc bool) []AccuracyStruct {
	list := []AccuracyStruct{
		elPwrAccuracyOf(epmdef.MeasurementTypeVoltage, accuracyRangeMin, accuracyRangeMax),
		elPwrAccuracyOf(epmdef.MeasurementTypeActiveCurrent, accuracyRangeMin, accuracyRangeMax),
		elPwrAccuracyOf(epmdef.MeasurementTypeActivePower, accuracyRangeMin, accuracyRangeMax),
	}
	if !dc {
		list = append(list, elPwrAccuracyOf(epmdef.MeasurementTypeFrequency, 0, elPwrFrequencyMax))
	}
	return list
}

func elPwrAccuracyOf(t epmdef.MeasurementTypeEnum, lo, hi int64) AccuracyStruct {
	return AccuracyStruct{
		MeasurementType:  uint16(t),
		Measured:         true,
		MinMeasuredValue: lo,
		MaxMeasuredValue: hi,
		AccuracyRanges:   []AccuracyRangeStruct{{RangeMin: lo, RangeMax: hi, FixedMax: accuracyFixedMax}},
	}
}

// The constraints of the readings ElectricalPowerMeasurement serves:
// "-2^62 to 2^62" for Voltage, ActiveCurrent and ActivePower, "0 to
// 1000000" for Frequency (matter.js packages/model/src/standard/elements/
// electrical-power-measurement.element.ts:54-55, :58-59, :70-71, :94-95 at
// db021da0).
const (
	elPwrReadingBound int64 = 1 << 62
	elPwrFrequencyMax int64 = 1_000_000
)

// scaled reads one optional attribute from the readings surface and converts
// it to the attribute's wire unit, held inside the attribute's constraint
// [lo, hi]. Returns nil — a Matter null — when there is no readings surface,
// the device does not report the parameter, or the reading is NaN (a NaN
// reading is no reading, W3-club1-07).
func (s *ElectricalPowerServer) scaled(read func() (float64, bool), factor float64, lo, hi int64) any {
	if s.readings == nil {
		return nil
	}
	v, ok := read()
	if !ok || math.IsNaN(v) {
		return nil
	}
	return boundedInt64(v*factor, lo, hi)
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

// --- ElectricalEnergyMeasurement (0x0091) -----------------------------

// ElectricalEnergyServer projects a [contract.FloatMeasurementSource]
// onto Matter ElectricalEnergyMeasurement. Model unit: Wh; wire unit:
// int64 in milliwatt-hours per Matter §2.14.6.
//
// ElectricalEnergyServer embeds [cluster.DataVersionTracker] and
// implements [contract.ClusterDataVersion]. See TemperatureServer
// DataVersion tracking follows the same pattern as TemperatureServer.
type ElectricalEnergyServer struct {
	cluster.DataVersionTracker
	src contract.FloatMeasurementSource
}

// Compile-time assertion: ElectricalEnergyServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*ElectricalEnergyServer)(nil)

// NewElectricalEnergyServer wraps src.
func NewElectricalEnergyServer(src contract.FloatMeasurementSource) *ElectricalEnergyServer {
	return &ElectricalEnergyServer{src: src}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *ElectricalEnergyServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Electrical Energy Measurement cluster ID (0x0091).
func (s *ElectricalEnergyServer) MatterClusterID() datatype.ClusterID { return ClusterElectricalEnergy }

// OnMatterValueChanged implements [contract.ChangeNotifier] by
// forwarding the wrapped source's notifier, so an ENERGY_COUNTER push on the
// sibling meter channel drives a proactive CumulativeEnergyImported report. See
// [ElectricalPowerServer.OnMatterValueChanged] for the cross-channel rationale.
func (s *ElectricalEnergyServer) OnMatterValueChanged(cb func()) func() {
	if n, ok := s.src.(contract.ChangeNotifier); ok && n != nil {
		return n.OnMatterValueChanged(cb)
	}
	return func() {}
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *ElectricalEnergyServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrElEnAccuracy:
		// One MeasurementAccuracyStruct, not a list: unlike
		// ElectricalPowerMeasurement.Accuracy, this attribute's type is the
		// struct itself (matter.js electrical-energy-measurement.element.ts
		// Accuracy, type "MeasurementAccuracyStruct"; chip
		// electrical-energy-measurement-cluster.xml agrees). A list here
		// fails a typed controller's struct decode. Matter §2.14.5.2
		// requires AccuracyRanges to have at least ONE AccuracyRangeStruct;
		// an empty list is schema-invalid. See [AccuracyStruct] for the
		// stub-entry rationale.
		return AccuracyStruct{
			MeasurementType:  uint16(eemdef.MeasurementTypeElectricalEnergy), // 0x0E; 0x09 is RmsCurrent
			Measured:         true,
			MinMeasuredValue: accuracyRangeMin,
			MaxMeasuredValue: accuracyRangeMax,
			AccuracyRanges: []AccuracyRangeStruct{{
				RangeMin: accuracyRangeMin,
				RangeMax: accuracyRangeMax,
				FixedMax: accuracyFixedMax,
			}},
		}, true
	case attrElEnCumulativeImported:
		// Value temporarily unavailable — return (nil, true); see TemperatureServer.MatterRead.
		v, ok := s.src.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			return nil, true
		}
		// The attribute type is EnergyMeasurementStruct, NOT a bare
		// energy-mWh scalar — chip-tool's typed StructDecodeIterator
		// rejects a plain int64 here with "Wrong TLV type" (the report
		// path's generic logger masked that for a while).
		return EnergyMeasurementStruct{Energy: whToMilliWattHours(v)}, true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return electricalEnergyInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Electrical Energy Measurement cluster is read-only at the wire layer.
func (s *ElectricalEnergyServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(electricalEnergyInst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *ElectricalEnergyServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Electrical Energy Measurement cluster has no commands.
func (s *ElectricalEnergyServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Electrical Energy Measurement cluster reports on change.
func (s *ElectricalEnergyServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrElEnCumulativeImported}
}

// MatterAttributes lists every ElectricalEnergyMeasurement (0x0091)
// attribute the server implements via MatterRead. Apple Home's HAP
// service rebuild reads the full attribute set; without this the
// dispatcher falls back to MatterReportable's single attribute.
func (s *ElectricalEnergyServer) MatterAttributes() []datatype.AttributeID {
	return electricalEnergyInst.MatterAttributes()
}

// MatterEvents implements [contract.ClusterEventLister]:
// CumulativeEnergyMeasured, mandatory with the CumulativeEnergy feature
// ("CUME", matter.js
// packages/model/src/standard/elements/electrical-energy-measurement.element.ts:56-59
// at db91886c). The server is rebuilt on every dispatch and keeps no
// reading, so the bridge emits the event when the source's cumulative
// value changes (review II, R2-P4-nv-05a).
func (s *ElectricalEnergyServer) MatterEvents() []datatype.EventID {
	return electricalEnergyInst.MatterEvents()
}

// ElectricalEnergyEventCumulativeMeasured is the CumulativeEnergyMeasured
// event (0x00).
const ElectricalEnergyEventCumulativeMeasured = eemdef.EventCumulativeEnergyMeasured

// CumulativeEnergyMeasuredEvent is CumulativeEnergyMeasured's payload: the
// cumulative energy imported (the server binds no ExportedEnergy).
type CumulativeEnergyMeasuredEvent = eemdef.CumulativeEnergyMeasuredEvent

// maxEnergyMilliWattHours is the Energy field's upper bound, "0 to 2^62"
// (cluster/spec/electricalenergymeasurement EnergyMeasurementStruct).
const maxEnergyMilliWattHours = 1 << 62

// whToMilliWattHours converts a reading in Wh to the attribute's mWh,
// held to the Energy field's constraint "0 to 2^62" (R2-C2-wire-1454): a
// negative reading serves 0, one above the bound the bound, so the
// attribute and the bridge's CumulativeEnergyMeasured event (which reads
// the attribute) never carry a value outside it. The bounds are exact in
// float64, so nothing beyond int64 is converted (R2-P6-wire-1417). A NaN
// reading is the caller's: it reads null.
func whToMilliWattHours(wh float64) int64 {
	return boundedInt64(wh*1000, 0, maxEnergyMilliWattHours)
}

// --- AirQuality (0x005B) ----------------------------------------------

// AirQualityServer projects a [contract.FloatMeasurementSource]
// carrying a pollutant concentration onto the Matter AirQuality cluster.
//
// The AirQualitySensor device type (0x002C) mandates this cluster
// alongside Identify and lists every concentration cluster as optional —
// matter.js `packages/node/src/devices/air-quality-sensor.ts:169`
// (`mandatory: { Identify: IdentifyServer, AirQuality: AirQualityServer }`).
// An endpoint that advertises the device type while serving only a
// concentration cluster fails the controller-side requirement check, so
// the materializer mounts this server on every air-quality endpoint.
//
// Matter §2.9.5.1 states the concentration → level mapping is the
// implementer's to define ("It is up to the device manufacturer to
// determine the mapping between the measured values and their
// corresponding enumeration values"), so the bridge grades against the
// pollutant's published guideline values; see [airQualityBands]. The
// FeatureMap is the grades the source's [contract.ConcentrationSelection]
// names (AirQuality); without them the reportable levels are the
// conformance-mandatory Unknown / Good / Poor.
//
// The server deliberately does not implement
// [contract.ChangeNotifier]: it shares its endpoint with the
// concentration cluster it derives from, and that source already drives
// the endpoint's notifier across the endpoint's full reportable-path
// set. A second listener on the same source would only mark the same
// path dirty twice. The Electrical* servers differ because they ride on
// a host endpoint whose notifier is a different source entirely.
//
// AirQualityServer embeds [cluster.DataVersionTracker] and implements
// [contract.ClusterDataVersion], following TemperatureServer.
type AirQualityServer struct {
	cluster.DataVersionTracker
	src contract.FloatMeasurementSource
	// class names the pollutant, whose grading scale ([airQualityBands])
	// is in the source's own unit; a class with no guideline reports
	// Unknown.
	class contract.MeasurementClass
	// levels are the optional grades the selection serves, inst the
	// definition bound to them.
	levels contract.AirQualityLevels
	inst   *specserver.Elements
}

// Compile-time assertion: AirQualityServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*AirQualityServer)(nil)

// NewAirQualityServer constructs an AirQualityServer that grades src's
// readings on the guideline scale for class, into the grades src's
// [contract.ConcentrationSelection] serves.
func NewAirQualityServer(class contract.MeasurementClass, src contract.FloatMeasurementSource) *AirQualityServer {
	levels := concentrationSelectionOf(src).AirQuality
	return &AirQualityServer{src: src, class: class, levels: levels, inst: airQualityInsts[levels]}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *AirQualityServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Air Quality cluster ID (0x005B).
func (s *AirQualityServer) MatterClusterID() datatype.ClusterID { return ClusterAirQuality }

// MatterRead resolves an attribute by ID against the underlying source.
func (s *AirQualityServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrAirQualityLevel:
		// Unlike the measurement clusters this attribute is not
		// nullable — the enum carries its own Unknown member, so a
		// source without a reading yet reports Unknown rather than nil.
		return s.level(), true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return s.inst.ReadGlobal(attrID)
	}
	return nil, false
}

// level grades the current reading into an AirQualityEnum member.
func (s *AirQualityServer) level() uint8 {
	bands, graded := airQualityBands(s.class)
	v, ok := s.src.MatterFloatValue()
	if !ok || !graded || math.IsNaN(v) {
		return airQualityUnknown
	}
	return airQualityGrade(bands, s.levels, v)
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite) — AirQuality carries a single "R V" attribute.
func (s *AirQualityServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(s.inst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *AirQualityServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Air Quality cluster has no commands.
func (s *AirQualityServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs the cluster reports on change.
func (s *AirQualityServer) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{attrAirQualityLevel}
}

// MatterAttributes lists every AirQuality (0x005B) attribute the server
// implements via MatterRead, so the dispatcher advertises the full
// AttributeList rather than falling back to MatterReportable.
func (s *AirQualityServer) MatterAttributes() []datatype.AttributeID {
	return s.inst.MatterAttributes()
}

// --- Concentration Measurement (CO2 / PM2.5 / PM10) ------------------

// concentrationServer is the shared shape behind CO2ConcentrationServer,
// PM25ConcentrationServer and PM10ConcentrationServer. The clusters
// have identical attribute layouts per Matter §2.10; only the cluster
// ID and (sometimes) the MeasurementUnit differ.
//
// MeasuredValue is encoded as IEEE-754 single-precision float32 per
// spec. We simply forward the model's float64 value through float32
// truncation — the model's unit is the spec unit (PPM for CO2, µg/m³
// for PM2.5 / PM10), so no scaling is required.
//
// The feature selection is the source's [contract.ConcentrationSelection]
// (NumericMeasurement always): LevelIndication with MediumLevel and
// CriticalLevel serve LevelValue, PeakMeasurement and AverageMeasurement
// the peak and average readings with their windows, each from the
// source's [contract.ConcentrationReadings].
//
// concentrationServer embeds [cluster.DataVersionTracker] and
// implements [contract.ClusterDataVersion] so the three named
// wrapper types (CO2, PM2.5, PM10) inherit the tracker. See
// DataVersion tracking follows the same pattern as TemperatureServer.
type concentrationServer struct {
	cluster.DataVersionTracker
	src       contract.FloatMeasurementSource
	clusterID datatype.ClusterID
	unit      uint8 // MeasurementUnit enum (PPM = 0, µg/m³ = 4)
	sel       contract.ConcentrationSelection
	inst      *specserver.Elements
}

// newConcentrationServer binds def to src's selection.
func newConcentrationServer(src contract.FloatMeasurementSource, def *spec.Cluster, unit uint8) concentrationServer {
	sel := concentrationSelectionOf(src)
	return concentrationServer{src: src, clusterID: def.ID, unit: unit, sel: sel, inst: concInstance(def, sel)}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *concentrationServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

func (s *concentrationServer) MatterClusterID() datatype.ClusterID { return s.clusterID }

// concMinMeasured and concMaxMeasured are the MinMeasuredValue and
// MaxMeasuredValue a concentration server advertises.
const (
	concMinMeasured = 0.0
	concMaxMeasured = 100000.0
)

func (s *concentrationServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrConcMeasuredValue:
		// Value temporarily unavailable — return (nil, true); see TemperatureServer.MatterRead.
		v, ok := s.src.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			return nil, true
		}
		// Held to the advertised [MinMeasuredValue, MaxMeasuredValue]:
		// MeasuredValue is "minMeasuredValue to maxMeasuredValue"
		// (concentration-measurement.element.ts at 862ad75f; W3-club1-08).
		return float32(min(max(v, concMinMeasured), concMaxMeasured)), true
	case attrConcMinMeasuredValue:
		return float32(concMinMeasured), true
	case attrConcMaxMeasuredValue:
		// CO2: ≤ 5000 ppm typical (OSHA limit 5000 ppm 8h-TWA);
		// PM: ≤ 1000 µg/m³ extreme. Cap at a sensible high bound;
		// real device-specific limits would tighten this when known.
		return float32(concMaxMeasured), true
	case attrConcMeasurementUnit:
		return s.unit, true
	case attrConcMeasurementMedium:
		return concMediumAir, true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return s.inst.ReadGlobal(attrID)
	}
	return s.readSelected(attrID)
}

// readSelected reads the attributes the selection gates.
func (s *concentrationServer) readSelected(attrID datatype.AttributeID) (any, bool) {
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	switch attrID {
	case attrConcPeakMeasuredValue:
		r := concentrationReadingsOf(s.src)
		return concentrationValue(r.Peak, r.PeakObserved), true
	case attrConcPeakMeasuredValueWindow:
		return s.sel.PeakWindow, true
	case attrConcAverageMeasuredValue:
		r := concentrationReadingsOf(s.src)
		return concentrationValue(r.Average, r.AverageObserved), true
	case attrConcAverageMeasuredValueWindow:
		return s.sel.AverageWindow, true
	case attrConcLevelValue:
		return concentrationLevel(s.sel, concentrationReadingsOf(s.src).Level), true
	}
	return nil, false
}

func (s *concentrationServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(s.inst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *concentrationServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

func (s *concentrationServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable lists MeasuredValue and the selection's readings, which
// change with the source; the windows are the selection's.
func (s *concentrationServer) MatterReportable() []datatype.AttributeID {
	ids := []datatype.AttributeID{attrConcMeasuredValue}
	for _, id := range []datatype.AttributeID{attrConcPeakMeasuredValue, attrConcAverageMeasuredValue, attrConcLevelValue} {
		if s.inst.Serves(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// MatterAttributes lists every concentration cluster attribute the
// server implements via MatterRead. Apple Home's HAP service rebuild
// reads the full attribute set; without this the dispatcher falls back
// to MatterReportable's single attribute.
func (s *concentrationServer) MatterAttributes() []datatype.AttributeID {
	return s.inst.MatterAttributes()
}

// CO2ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Matter CarbonDioxideConcentrationMeasurement (0x040D). Model
// unit: ppm; wire unit: float32 ppm.
// Inherits [cluster.DataVersionTracker] via concentrationServer.
type CO2ConcentrationServer struct{ concentrationServer }

// Compile-time assertion: CO2ConcentrationServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*CO2ConcentrationServer)(nil)

// NewCO2ConcentrationServer constructs a CO2ConcentrationServer backed by src.
func NewCO2ConcentrationServer(src contract.FloatMeasurementSource) *CO2ConcentrationServer {
	return &CO2ConcentrationServer{newConcentrationServer(src, co2def.Definition, concUnitPPM)}
}

// PM25ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Matter PM2_5ConcentrationMeasurement (0x042A). Model unit:
// µg/m³; wire unit: float32 µg/m³.
// Inherits [cluster.DataVersionTracker] via concentrationServer.
type PM25ConcentrationServer struct{ concentrationServer }

// Compile-time assertion: PM25ConcentrationServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*PM25ConcentrationServer)(nil)

// NewPM25ConcentrationServer constructs a PM25ConcentrationServer backed by src.
func NewPM25ConcentrationServer(src contract.FloatMeasurementSource) *PM25ConcentrationServer {
	return &PM25ConcentrationServer{newConcentrationServer(src, pm25def.Definition, concUnitMicroGramPerCubicMeter)}
}

// PM10ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Matter PM10ConcentrationMeasurement (0x042D). Model unit:
// µg/m³; wire unit: float32 µg/m³.
// Inherits [cluster.DataVersionTracker] via concentrationServer.
type PM10ConcentrationServer struct{ concentrationServer }

// Compile-time assertion: PM10ConcentrationServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*PM10ConcentrationServer)(nil)

// NewPM10ConcentrationServer constructs a PM10ConcentrationServer backed by src.
func NewPM10ConcentrationServer(src contract.FloatMeasurementSource) *PM10ConcentrationServer {
	return &PM10ConcentrationServer{newConcentrationServer(src, pm10def.Definition, concUnitMicroGramPerCubicMeter)}
}

// --- PowerSource (0x002F) — battery or mains --------------------------

// PowerSourceServer projects either a [contract.BoolMeasurementSource]
// (a device's low-battery flag) or a
// [contract.FloatMeasurementSource] (a derived battery-percentage
// sensor, e.g. OperatingVoltageLevelSensor) onto a battery-flavoured
// Matter PowerSource cluster. A server instance wraps exactly one of
// the two — see [NewPowerSourceServer] and
// [NewPowerSourceServerFromFloat].
//
// Bool source drives BatChargeLevel (conformance BAT, mandatory):
//
//	false → BatChargeLevel = OK (0)
//	true  → BatChargeLevel = Warning (1)
//
// The contract carries no Critical-level signal: a low-battery flag is
// Warning at most.
//
// Float source drives BatPercentRemaining (conformance [BAT], optional
// — matter.js power-source-cluster.element.ts:68-71, id 0xc, uint8,
// constraint "max 200", quality "X Q"): the source's 0-100 percentage
// is converted to Matter's half-percent units (0..200) and only
// advertised by instances built via [NewPowerSourceServerFromFloat] —
// a bool-source instance omits the attribute entirely rather than
// reporting null forever, matching the optional conformance.
//
// A mains-powered device's source states [contract.PowerSourceSelection]
// Wired ([NewWiredPowerSourceServer]): the Wired feature in place of
// Battery, as the model's "O.a" admits one of the two per cluster
// (power-source-cluster.element.ts:24-25 at db91886c). It serves no
// battery reading; its current type and its Description "Mains power" are
// matter.js PowerSourceServer.initialize's defaults for WIRED
// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:40-46,
// :57-61 at db021da0).
//
// PowerSourceServer embeds [cluster.DataVersionTracker] and implements
// [contract.ClusterDataVersion]. See TemperatureServer for the
// DataVersion tracking follows the same pattern as TemperatureServer.
type PowerSourceServer struct {
	cluster.DataVersionTracker
	src      contract.BoolMeasurementSource
	floatSrc contract.FloatMeasurementSource
	// wired is a mains-powered source ([NewWiredPowerSourceServer]):
	// feature WIRED, current its WiredCurrentType.
	wired   bool
	current contract.WiredCurrent
	// replaceability is the battery's, from the host's
	// [contract.PowerSourceSelection]; the zero value is user-replaceable.
	replaceability contract.BatteryReplaceability
	// endpoint is the Matter endpoint this power source feeds, stamped
	// post-construction by the endpoint assembler via [SetEndpoint] so
	// EndpointList (0x001F) can name it. Zero means "unspecified", which
	// Matter §11.7.6.20 permits (an empty list is reported in that case).
	endpoint datatype.EndpointNumber
}

// Compile-time assertion: PowerSourceServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*PowerSourceServer)(nil)

// NewPowerSourceServer wraps a boolean low-battery source. Serves
// BatChargeLevel; BatPercentRemaining is not advertised (optional
// conformance [BAT] — a bool source has no percentage to report).
func NewPowerSourceServer(src contract.BoolMeasurementSource) *PowerSourceServer {
	return &PowerSourceServer{src: src}
}

// NewPowerSourceServerFromFloat wraps a derived battery-percentage
// source (e.g. OperatingVoltageLevelSensor). Serves BatPercentRemaining
// from it; BatChargeLevel still reports OK — there is no boolean
// low-battery signal to derive Warning from, mirroring MatterRead's
// no-observation fallback for the bool path.
func NewPowerSourceServerFromFloat(src contract.FloatMeasurementSource) *PowerSourceServer {
	return &PowerSourceServer{floatSrc: src}
}

// NewWiredPowerSourceServer is a mains-powered device's power source: the
// Wired feature, WiredCurrentType from current (AC for the zero value, as
// matter.js defaults it), Description "Mains power".
func NewWiredPowerSourceServer(current contract.WiredCurrent) *PowerSourceServer {
	return &PowerSourceServer{wired: true, current: current}
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by forwarding
// the wrapped source's notifier, as [ElectricalPowerServer] does: a
// battery that rides as a device's PowerSource beside a measurement of
// another class ([endpoint.Spec.PowerSource]) is neither the endpoint's
// Source nor its Measurement, so without this the bridge never hears its
// changes and a subscribed controller sees BatPercentRemaining or
// BatReplacementNeeded only on a read. matter.js reports every change of a
// behavior's state through its own Datasource
// (packages/node/src/behavior/state/managed/Datasource.ts:268-270 at
// db021da0, the onChange callback). Returns a no-op unsubscribe when the
// source cannot notify.
func (s *PowerSourceServer) OnMatterValueChanged(cb func()) func() {
	var src any
	switch {
	case s.floatSrc != nil:
		src = s.floatSrc
	case s.src != nil:
		src = s.src
	}
	if n, ok := src.(contract.ChangeNotifier); ok && n != nil {
		return n.OnMatterValueChanged(cb)
	}
	return func() {}
}

// inst is the definition bound to what this instance serves:
// BatPercentRemaining joins the attributes with a percentage source.
func (s *PowerSourceServer) inst() *specserver.Elements {
	if s.wired {
		return powerSourceWiredInst
	}
	if s.floatSrc != nil {
		return powerSourceFloatInst
	}
	return powerSourceInst
}

// SetEndpoint stamps the endpoint id this power source is mounted on so
// EndpointList (0x001F) reports it. The endpoint assembler calls this after
// construction, mirroring the BasicInformation / GeneralDiagnostics pattern.
func (s *PowerSourceServer) SetEndpoint(endpoint datatype.EndpointNumber) { s.endpoint = endpoint }

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *PowerSourceServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter Power Source cluster ID (0x002F).
func (s *PowerSourceServer) MatterClusterID() datatype.ClusterID { return ClusterPowerSource }

// MatterRead resolves an attribute by ID against the underlying source.
func (s *PowerSourceServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrPwrStatus:
		return pwrStatusActive, true
	case attrPwrOrder:
		return uint8(1), true // primary source
	case attrPwrDescription:
		// matter.js PowerSourceServer.initialize's defaults for WIRED and
		// BAT (packages/node/src/behaviors/power-source/
		// PowerSourceServer.ts:40-46 at db91886c).
		if s.wired {
			return "Mains power", true
		}
		return "Battery power", true
	case attrPwrWiredCurrentType:
		if !s.wired {
			return nil, false
		}
		if s.current == contract.WiredCurrentDC {
			return uint8(psdef.WiredCurrentTypeDc), true
		}
		return uint8(psdef.WiredCurrentTypeAc), true
	case attrPwrBatChargeLevel:
		if s.wired {
			return nil, false
		}
		// s.src is nil on a float-constructed instance (see
		// [NewPowerSourceServerFromFloat]) — there is no boolean low-battery
		// signal to derive Warning from, so it falls back to OK the same
		// way an unobserved bool source does.
		if s.src == nil {
			return batChargeOK, true
		}
		v, ok := s.src.MatterBoolValue()
		if !ok {
			return batChargeOK, true
		}
		if v {
			return batChargeWarning, true
		}
		return batChargeOK, true
	case attrPwrBatPercentRemaining:
		// Optional conformance [BAT] — only present on a
		// float-constructed instance; the bool-only constructor never
		// reaches here because MatterAttributes()/MatterReportable()
		// omit this ID for it, but a wildcard read still calls MatterRead
		// directly, so guard explicitly rather than relying on that.
		if s.floatSrc == nil {
			return nil, false
		}
		v, ok := s.floatSrc.MatterFloatValue()
		if !ok || math.IsNaN(v) { // a NaN reading is no reading (W3-club1-07)
			// Present but currently unknown — quality X permits null.
			return nil, true
		}
		return percentToHalfPercent(v), true
	case attrPwrBatReplacementNeeded:
		if s.wired {
			return nil, false
		}
		if s.src == nil {
			return false, true
		}
		v, ok := s.src.MatterBoolValue()
		if !ok {
			return false, true
		}
		return v, true
	case attrPwrBatReplaceability:
		if s.wired {
			return nil, false
		}
		return batReplaceability(s.replaceability), true
	case attrPwrEndpointList:
		// EndpointList names the endpoints this power source feeds. We mount
		// one power source per bridged device endpoint, so the list is the
		// single stamped endpoint. An unset (zero) endpoint reports the empty
		// list, which Matter §11.7.6.20 permits as "unspecified".
		// matter.js: power-source.element.ts EndpointList (0x001F).
		if s.endpoint == 0 {
			return []datatype.EndpointNumber{}, true
		}
		return []datatype.EndpointNumber{s.endpoint}, true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return s.inst().ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the Power Source cluster is read-only at the wire layer.
func (s *PowerSourceServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(s.inst(), attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *PowerSourceServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — the Matter Power Source cluster has no commands.
func (s *PowerSourceServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns the attribute IDs that the Matter Power Source cluster reports on change.
func (s *PowerSourceServer) MatterReportable() []datatype.AttributeID {
	if s.wired {
		return []datatype.AttributeID{} // a constant surface: nothing moves
	}
	if s.floatSrc != nil {
		return []datatype.AttributeID{attrPwrBatChargeLevel, attrPwrBatReplacementNeeded, attrPwrBatPercentRemaining}
	}
	return []datatype.AttributeID{attrPwrBatChargeLevel, attrPwrBatReplacementNeeded}
}

// MatterAttributes lists every PowerSource (0x002F) attribute the
// server implements via MatterRead. Apple Home's HAP service rebuild
// reads the full attribute set; without this the dispatcher falls back
// to MatterReportable's two-attribute subscription surface.
//
// attrPwrBatPercentRemaining is conformance [BAT] (optional even with
// BAT set) and is only listed for a float-constructed instance — see
// [NewPowerSourceServerFromFloat] — matching the way a bool-constructed
// instance genuinely does not implement it rather than reporting null
// forever.
func (s *PowerSourceServer) MatterAttributes() []datatype.AttributeID {
	return s.inst().MatterAttributes()
}

// Compile-time assertion: PowerSourceServer lists its events.
var _ contract.ClusterEventLister = (*PowerSourceServer)(nil)

// MatterEvents implements [contract.ClusterEventLister]: none. The three
// PowerSource events are optional under every feature ("[WIRED]", "[BAT]",
// "[RECHG]", matter.js
// packages/model/src/standard/elements/power-source-cluster.element.ts:135,
// :147, :159 at db021da0), the server emits none, and matter.js
// PowerSourceServer emits none either
// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:21-63), so
// its cluster type carries no event
// (packages/node/src/node/integration/ProtocolService.ts:529-532). An event
// path on the cluster selects nothing (review II, R2-P4-nw-05).
func (s *PowerSourceServer) MatterEvents() []datatype.EventID { return s.inst().MatterEvents() }

// percentToHalfPercent converts a 0-100 battery percentage to Matter's
// BatPercentRemaining wire encoding — half-percent units, uint8
// 0..200 — per Matter §11.7.6.5.2 / matter.js
// power-source-cluster.element.ts:68-71 (constraint "max 200"). Rounds
// first, then clamps — a value like 100.4 % rounds to 200.8 half-
// percent before the ceiling clamps it to 200, rather than clamping
// the percentage to 100 first and losing the distinction.
func percentToHalfPercent(pct float64) uint8 {
	half := math.Round(pct * 2)
	if half < 0 {
		half = 0
	}
	if half > 200 {
		half = 200
	}
	return uint8(half)
}

// ClusterPowerTopology is the Matter PowerTopology cluster ID (0x009C).
const ClusterPowerTopology = ptdef.ClusterID

// powerTopologyFeatureNode is the NODE (NodeTopology) feature, bit 0: the
// cluster describes the power of the whole node — the endpoint's readings
// cover everything it reports, with no sub-endpoint breakdown.
//
// NODE is deliberate rather than convenient. AvailableEndpoints (0x0000) is
// conformance SET and ActiveEndpoints (0x0001) is conformance DYPF, so under
// NODE neither attribute is conformant and the cluster's whole surface is its
// globals. A metering plug measures one socket; there is no topology to
// enumerate.
const powerTopologyFeatureNode = uint32(ptdef.FeatureNodeTopology)

// PowerTopologyServer implements the PowerTopology cluster (0x009C), which
// the Device Library makes MANDATORY on an ElectricalSensor endpoint
// (matter.js electrical-sensor.element.ts: PowerTopology conformance "M").
// An ElectricalSensor without it is non-conformant, and a strict commissioner
// reads the mandatory set during pairing.
//
// The cluster is stateless under NODE, so it tracks no DataVersion of its own
// beyond the embedded tracker's initial value.
type PowerTopologyServer struct {
	cluster.DataVersionTracker
}

// Compile-time assertion: PowerTopologyServer satisfies MatterClusterDataVersion.
var _ contract.ClusterDataVersion = (*PowerTopologyServer)(nil)

// NewPowerTopologyServer returns the NODE-topology server.
func NewPowerTopologyServer() *PowerTopologyServer { return &PowerTopologyServer{} }

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *PowerTopologyServer) MatterDataVersion() datatype.DataVersion { return s.Current() }

// MatterClusterID returns the Matter PowerTopology cluster ID (0x009C).
func (s *PowerTopologyServer) MatterClusterID() datatype.ClusterID { return ClusterPowerTopology }

// MatterRead answers the cluster's globals; under NODE it has no other
// conformant attributes.
func (s *PowerTopologyServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return powerTopologyInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite refuses the write as the definition answers it (see refuseWrite): the PowerTopology is read-only at the wire layer.
func (s *PowerTopologyServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	return refuseWrite(powerTopologyInst, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *PowerTopologyServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke returns errNoCommands — PowerTopology has no commands.
func (s *PowerTopologyServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterReportable returns nil — nothing in the NODE surface changes.
func (s *PowerTopologyServer) MatterReportable() []datatype.AttributeID { return nil }

// MatterAttributes returns an empty list: under NODE the cluster's only
// attributes are the globals, which the dispatcher answers itself.
func (s *PowerTopologyServer) MatterAttributes() []datatype.AttributeID {
	return powerTopologyInst.MatterAttributes()
}

// energyOf adapts a consolidated electrical group to the single-value surface
// ElectricalEnergyServer reads, so the energy cluster sees the counter rather
// than the group's headline active-power reading.
type energyOf struct {
	r contract.ElectricalReadings
}

// MatterFloatValue returns the group's energy counter.
func (e energyOf) MatterFloatValue() (float64, bool) { return e.r.Energy() }

// MatterMeasurementClass reports the group's class; the adapter changes which
// reading is surfaced, not what the source is.
func (e energyOf) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementElectrical
}

// OnMatterValueChanged forwards the group's notifier so the energy cluster is
// marked dirty when any member updates.
func (e energyOf) OnMatterValueChanged(cb func()) func() {
	if n, ok := e.r.(contract.ChangeNotifier); ok && n != nil {
		return n.OnMatterValueChanged(cb)
	}
	return func() {}
}
