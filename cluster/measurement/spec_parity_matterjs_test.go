// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package measurement

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	aqdef "thingfabric.dev/go-fabric/cluster/spec/airquality"
	booldef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	co2def "thingfabric.dev/go-fabric/cluster/spec/carbondioxideconcentrationmeasurement"
	codef "thingfabric.dev/go-fabric/cluster/spec/carbonmonoxideconcentrationmeasurement"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	flowdef "thingfabric.dev/go-fabric/cluster/spec/flowmeasurement"
	hchodef "thingfabric.dev/go-fabric/cluster/spec/formaldehydeconcentrationmeasurement"
	illdef "thingfabric.dev/go-fabric/cluster/spec/illuminancemeasurement"
	no2def "thingfabric.dev/go-fabric/cluster/spec/nitrogendioxideconcentrationmeasurement"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	o3def "thingfabric.dev/go-fabric/cluster/spec/ozoneconcentrationmeasurement"
	pm10def "thingfabric.dev/go-fabric/cluster/spec/pm10concentrationmeasurement"
	pm1def "thingfabric.dev/go-fabric/cluster/spec/pm1concentrationmeasurement"
	pm25def "thingfabric.dev/go-fabric/cluster/spec/pm25concentrationmeasurement"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	prsdef "thingfabric.dev/go-fabric/cluster/spec/pressuremeasurement"
	radondef "thingfabric.dev/go-fabric/cluster/spec/radonconcentrationmeasurement"
	rhdef "thingfabric.dev/go-fabric/cluster/spec/relativehumiditymeasurement"
	soildef "thingfabric.dev/go-fabric/cluster/spec/soilmeasurement"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	tmpdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	tvocdef "thingfabric.dev/go-fabric/cluster/spec/totalvolatileorganiccompoundsconcentrationmeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// specReadings is a consolidated electrical group for the parity check.
type specReadings struct{ stubFloatSrc }

func (specReadings) ActivePower(_ context.Context) (float64, bool) { return 1, true }
func (specReadings) Voltage(context.Context) (float64, bool)       { return 230, true }
func (specReadings) Current(_ context.Context) (float64, bool)     { return 100, true }
func (specReadings) Frequency(context.Context) (float64, bool)     { return 50, true }
func (specReadings) Energy(context.Context) (float64, bool)        { return 10, true }
func (specReadings) HasEnergy() bool                               { return true }

// selectingOccupancy is an occupancy reading that states its sensor's
// selection.
type selectingOccupancy struct{ sel contract.OccupancySelection }

func (selectingOccupancy) MatterBoolValue(_ context.Context) (value, observed bool) {
	return true, true
}

func (selectingOccupancy) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementOccupancy
}
func (s selectingOccupancy) MatterOccupancySelection() contract.OccupancySelection { return s.sel }

