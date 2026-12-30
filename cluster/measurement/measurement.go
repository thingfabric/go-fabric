// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
	"errors"
	"math"

	"thingfabric.dev/go-fabric/cluster/spec"
	aqdef "thingfabric.dev/go-fabric/cluster/spec/airquality"
	co2def "thingfabric.dev/go-fabric/cluster/spec/carbondioxideconcentrationmeasurement"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	pm10def "thingfabric.dev/go-fabric/cluster/spec/pm10concentrationmeasurement"
	pm25def "thingfabric.dev/go-fabric/cluster/spec/pm25concentrationmeasurement"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	tmpdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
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
)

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
	// constructed via [BatteryPercentRemaining].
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
// user-replaceable.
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
// states direct current ([contract.ElectricalCurrentSource]).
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

// Measurement-range bounds of an Accuracy entry. The contract carries no
// manufacturer uncertainty specification, so an entry is a placeholder: the
// whole permitted range with a one-unit fixed accuracy, the FixedMax half of
// the choice group PercentMax and FixedMax form. matter.js's measuring-socket
// example has the same one-unit FixedMax over the safe integers of JavaScript
// (examples/device-measuring-socket/src/MeasuredSocketDevice.ts:31-42 at
// 2fc8945be). Its model constrains MinMeasuredValue / MaxMeasuredValue /
// RangeMin / RangeMax to "-2^62 to 2^62"; math.MinInt64 / math.MaxInt64 sit
// outside that and are rejected by a constraint-checking controller.
const (
	accuracyRangeMin int64 = -(1 << 62)
	accuracyRangeMax int64 = 1 << 62
	// accuracyFixedMax claims a one-unit (mV, mA, mW, mHz, mWh) absolute
	// error. It is the smallest non-vacuous claim that satisfies the
	// PercentMax/FixedMax choice group; matter.js uses the same placeholder.
	accuracyFixedMax uint64 = 1
)

// errReadOnly surfaces from MatterWrite — every server in this
// package is read-only at the cluster level (writes flow through the
// underlying DP via a different path).
var errReadOnly = spec.Errorf(contract.StatusUnsupportedWrite, "measurement: cluster is read-only at the wire layer")

// errNoCommands surfaces from MatterInvoke — measurement clusters
// have no Matter commands.
var errNoCommands = spec.Errorf(contract.StatusUnsupportedCommand, "measurement: cluster has no commands")

// --- OccupancySensing (0x0406) -----------------------------------------

// OccupancyFeatures is the OccupancySensing FeatureMap of a selection:
// its detector bits (FeatureMap bits 0-7), PassiveInfrared when it names
// none, and OccupancyEvent unless it leaves the event out. The
// materialiser of [contract.MeasurementOccupancy] builds its
// cluster/sensing Occupancy with it: from revision 5 on one sensor-type
// feature is required (matter.js OccupancySensingServer.ts:23-26 at
// 2fc8945be logs an error for a server without one), and matter.js's
// server derives OccupancySensorTypeBitmap and OccupancySensorType from
// three of them, PIR, US and PHY, when the host leaves them unset
// (OccupancySensingServer.ts:27-65 at 2fc8945be).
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
type ElectricalPowerServer struct {
	*readOnly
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

// Compile-time assertion: ElectricalPowerServer forwards its source's notifier.
var _ contract.ChangeNotifier = (*ElectricalPowerServer)(nil)

// ElectricalPowerConfig carries the construction parameters of
// [NewElectricalPower].
type ElectricalPowerConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the ActivePower reading; a source that states direct
	// current ([contract.ElectricalCurrentSource]) makes the server DIRC.
	Source contract.FloatMeasurementSource
	// Readings, when set, answers Voltage, ActiveCurrent and Frequency —
	// a consolidated electrical group, usually the Source itself; without
	// it the three read as null.
	Readings contract.ElectricalReadings
}

// NewElectricalPower wraps cfg.Source, and cfg.Readings when set, so all
// four ElectricalPowerMeasurement readings the host provides reach the
// cluster; [ErrNoSource] without a Source.
//
// Every reading it serves is reported on change — Voltage, ActiveCurrent,
// ActivePower and, for alternating current, Frequency, each of the quieter
// quality (packages/model/src/standard/elements/electrical-power-measurement.element.ts:54-55,
// :58-59, :70-71, :94-95 at 2fc8945be), which the bridge reports through
// its throttle. A reading the source does not carry reads null and never
// changes.
func NewElectricalPower(cfg ElectricalPowerConfig) (*ElectricalPowerServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ElectricalPowerConfig"); err != nil {
		return nil, err
	}
	if cfg.Source == nil {
		return nil, ErrNoSource
	}
	dc := directCurrent(cfg.Source)
	bound := electricalPowerInst
	if dc {
		bound = electricalPowerInstDC
	}
	surface, err := boundServer(cfg.Version, bound, attrElPwrVoltage, attrElPwrActiveCurrnt, attrElPwrActivePower, attrElPwrFrequency)
	if err != nil {
		return nil, err
	}
	return &ElectricalPowerServer{
		readOnly: surface,
		src:      cfg.Source, readings: cfg.Readings, dc: dc,
	}, nil
}

// ElectricalReadingsSource is a consolidated electrical group: the typed
// multi-attribute surface plus the single-value surface every measurement
// source carries (which reports the group's headline reading, active power).
type ElectricalReadingsSource interface {
	contract.ElectricalReadings
	contract.FloatMeasurementSource
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by
// forwarding the wrapped source's notifier. On a metering switch the POWER
// sensor lives on a sibling meter channel and is attached cross-channel, so
// without this the endpoint's OnOff notifier (which filters to its own cluster)
// would never mark ActivePower dirty and the controller would only ever see the
// value on a read. Returns a no-op unsubscribe when the source cannot notify.
// cb gets the context the source notifies under.
func (s *ElectricalPowerServer) OnMatterValueChanged(cb func(ctx context.Context)) func() {
	return onSourceChanged(s.src, cb)
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *ElectricalPowerServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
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
		if v, ok := reading(ctx, s.src); ok {
			return boundedInt64(v*1000, -elPwrReadingBound, elPwrReadingBound), true
		}
		return nil, true
	case attrElPwrVoltage:
		// Null rather than UnsupportedAttribute when the device does not
		// report the parameter: the attribute is specified for the cluster,
		// the reading is what is missing.
		return s.optional(ctx, contract.ElectricalReadings.Voltage, 1000, -elPwrReadingBound, elPwrReadingBound), true
	case attrElPwrActiveCurrnt:
		// CURRENT is reported in milliamperes and the attribute is
		// milliamperes (spec §2.13.6.5), so no scaling: amperage-mA in
		// matter.js's model (electrical-power-measurement.element.ts:58 at
		// 2fc8945be).
		return s.optional(ctx, contract.ElectricalReadings.Current, 1, -elPwrReadingBound, elPwrReadingBound), true
	case attrElPwrFrequency:
		if s.dc { // "[ALTC]": not served under DIRC
			return nil, false
		}
		return s.optional(ctx, contract.ElectricalReadings.Frequency, 1000, 0, elPwrFrequencyMax), true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.elements.ReadGlobal(attrID)
	}
	return nil, false
}

// elPwrAccuracy is ElectricalPowerMeasurement's Accuracy: one entry per
// measurement type the server serves (its instance: Voltage,
// ActiveCurrent and Frequency beside ActivePower), in MeasurementType
// order, each over its attribute's constraint — the cluster's model text
// asks for ActivePower's entry and one for each further type served, and
// NumberOfMeasurementTypes is the count (R2-P6-par-1466). Every AccuracyRanges carries one range, as
// Matter requires; see [AccuracyStruct] for the stub-entry rationale. Each
// read builds its own list, so no reader shares another's. A
// direct-current meter (dc) serves no Frequency and lists none.
func elPwrAccuracy(dc bool) []epmdef.MeasurementAccuracyStruct {
	list := []epmdef.MeasurementAccuracyStruct{
		elPwrAccuracyOf(epmdef.MeasurementTypeVoltage, accuracyRangeMin, accuracyRangeMax),
		elPwrAccuracyOf(epmdef.MeasurementTypeActiveCurrent, accuracyRangeMin, accuracyRangeMax),
		elPwrAccuracyOf(epmdef.MeasurementTypeActivePower, accuracyRangeMin, accuracyRangeMax),
	}
	if !dc {
		list = append(list, elPwrAccuracyOf(epmdef.MeasurementTypeFrequency, 0, elPwrFrequencyMax))
	}
	return list
}