// TestServersMatchTheGeneratedDefinitions holds every measurement server
// against its matter.js element (cluster/spec, ADR 0013) for the feature
// selection it serves: FeatureMap and ClusterRevision as the definition
// says, the mandatory attributes and events listed, nothing disallowed,
// UNSUPPORTED_WRITE on every read-only attribute.
func TestServersMatchTheGeneratedDefinitions(t *testing.T) {
	t.Parallel()
	f := stubFloatSrc(21.5)
	b := stubBoolSrc(true)
	cases := []struct {
		name     string
		srv      contract.ClusterServer
		def      *spec.Cluster
		features uint32
	}{
		{"Temperature", mustServer(NewTemperature(TemperatureConfig{Version: versiontest.Profile(), Source: f})), tmpdef.Definition(versiontest.Profile()), 0},
		{"Humidity", mustServer(NewHumidity(HumidityConfig{Version: versiontest.Profile(), Source: f})), rhdef.Definition(versiontest.Profile()), 0},
		{"Illuminance", mustServer(NewIlluminance(IlluminanceConfig{Version: versiontest.Profile(), Source: f})), illdef.Definition(versiontest.Profile()), 0},
		{"Pressure", mustServer(NewPressure(PressureConfig{Version: versiontest.Profile(), Source: f})), prsdef.Definition(versiontest.Profile()), 0},
		{"Flow", mustServer(NewFlow(FlowConfig{Version: versiontest.Profile(), Source: f})), flowdef.Definition(versiontest.Profile()), 0},
		{"BooleanState", mustServer(sourcedBooleanState(versiontest.Profile(), b)), booldef.Definition(versiontest.Profile()), uint32(booldef.FeatureChangeEvent)},
		{"OccupancySensing", mustServer(sourcedOccupancy(versiontest.Profile(), b)), occdef.Definition(versiontest.Profile()), uint32(occdef.FeaturePassiveInfrared | occdef.FeatureOccupancyEvent)},
		{"OccupancySensing selected", mustServer(sourcedOccupancy(versiontest.Profile(), selectingOccupancy{
			contract.OccupancySelection{Detectors: contract.OccupancyDetectorUltrasonic | contract.OccupancyDetectorRadar, NoOccupancyEvent: true},
		})), occdef.Definition(versiontest.Profile()), uint32(occdef.FeatureUltrasonic | occdef.FeatureRadar)},
		{"AirQuality", mustServer(NewAirQuality(AirQualityConfig{Version: versiontest.Profile(), Class: contract.MeasurementCO2, Source: f})), aqdef.Definition(versiontest.Profile()), 0},
		{"CO2", mustServer(NewCO2Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), co2def.Definition(versiontest.Profile()), uint32(co2def.FeatureNumericMeasurement)},
		{"PM2.5", mustServer(NewPM25Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), pm25def.Definition(versiontest.Profile()), uint32(pm25def.FeatureNumericMeasurement)},
		{"PM10", mustServer(NewPM10Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), pm10def.Definition(versiontest.Profile()), uint32(pm10def.FeatureNumericMeasurement)},
		{"CO", mustServer(NewCOConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), codef.Definition(versiontest.Profile()), uint32(codef.FeatureNumericMeasurement)},
		{"NO2", mustServer(NewNO2Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), no2def.Definition(versiontest.Profile()), uint32(no2def.FeatureNumericMeasurement)},
		{"Ozone", mustServer(NewOzoneConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), o3def.Definition(versiontest.Profile()), uint32(o3def.FeatureNumericMeasurement)},
		{"Formaldehyde", mustServer(NewFormaldehydeConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), hchodef.Definition(versiontest.Profile()), uint32(hchodef.FeatureNumericMeasurement)},
		{"PM1", mustServer(NewPM1Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), pm1def.Definition(versiontest.Profile()), uint32(pm1def.FeatureNumericMeasurement)},
		{"TVOC", mustServer(NewTVOCConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), tvocdef.Definition(versiontest.Profile()), uint32(tvocdef.FeatureNumericMeasurement)},
		{"Radon", mustServer(NewRadonConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), radondef.Definition(versiontest.Profile()), uint32(radondef.FeatureNumericMeasurement)},
		{"PowerSource bool", mustServer(NewPowerSource(PowerSourceConfig{Version: versiontest.Profile(), Supply: BatteryChargeLevel{Source: b}})), psdef.Definition(versiontest.Profile()), uint32(psdef.FeatureBattery)},
		{"PowerSource float", mustServer(NewPowerSource(PowerSourceConfig{Version: versiontest.Profile(), Supply: BatteryPercentRemaining{Source: f}})), psdef.Definition(versiontest.Profile()), uint32(psdef.FeatureBattery)},
		{"PowerSource wired", mustServer(NewPowerSource(PowerSourceConfig{Version: versiontest.Profile(), Supply: WiredSupply{Current: contract.WiredCurrentDC}})), psdef.Definition(versiontest.Profile()), uint32(psdef.FeatureWired)},
		{"PowerTopology", mustServer(NewPowerTopology(PowerTopologyConfig{Version: versiontest.Profile()})), ptdef.Definition(versiontest.Profile()), uint32(ptdef.FeatureNodeTopology)},
		{"ElectricalPower", mustServer(NewElectricalPower(ElectricalPowerConfig{Version: versiontest.Profile(), Source: f})), epmdef.Definition(versiontest.Profile()), uint32(epmdef.FeatureAlternatingCurrent)},
		{"ElectricalPower readings", mustServer(NewElectricalPower(ElectricalPowerConfig{Version: versiontest.Profile(), Source: specReadings{f}, Readings: specReadings{f}})), epmdef.Definition(versiontest.Profile()), uint32(epmdef.FeatureAlternatingCurrent)},
		{"ElectricalEnergy", mustServer(NewElectricalEnergy(ElectricalEnergyConfig{Version: versiontest.Profile(), Source: f})), eemdef.Definition(versiontest.Profile()), uint32(eemdef.FeatureImportedEnergy | eemdef.FeatureCumulativeEnergy)},
		{"SoilMeasurement", mustServer(NewSoilMeasurement(SoilMeasurementConfig{Version: versiontest.Profile(), Source: &soilStub{value: 40, observed: true, limits: demoSoilLimits()}})), soildef.Definition(versiontest.Profile()), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spectest.CheckServer(t, tc.srv, tc.def, tc.features)
			writeChangesNothing(t, tc.srv)
		})
	}
}