func elPwrAccuracyOf(t epmdef.MeasurementTypeEnum, lo, hi int64) epmdef.MeasurementAccuracyStruct {
	fixedMax := accuracyFixedMax
	return epmdef.MeasurementAccuracyStruct{
		MeasurementType:  t,
		Measured:         true,
		MinMeasuredValue: lo,
		MaxMeasuredValue: hi,
		AccuracyRanges:   []epmdef.MeasurementAccuracyRangeStruct{{RangeMin: lo, RangeMax: hi, FixedMax: &fixedMax}},
	}
}

// The constraints of the readings ElectricalPowerMeasurement serves:
// "-2^62 to 2^62" for Voltage, ActiveCurrent and ActivePower, "0 to
// 1000000" for Frequency (matter.js packages/model/src/standard/elements/
// electrical-power-measurement.element.ts:54-55, :58-59, :70-71, :94-95 at
// 2fc8945be).
const (
	elPwrReadingBound int64 = 1 << 62
	elPwrFrequencyMax int64 = 1_000_000
)

// optional reads one attribute from the readings surface in the attribute's
// wire unit, held inside its constraint [lo, hi]. It is null when there is
// no readings surface, the device does not report the parameter, or the
// reading is NaN.
func (s *ElectricalPowerServer) optional(ctx context.Context, read func(contract.ElectricalReadings, context.Context) (float64, bool), factor float64, lo, hi int64) any {
	if s.readings == nil {
		return nil
	}
	v, ok := read(s.readings, ctx)
	if !ok || math.IsNaN(v) {
		return nil
	}
	return boundedInt64(v*factor, lo, hi)
}

// --- ElectricalEnergyMeasurement (0x0091) -----------------------------

// ElectricalEnergyServer projects a [contract.FloatMeasurementSource]
// onto Matter ElectricalEnergyMeasurement. Model unit: Wh; wire unit:
// int64 in milliwatt-hours per Matter §2.12.5.2.
type ElectricalEnergyServer struct {
	*readOnly
	src contract.FloatMeasurementSource
}

// Compile-time assertion: ElectricalEnergyServer forwards its source's notifier.
var _ contract.ChangeNotifier = (*ElectricalEnergyServer)(nil)

// ElectricalEnergyConfig carries the construction parameters of [NewElectricalEnergy].
type ElectricalEnergyConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the reading the server projects.
	Source contract.FloatMeasurementSource
}

// NewElectricalEnergy wraps cfg.Source; [ErrNoSource] without one.
func NewElectricalEnergy(cfg ElectricalEnergyConfig) (*ElectricalEnergyServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ElectricalEnergyConfig"); err != nil {
		return nil, err
	}
	if cfg.Source == nil {
		return nil, ErrNoSource
	}
	surface, err := boundServer(cfg.Version, electricalEnergyInst, attrElEnCumulativeImported)
	if err != nil {
		return nil, err
	}
	return &ElectricalEnergyServer{readOnly: surface, src: cfg.Source}, nil
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by
// forwarding the wrapped source's notifier, so an ENERGY_COUNTER push on the
// sibling meter channel drives a proactive CumulativeEnergyImported report. See
// [ElectricalPowerServer.OnMatterValueChanged] for the cross-channel rationale.
// cb gets the context the source notifies under.
func (s *ElectricalEnergyServer) OnMatterValueChanged(cb func(ctx context.Context)) func() {
	return onSourceChanged(s.src, cb)
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *ElectricalEnergyServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrElEnAccuracy:
		// One MeasurementAccuracyStruct, not a list: unlike
		// ElectricalPowerMeasurement.Accuracy, this attribute's type is the
		// struct itself (matter.js electrical-energy-measurement.element.ts
		// Accuracy, type "MeasurementAccuracyStruct"; chip
		// electrical-energy-measurement-cluster.xml agrees). A list here
		// fails a typed controller's struct decode. Matter §2.12.5.1.2.5
		// requires AccuracyRanges to have at least one entry; an empty list
		// is schema-invalid.
		fixedMax := accuracyFixedMax
		return eemdef.MeasurementAccuracyStruct{
			MeasurementType:  eemdef.MeasurementTypeElectricalEnergy, // 0x0E; 0x09 is RmsCurrent
			Measured:         true,
			MinMeasuredValue: accuracyRangeMin,
			MaxMeasuredValue: accuracyRangeMax,
			AccuracyRanges: []eemdef.MeasurementAccuracyRangeStruct{{
				RangeMin: accuracyRangeMin,
				RangeMax: accuracyRangeMax,
				FixedMax: &fixedMax,
			}},
		}, true
	case attrElEnCumulativeImported:
		v, ok := reading(ctx, s.src)
		if !ok {
			return nil, true
		}
		// The attribute type is EnergyMeasurementStruct, NOT a bare
		// energy-mWh scalar — chip-tool's typed StructDecodeIterator
		// rejects a plain int64 here with "Wrong TLV type" (the report
		// path's generic logger masked that for a while).
		return eemdef.EnergyMeasurementStruct{Energy: whToMilliWattHours(v)}, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.elements.ReadGlobal(attrID)
	}
	return nil, false
}

// maxEnergyMilliWattHours is the Energy field's upper bound, "0 to 2^62"
// (cluster/spec/electricalenergymeasurement EnergyMeasurementStruct).
const maxEnergyMilliWattHours = 1 << 62

// whToMilliWattHours converts a reading in Wh to the attribute's mWh,
// held to the Energy field's constraint "0 to 2^62": a negative reading
// serves 0, one above the bound the bound, so the attribute and the
// bridge's CumulativeEnergyMeasured event (which reads the attribute)
// never carry a value outside it. The bounds are exact in float64, so
// nothing beyond int64 is converted. A NaN reading is the caller's: it
// reads null.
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
// implementer's to define, so the bridge grades against the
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
type AirQualityServer struct {
	*readOnly
	src contract.FloatMeasurementSource
	// class names the pollutant, whose grading scale ([airQualityBands])
	// is in the source's own unit; a class with no guideline reports
	// Unknown.
	class contract.MeasurementClass
	// levels are the optional grades the selection serves.
	levels contract.AirQualityLevels
}

// Compile-time assertion: AirQualityServer forwards its source's notifier.
var _ contract.ChangeNotifier = (*AirQualityServer)(nil)

// AirQualityConfig carries the construction parameters of
// [NewAirQuality].
type AirQualityConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Class is the pollutant whose guideline scale grades the readings.
	Class contract.MeasurementClass
	// Source is the concentration reading the server grades.
	Source contract.FloatMeasurementSource
}

// NewAirQuality constructs an AirQualityServer that grades cfg.Source's
// readings on the guideline scale for cfg.Class, into the grades the
// source's [contract.ConcentrationSelection] serves; [ErrNoSource] without
// one.
func NewAirQuality(cfg AirQualityConfig) (*AirQualityServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.AirQualityConfig"); err != nil {
		return nil, err
	}
	if cfg.Source == nil {
		return nil, ErrNoSource
	}
	levels := concentrationSelectionOf(cfg.Source).AirQuality
	inst, err := boundOnce(aqdef.Definition(cfg.Version), uint32(levels))
	if err != nil {
		return nil, err
	}
	return &AirQualityServer{
		readOnly: readOnlyServer(inst, attrAirQualityLevel),
		src:      cfg.Source, class: cfg.Class, levels: levels,
	}, nil
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by forwarding
// the source's notifier.
func (s *AirQualityServer) OnMatterValueChanged(cb func(ctx context.Context)) func() {
	return onSourceChanged(s.src, cb)
}

// MatterRead resolves an attribute by ID against the underlying source.
func (s *AirQualityServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrAirQualityLevel:
		// Unlike the measurement clusters this attribute is not
		// nullable — the enum carries its own Unknown member, so a
		// source without a reading yet reports Unknown rather than nil.
		return s.level(ctx), true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.elements.ReadGlobal(attrID)
	}
	return nil, false
}