// writeChangesNothing holds the write of a server that stores no written
// value: every listed attribute, and one the cluster does not define,
// answers a refusal that names no changed attribute, the same refusal a
// second time.
func writeChangesNothing(t *testing.T, srv contract.ClusterServer) {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, id := range slices.Concat(srv.MatterDescribe().Attributes, []datatype.AttributeID{0x7FF0}) {
		changed, err := srv.MatterWrite(ctx, id, uint64(0))
		_, werr := srv.MatterWrite(ctx, id, uint64(0))
		if len(changed) > 0 || err == nil || werr == nil || err.Error() != werr.Error() || specserver.StatusOf(err) != specserver.StatusOf(werr) {
			t.Errorf("attribute 0x%04X: MatterWrite = %v, %v; want no change and the refusal %v", id, changed, err, werr)
		}
	}
}

// TestElectricalValuesDecodeThroughTheGeneratedCodecs encodes the
// Accuracy and CumulativeEnergyImported values the electrical servers
// report and decodes them with the generated decoders (Accuracy with the
// attribute's, CumulativeEnergyImported with its struct's): the wire shape
// a typed controller reads is the generated one.
func TestElectricalValuesDecodeThroughTheGeneratedCodecs(t *testing.T) {
	t.Parallel()
	f := stubFloatSrc(12.5)
	v, ok := mustServer(NewElectricalPower(ElectricalPowerConfig{Version: versiontest.Profile(), Source: f})).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), epmdef.AttrAccuracy)
	list, isList := v.([]epmdef.MeasurementAccuracyStruct)
	if !ok || !isList || len(list) != 4 {
		t.Fatalf("ElectricalPowerMeasurement Accuracy = %T (%v), want an entry per served measurement type", v, ok)
	}
	if _, err := epmdef.Definition(versiontest.Profile()).Attribute(epmdef.AttrAccuracy).Decode(spectest.Decode(t, spectest.Encode(t, spec.List[epmdef.MeasurementAccuracyStruct](list)))); err != nil {
		t.Errorf("ElectricalPowerMeasurement Accuracy does not decode: %v", err)
	}
	v, ok = mustServer(NewElectricalEnergy(ElectricalEnergyConfig{Version: versiontest.Profile(), Source: f})).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), eemdef.AttrAccuracy)
	acc, isStruct := v.(eemdef.MeasurementAccuracyStruct)
	if !ok || !isStruct {
		t.Fatalf("ElectricalEnergyMeasurement Accuracy = %T (%v), want one AccuracyStruct", v, ok)
	}
	got, err := eemdef.Definition(versiontest.Profile()).Attribute(eemdef.AttrAccuracy).Decode(spectest.Decode(t, spectest.Encode(t, acc)))
	if err != nil {
		t.Errorf("ElectricalEnergyMeasurement Accuracy does not decode: %v", err)
	} else if d, _ := got.(eemdef.MeasurementAccuracyStruct); d.MeasurementType != eemdef.MeasurementTypeElectricalEnergy || len(d.AccuracyRanges) != 1 || d.AccuracyRanges[0].FixedMax == nil {
		t.Errorf("ElectricalEnergyMeasurement Accuracy decoded as %+v", got)
	}
	v, _ = mustServer(NewElectricalEnergy(ElectricalEnergyConfig{Version: versiontest.Profile(), Source: f})).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), eemdef.AttrCumulativeEnergyImported)
	e, isEnergy := v.(eemdef.EnergyMeasurementStruct)
	if !isEnergy {
		t.Fatalf("CumulativeEnergyImported = %T", v)
	}
	spectest.RoundTrip(t, e, spec.DecodeStruct[eemdef.EnergyMeasurementStruct])
	spectest.RoundTripEvent(t, booldef.Definition(versiontest.Profile()), booldef.EventStateChange, booldef.StateChangeEvent{StateValue: true})
}