// level grades the current reading, read under ctx, into an
// AirQualityEnum member.
func (s *AirQualityServer) level(ctx context.Context) uint8 {
	bands, graded := airQualityBands(s.class)
	v, ok := reading(ctx, s.src)
	if !ok || !graded {
		return airQualityUnknown
	}
	return airQualityGrade(bands, s.levels, v)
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
type concentrationServer struct {
	*readOnly
	src  contract.FloatMeasurementSource
	unit uint8 // MeasurementUnit enum (PPM = 0, µg/m³ = 4)
	sel  contract.ConcentrationSelection
}

// ConcentrationConfig carries the construction parameters of the ten
// concentration servers ([NewCO2Concentration] and its siblings).
type ConcentrationConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the concentration reading, with the selection it states
	// ([contract.ConcentrationSelectionSource]).
	Source contract.FloatMeasurementSource
}

// bind binds s to def and src's selection; a selection the definition
// refuses is the definition's error, no src [ErrNoSource]. MeasuredValue
// and the selection's readings change with the source; the windows are the
// selection's.
func (s *concentrationServer) bind(src contract.FloatMeasurementSource, def *spec.Cluster, unit uint8) error {
	if src == nil {
		return ErrNoSource
	}
	sel := concentrationSelectionOf(src)
	elements, err := concInstance(def, sel)
	if err != nil {
		return err
	}
	*s = concentrationServer{
		readOnly: readOnlyServer(elements, attrConcMeasuredValue, attrConcPeakMeasuredValue, attrConcAverageMeasuredValue, attrConcLevelValue),
		src:      src, unit: unit, sel: sel,
	}
	return nil
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by forwarding
// the source's notifier.
func (s *concentrationServer) OnMatterValueChanged(cb func(ctx context.Context)) func() {
	return onSourceChanged(s.src, cb)
}

// concMinMeasured and concMaxMeasured are the MinMeasuredValue and
// MaxMeasuredValue a concentration server advertises.
const (
	concMinMeasured = 0.0
	concMaxMeasured = 100000.0
)

func (s *concentrationServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case attrConcMeasuredValue:
		// Held to the advertised [MinMeasuredValue, MaxMeasuredValue]:
		// MeasuredValue is "minMeasuredValue to maxMeasuredValue"
		// (concentration-measurement.element.ts at 2fc8945be).
		return concentrationValue(s.src.MatterFloatValue(ctx)), true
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
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.elements.ReadGlobal(attrID)
	}
	return s.readSelected(ctx, attrID)
}

// readSelected reads the attributes the selection gates; the source is
// read under ctx, the read's.
func (s *concentrationServer) readSelected(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if !s.elements.Serves(attrID) {
		return nil, false
	}
	switch attrID {
	case attrConcPeakMeasuredValue:
		r := concentrationReadingsOf(ctx, s.src)
		return concentrationValue(r.Peak, r.PeakObserved), true
	case attrConcPeakMeasuredValueWindow:
		return s.sel.PeakWindow, true
	case attrConcAverageMeasuredValue:
		r := concentrationReadingsOf(ctx, s.src)
		return concentrationValue(r.Average, r.AverageObserved), true
	case attrConcAverageMeasuredValueWindow:
		return s.sel.AverageWindow, true
	case attrConcLevelValue:
		return concentrationLevel(s.sel, concentrationReadingsOf(ctx, s.src).Level), true
	}
	return nil, false
}

// CO2ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Matter CarbonDioxideConcentrationMeasurement (0x040D). Model
// unit: ppm; wire unit: float32 ppm.
type CO2ConcentrationServer struct{ concentrationServer }

// Compile-time assertion: CO2ConcentrationServer forwards its source's notifier.
var _ contract.ChangeNotifier = (*CO2ConcentrationServer)(nil)

// NewCO2Concentration constructs a CO2ConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewCO2Concentration(cfg ConcentrationConfig) (*CO2ConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &CO2ConcentrationServer{}
	if err := s.bind(cfg.Source, co2def.Definition(cfg.Version), concUnitPPM); err != nil {
		return nil, err
	}
	return s, nil
}

// PM25ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Matter PM2_5ConcentrationMeasurement (0x042A). Model unit:
// µg/m³; wire unit: float32 µg/m³.
type PM25ConcentrationServer struct{ concentrationServer }

// Compile-time assertion: PM25ConcentrationServer forwards its source's notifier.
var _ contract.ChangeNotifier = (*PM25ConcentrationServer)(nil)

// NewPM25Concentration constructs a PM25ConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewPM25Concentration(cfg ConcentrationConfig) (*PM25ConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &PM25ConcentrationServer{}
	if err := s.bind(cfg.Source, pm25def.Definition(cfg.Version), concUnitMicroGramPerCubicMeter); err != nil {
		return nil, err
	}
	return s, nil
}

// PM10ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Matter PM10ConcentrationMeasurement (0x042D). Model unit:
// µg/m³; wire unit: float32 µg/m³.
type PM10ConcentrationServer struct{ concentrationServer }

// Compile-time assertion: PM10ConcentrationServer forwards its source's notifier.
var _ contract.ChangeNotifier = (*PM10ConcentrationServer)(nil)

// NewPM10Concentration constructs a PM10ConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewPM10Concentration(cfg ConcentrationConfig) (*PM10ConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &PM10ConcentrationServer{}
	if err := s.bind(cfg.Source, pm10def.Definition(cfg.Version), concUnitMicroGramPerCubicMeter); err != nil {
		return nil, err
	}
	return s, nil
}

// --- PowerSource (0x002F) — battery or mains --------------------------

// PowerSourceServer projects either a [contract.BoolMeasurementSource]
// (a device's low-battery flag) or a
// [contract.FloatMeasurementSource] (a derived battery-percentage
// sensor, e.g. OperatingVoltageLevelSensor) onto a battery-flavoured
// Matter PowerSource cluster. A server instance wraps exactly one of
// the two — see [BatteryChargeLevel] and
// [BatteryPercentRemaining].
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
// advertised by instances built via [BatteryPercentRemaining] —
// a bool-source instance omits the attribute entirely rather than
// reporting null forever, matching the optional conformance.
//
// A mains-powered device's source states [contract.PowerSourceSelection]
// Wired ([WiredSupply]): the Wired feature in place of
// Battery, as the model's "O.a" admits one of the two per cluster
// (power-source-cluster.element.ts:24-25 at 2fc8945be). It serves no
// battery reading; its current type and its Description "Mains power" are
// matter.js PowerSourceServer.initialize's defaults for WIRED
// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:40-46,
// :57-61 at 2fc8945be).
type PowerSourceServer struct {
	*readOnly
	supply PowerSupply
	// replaceability is the battery's ([PowerSourceConfig.Replaceability]);
	// the zero value is user-replaceable.
	replaceability contract.BatteryReplaceability
	// endpoint is the Matter endpoint this power source feeds, stamped
	// post-construction by the endpoint assembler via [SetEndpoint] so
	// EndpointList (0x001F) can name it. Zero means "unspecified", which
	// Matter §11.7.7.32 permits (an empty list is reported in that case).
	endpoint datatype.EndpointNumber
}

// Compile-time assertion: PowerSourceServer forwards its source's notifier.
var _ contract.ChangeNotifier = (*PowerSourceServer)(nil)

// PowerSourceConfig carries the construction parameters of
// [NewPowerSource].
type PowerSourceConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Supply is what powers the device: [BatteryChargeLevel],
	// [BatteryPercentRemaining] or [WiredSupply].
	Supply PowerSupply
	// Replaceability is the battery's BatReplaceability; the zero value is
	// user-replaceable. A [WiredSupply] serves no battery attribute and
	// ignores it.
	Replaceability contract.BatteryReplaceability
}

// PowerSupply is the power a [PowerSourceServer] reports, one of three
// variants that exclude each other: [BatteryChargeLevel],
// [BatteryPercentRemaining] and [WiredSupply]. It is sealed: no other
// package implements it.
type PowerSupply interface {
	// surface is what the cluster serves for the supply; [ErrNoSource]
	// where it lacks the source it reads.
	surface(p *schema.VersionProfile) (*readOnly, error)
	// description is the Description matter.js gives a power source that
	// states none (packages/node/src/behaviors/power-source/
	// PowerSourceServer.ts:40-46 at 2fc8945be).
	description() string
	// notifier is the source whose changes are the cluster's.
	notifier() any
	// read answers an attribute only this supply has a value for.
	read(ctx context.Context, attrID datatype.AttributeID) (any, bool)
}

// BatteryChargeLevel is a battery with a boolean low-battery signal: the
// server serves BatChargeLevel; BatPercentRemaining is not advertised
// (optional conformance [BAT] — a bool source has no percentage to
// report).
type BatteryChargeLevel struct {
	Source contract.BoolMeasurementSource
}