// unobservedFloat, unobservedBool and unobservedReadings are sources that
// have observed nothing yet.
type (
	unobservedFloat    struct{}
	unobservedBool     struct{}
	unobservedReadings struct{ unobservedFloat }
)

func (unobservedFloat) MatterFloatValue(_ context.Context) (float64, bool)      { return 0, false }
func (unobservedFloat) MatterMeasurementClass() contract.MeasurementClass       { return 0 }
func (unobservedBool) MatterBoolValue(_ context.Context) (value, observed bool) { return false, false }
func (unobservedBool) MatterMeasurementClass() contract.MeasurementClass        { return 0 }
func (unobservedReadings) ActivePower(_ context.Context) (float64, bool)        { return 0, false }
func (unobservedReadings) Voltage(context.Context) (float64, bool)              { return 0, false }
func (unobservedReadings) Current(_ context.Context) (float64, bool)            { return 0, false }
func (unobservedReadings) Frequency(context.Context) (float64, bool)            { return 0, false }
func (unobservedReadings) Energy(context.Context) (float64, bool)               { return 0, false }
func (unobservedReadings) HasEnergy() bool                                      { return true }

// TestUnobservedReadsAreNullOnlyWhereTheDefinitionAllows holds every
// projection of a source that has observed nothing to its matter.js
// element: an attribute reads null only when the element gives it quality
// X. A non-nullable attribute reads its default instead — matter.js's
// default of a non-nullable member is never null (packages/model/src/
// logic/SelectDefaultValue.ts:164-166 at 2fc8945be, null only
// `if (member.nullable)`).
func TestUnobservedReadsAreNullOnlyWhereTheDefinitionAllows(t *testing.T) {
	t.Parallel()
	f, b := unobservedFloat{}, unobservedBool{}
	cases := []struct {
		name string
		srv  contract.ClusterServer
		def  *spec.Cluster
	}{
		{"Temperature", mustServer(NewTemperature(TemperatureConfig{Version: versiontest.Profile(), Source: f})), tmpdef.Definition(versiontest.Profile())},
		{"Humidity", mustServer(NewHumidity(HumidityConfig{Version: versiontest.Profile(), Source: f})), rhdef.Definition(versiontest.Profile())},
		{"Illuminance", mustServer(NewIlluminance(IlluminanceConfig{Version: versiontest.Profile(), Source: f})), illdef.Definition(versiontest.Profile())},
		{"Pressure", mustServer(NewPressure(PressureConfig{Version: versiontest.Profile(), Source: f})), prsdef.Definition(versiontest.Profile())},
		{"Flow", mustServer(NewFlow(FlowConfig{Version: versiontest.Profile(), Source: f})), flowdef.Definition(versiontest.Profile())},
		{"BooleanState", mustServer(sourcedBooleanState(versiontest.Profile(), b)), booldef.Definition(versiontest.Profile())},
		{"OccupancySensing", mustServer(sourcedOccupancy(versiontest.Profile(), b)), occdef.Definition(versiontest.Profile())},
		{"AirQuality", mustServer(NewAirQuality(AirQualityConfig{Version: versiontest.Profile(), Class: contract.MeasurementCO2, Source: f})), aqdef.Definition(versiontest.Profile())},
		{"CO2", mustServer(NewCO2Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), co2def.Definition(versiontest.Profile())},
		{"PM2.5", mustServer(NewPM25Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), pm25def.Definition(versiontest.Profile())},
		{"PM10", mustServer(NewPM10Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), pm10def.Definition(versiontest.Profile())},
		{"CO", mustServer(NewCOConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), codef.Definition(versiontest.Profile())},
		{"NO2", mustServer(NewNO2Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), no2def.Definition(versiontest.Profile())},
		{"Ozone", mustServer(NewOzoneConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), o3def.Definition(versiontest.Profile())},
		{"Formaldehyde", mustServer(NewFormaldehydeConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), hchodef.Definition(versiontest.Profile())},
		{"PM1", mustServer(NewPM1Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), pm1def.Definition(versiontest.Profile())},
		{"TVOC", mustServer(NewTVOCConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), tvocdef.Definition(versiontest.Profile())},
		{"Radon", mustServer(NewRadonConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: f})), radondef.Definition(versiontest.Profile())},
		{"PowerSource bool", mustServer(NewPowerSource(PowerSourceConfig{Version: versiontest.Profile(), Supply: BatteryChargeLevel{Source: b}})), psdef.Definition(versiontest.Profile())},
		{"PowerSource float", mustServer(NewPowerSource(PowerSourceConfig{Version: versiontest.Profile(), Supply: BatteryPercentRemaining{Source: f}})), psdef.Definition(versiontest.Profile())},
		{"ElectricalPower", mustServer(NewElectricalPower(ElectricalPowerConfig{Version: versiontest.Profile(), Source: f})), epmdef.Definition(versiontest.Profile())},
		{"ElectricalPower readings", mustServer(NewElectricalPower(ElectricalPowerConfig{Version: versiontest.Profile(), Source: unobservedReadings{}, Readings: unobservedReadings{}})), epmdef.Definition(versiontest.Profile())},
		{"ElectricalEnergy", mustServer(NewElectricalEnergy(ElectricalEnergyConfig{Version: versiontest.Profile(), Source: f})), eemdef.Definition(versiontest.Profile())},
		{"SoilMeasurement", mustServer(NewSoilMeasurement(SoilMeasurementConfig{Version: versiontest.Profile(), Source: &soilStub{limits: demoSoilLimits()}})), soildef.Definition(versiontest.Profile())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, id := range tc.srv.MatterDescribe().Attributes {
				v, ok := tc.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
				if !ok || v != nil {
					continue
				}
				a := tc.def.Attribute(id)
				if a == nil {
					continue // a global; spectest.CheckServer holds those
				}
				if !a.Quality.Nullable {
					t.Errorf("%s (0x%04X) reads null while unobserved; the element has no quality X", a.Name, id)
				}
			}
		})
	}
}

// TestElectricalPowerReportsItsServedReadings: every reading the projected
// ElectricalPowerMeasurement serves is change-reported. matter.js
// broadcasts the changes of a behavior's state, a quieter property's when
// its QuietEvent emits and a changes-omitted one's never
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:167-172,
// :233-265 at 2fc8945be); Voltage, ActiveCurrent, ActivePower and
// Frequency are all of
// the quieter quality (packages/model/src/standard/elements/
// electrical-power-measurement.element.ts:54-55, :58-59, :70-71, :94-95).
func TestElectricalPowerReportsItsServedReadings(t *testing.T) {
	t.Parallel()
	srv := mustServer(NewElectricalPower(ElectricalPowerConfig{Version: versiontest.Profile(), Source: specReadings{}, Readings: specReadings{}}))
	reportable := srv.MatterDescribe().Reportable
	for _, id := range srv.MatterDescribe().Attributes {
		a := epmdef.Definition(versiontest.Profile()).Attribute(id)
		if a == nil || !a.Quality.Quieter {
			continue
		}
		if !slices.Contains(reportable, id) {
			t.Errorf("%s (0x%04X) is served and of the quieter quality, but not change-reported", a.Name, id)
		}
	}
}