// BatteryPercentRemaining is a battery with a derived percentage (e.g. an
// OperatingVoltageLevelSensor): the server serves BatPercentRemaining from
// it; BatChargeLevel still reports OK — there is no boolean low-battery
// signal to derive Warning from, so it answers as a bool source without an
// observation does.
type BatteryPercentRemaining struct {
	Source contract.FloatMeasurementSource
}

// WiredSupply is a mains-powered device's power source: the Wired
// feature, WiredCurrentType from Current (AC for the zero value, as
// matter.js defaults it), Description "Mains power".
type WiredSupply struct {
	Current contract.WiredCurrent
}

func (b BatteryChargeLevel) surface(p *schema.VersionProfile) (*readOnly, error) {
	if b.Source == nil {
		return nil, ErrNoSource
	}
	return boundServer(p, powerSourceInst, attrPwrBatChargeLevel, attrPwrBatReplacementNeeded)
}

func (BatteryChargeLevel) description() string { return batteryPower }
func (b BatteryChargeLevel) notifier() any     { return b.Source }

func (b BatteryChargeLevel) read(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	low, observed := b.Source.MatterBoolValue(ctx)
	return batteryLow(attrID, low && observed)
}

func (b BatteryPercentRemaining) surface(p *schema.VersionProfile) (*readOnly, error) {
	if b.Source == nil {
		return nil, ErrNoSource
	}
	return boundServer(p, powerSourceFloatInst, attrPwrBatChargeLevel, attrPwrBatReplacementNeeded, attrPwrBatPercentRemaining)
}

func (BatteryPercentRemaining) description() string { return batteryPower }
func (b BatteryPercentRemaining) notifier() any     { return b.Source }

func (b BatteryPercentRemaining) read(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != attrPwrBatPercentRemaining {
		return batteryLow(attrID, false)
	}
	if v, ok := reading(ctx, b.Source); ok {
		return percentToHalfPercent(v), true
	}
	return nil, true // served but unknown: quality X permits null
}

// surface of a mains-powered device is constant: nothing moves.
func (WiredSupply) surface(p *schema.VersionProfile) (*readOnly, error) {
	return boundServer(p, powerSourceWiredInst)
}
func (WiredSupply) description() string { return "Mains power" }
func (WiredSupply) notifier() any       { return nil }

func (w WiredSupply) read(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != attrPwrWiredCurrentType {
		return nil, false
	}
	if w.Current == contract.WiredCurrentDC {
		return uint8(psdef.WiredCurrentTypeDc), true
	}
	return uint8(psdef.WiredCurrentTypeAc), true
}

// batteryPower is a battery's Description.
const batteryPower = "Battery power"

// batteryLow answers the two attributes a low-battery signal drives. The
// contract carries no Critical level: a low battery is Warning at most.
func batteryLow(attrID datatype.AttributeID, low bool) (any, bool) {
	switch attrID {
	case attrPwrBatChargeLevel:
		if low {
			return batChargeWarning, true
		}
		return batChargeOK, true
	case attrPwrBatReplacementNeeded:
		return low, true
	}
	return nil, false
}

// ErrNoSupply is [NewPowerSource]'s refusal of a configuration without a
// Supply.
var ErrNoSupply = errors.New("measurement: PowerSource needs a Supply")

// NewPowerSource constructs the PowerSource server of cfg.Supply;
// [ErrNoSupply] without one, [ErrNoSource] for a battery without a source.
func NewPowerSource(cfg PowerSourceConfig) (*PowerSourceServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.PowerSourceConfig"); err != nil {
		return nil, err
	}
	if cfg.Supply == nil {
		return nil, ErrNoSupply
	}
	surface, err := cfg.Supply.surface(cfg.Version)
	if err != nil {
		return nil, err
	}
	return &PowerSourceServer{readOnly: surface, supply: cfg.Supply, replaceability: cfg.Replaceability}, nil
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by forwarding
// the wrapped source's notifier, as [ElectricalPowerServer] does: a
// battery that rides as a device's PowerSource beside a measurement of
// another class ([endpoint.Spec.PowerSource]) is neither the endpoint's
// Source nor its Measurement, so without this the bridge never hears its
// changes and a subscribed controller sees BatPercentRemaining or
// BatReplacementNeeded only on a read. matter.js reports every change of a
// behavior's state through its own Datasource
// (packages/node/src/behavior/state/managed/Datasource.ts:369-371 at
// 2fc8945be, the onChange callback). Returns a no-op unsubscribe when the
// source cannot notify.
// cb gets the context the source notifies under.
func (s *PowerSourceServer) OnMatterValueChanged(cb func(ctx context.Context)) func() {
	return onSourceChanged(s.supply.notifier(), cb)
}

// SetEndpoint stamps the endpoint id this power source is mounted on so
// EndpointList (0x001F) reports it. The endpoint assembler calls this after
// construction, mirroring the BasicInformation / GeneralDiagnostics pattern.
func (s *PowerSourceServer) SetEndpoint(endpoint datatype.EndpointNumber) { s.endpoint = endpoint }

// MatterRead resolves an attribute by ID against the underlying source.
func (s *PowerSourceServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.elements.ReadGlobal(attrID)
	case attrPwrStatus:
		return pwrStatusActive, true
	case attrPwrOrder:
		return uint8(1), true // primary source
	case attrPwrDescription:
		return s.supply.description(), true
	case attrPwrEndpointList:
		// EndpointList names the endpoints this power source feeds. We mount
		// one power source per bridged device endpoint, so the list is the
		// single stamped endpoint. An unset (zero) endpoint reports the empty
		// list, which Matter §11.7.7.32 permits as "unspecified".
		// matter.js: power-source-cluster.element.ts:129-132 at 2fc8945be,
		// EndpointList (0x001F).
		if s.endpoint == 0 {
			return []datatype.EndpointNumber{}, true
		}
		return []datatype.EndpointNumber{s.endpoint}, true
	}
	if !s.elements.Serves(attrID) {
		return nil, false
	}
	if attrID == attrPwrBatReplaceability {
		return batReplaceability(s.replaceability), true
	}
	return s.supply.read(ctx, attrID)
}

// percentToHalfPercent converts a 0-100 battery percentage to Matter's
// BatPercentRemaining wire encoding — half-percent units, uint8
// 0..200 — per Matter §11.7.7.13 / matter.js
// power-source-cluster.element.ts:68-71 (constraint "max 200"). Rounds
// first, then clamps — a value like 100.4 % rounds to 200.8 half-
// percent before the ceiling clamps it to 200, rather than clamping
// the percentage to 100 first and losing the distinction.
func percentToHalfPercent(pct float64) uint8 {
	return uint8(boundedInt64(pct*2, 0, 200)) //nolint:gosec // held to 0..200
}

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
// The cluster is stateless under NODE: nothing in it changes.
type PowerTopologyServer struct{ *readOnly }

// PowerTopologyConfig carries the construction parameters of
// [NewPowerTopology]; the server serves the NODE topology.
type PowerTopologyConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
}

// NewPowerTopology returns the NODE-topology server.
func NewPowerTopology(cfg PowerTopologyConfig) (*PowerTopologyServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.PowerTopologyConfig"); err != nil {
		return nil, err
	}
	surface, err := boundServer(cfg.Version, powerTopologyInst)
	if err != nil {
		return nil, err
	}
	return &PowerTopologyServer{surface}, nil
}

// MatterRead answers the cluster's globals; under NODE it has no other
// conformant attributes.
func (s *PowerTopologyServer) MatterRead(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.elements.ReadGlobal(attrID)
	}
	return nil, false
}

// energyOf adapts a consolidated electrical group to the single-value surface
// ElectricalEnergyServer reads, so the energy cluster sees the counter rather
// than the group's headline active-power reading.
type energyOf struct {
	r contract.ElectricalReadings
}

// MatterFloatValue returns the group's energy counter, read under ctx.
func (e energyOf) MatterFloatValue(ctx context.Context) (float64, bool) { return e.r.Energy(ctx) }

// MatterMeasurementClass reports the group's class; the adapter changes which
// reading is surfaced, not what the source is.
func (e energyOf) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementElectrical
}

// OnMatterValueChanged forwards the group's notifier so the energy cluster is
// marked dirty when any member updates.
// cb gets the context the source notifies under.
func (e energyOf) OnMatterValueChanged(cb func(ctx context.Context)) func() {
	return onSourceChanged(e.r, cb)
}
