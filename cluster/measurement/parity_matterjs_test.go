// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package measurement

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	co2def "thingfabric.dev/go-fabric/cluster/spec/carbondioxideconcentrationmeasurement"
	codef "thingfabric.dev/go-fabric/cluster/spec/carbonmonoxideconcentrationmeasurement"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	hchodef "thingfabric.dev/go-fabric/cluster/spec/formaldehydeconcentrationmeasurement"
	no2def "thingfabric.dev/go-fabric/cluster/spec/nitrogendioxideconcentrationmeasurement"
	o3def "thingfabric.dev/go-fabric/cluster/spec/ozoneconcentrationmeasurement"
	pm10def "thingfabric.dev/go-fabric/cluster/spec/pm10concentrationmeasurement"
	pm1def "thingfabric.dev/go-fabric/cluster/spec/pm1concentrationmeasurement"
	pm25def "thingfabric.dev/go-fabric/cluster/spec/pm25concentrationmeasurement"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	radondef "thingfabric.dev/go-fabric/cluster/spec/radonconcentrationmeasurement"
	tvocdef "thingfabric.dev/go-fabric/cluster/spec/totalvolatileorganiccompoundsconcentrationmeasurement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	matterparity "thingfabric.dev/go-fabric/parity"
)

// The measurement package implements the sensor-side clusters
// (Temperature/Humidity/Illuminance/Pressure/Occupancy/BooleanState/
// ElectricalPower/ElectricalEnergy and the concentration clusters) plus
// PowerSource. This file holds a hand-written list of PowerSource's
// mandatory attributes against the server, and the feature-gated attributes
// and the concentration clusters' shared revision against the matter.js
// snapshot (parity/schema.json).

type matterCluster struct {
	ID         uint32            `json:"id"`
	Name       string            `json:"name"`
	Revision   uint16            `json:"revision"`
	FeatureMap uint32            `json:"featureMap"`
	Attributes []matterAttribute `json:"attributes"`
}

// matterAttribute is one attribute row of the snapshot. Conformance is
// the raw matter.js conformance expression ("M", "BAT", "IMPE & CUME",
// "[REPLC]", …) — the contract that decides whether an attribute may,
// must, or must not be published for a given FeatureMap.
type matterAttribute struct {
	ID          uint32 `json:"id"`
	Name        string `json:"name"`
	Conformance string `json:"conformance"`
}

type matterSchema struct {
	Clusters []matterCluster `json:"clusters"`
}

func loadMatterSchemaT(t *testing.T) *matterSchema {
	t.Helper()
	var s matterSchema
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatalf("unmarshal embedded parity/schema.json: %v", err)
	}
	if len(s.Clusters) == 0 {
		t.Fatalf("parity/schema.json appears empty: %d clusters", len(s.Clusters))
	}
	return &s
}

func clusterByID(s *matterSchema, id uint32) (matterCluster, bool) {
	for _, c := range s.Clusters {
		if c.ID == id {
			return c, true
		}
	}
	return matterCluster{}, false
}

// TestParityMatterJS_PowerSourceMandatoryAttributes asserts that
// PowerSourceServer.MatterDescribe().Attributes covers every mandatory attribute
// of matter.js
// packages/model/src/standard/elements/power-source-cluster.element.ts,
// including EndpointList (0x001F).
func TestParityMatterJS_PowerSourceMandatoryAttributes(t *testing.T) {
	t.Parallel()
	srv := mustServer(NewPowerSource(PowerSourceConfig{Version: versiontest.Profile(), Supply: BatteryChargeLevel{Source: stubBoolSrc(false)}}))
	attrs := make(map[uint32]bool, len(srv.MatterDescribe().Attributes))
	for _, id := range srv.MatterDescribe().Attributes {
		attrs[uint32(id)] = true
	}
	mandatory := []struct {
		id   uint32
		name string
	}{
		{uint32(attrPwrStatus), "Status (0x0000)"},
		{uint32(attrPwrOrder), "Order (0x0001)"},
		{uint32(attrPwrDescription), "Description (0x0002)"},
		{uint32(attrPwrBatChargeLevel), "BatChargeLevel (0x000E)"},
		{uint32(attrPwrBatReplacementNeeded), "BatReplacementNeeded (0x000F)"},
		{uint32(attrPwrBatReplaceability), "BatReplaceability (0x0010)"},
		{uint32(attrPwrEndpointList), "EndpointList (0x001F)"},
	}
	for _, m := range mandatory {
		if !attrs[m.id] {
			t.Errorf("PowerSource description Attributes missing mandatory %s", m.name)
		}
	}
	// Also verify MatterRead returns (_, true) for each mandatory attr.
	for _, m := range mandatory {
		_, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(m.id))
		if !ok {
			t.Errorf("PowerSource MatterRead(0x%04X) returned ok=false for mandatory %s", m.id, m.name)
		}
	}
}

// stubBoolSrc is a minimal contract.BoolMeasurementSource for tests.
type stubBoolSrc bool

func (s stubBoolSrc) MatterBoolValue(_ context.Context) (value, observed bool) { return bool(s), true }

func (stubBoolSrc) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementBattery
}

// stubFloatSrc is a minimal contract.FloatMeasurementSource for tests.
type stubFloatSrc float64

func (s stubFloatSrc) MatterFloatValue(_ context.Context) (value float64, observed bool) {
	return float64(s), true
}

func (stubFloatSrc) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementPower
}

// featureBitsByCluster pins the FeatureMap bit index of every feature
// the clusters below can advertise. The indices are stated here by hand,
// apart from the `bit` the embedded schema snapshot carries, after the
// matter.js element files:
//
//	packages/model/src/standard/elements/power-source-cluster.element.ts
//	packages/model/src/standard/elements/electrical-energy-measurement.element.ts
//	packages/model/src/standard/elements/electrical-power-measurement.element.ts
//	packages/model/src/standard/elements/concentration-measurement.element.ts
var featureBitsByCluster = map[uint32]map[string]uint32{
	uint32(psdef.ClusterID):    {"WIRED": 0, "BAT": 1, "RECHG": 2, "REPLC": 3},
	uint32(eemdef.ClusterID):   {"IMPE": 0, "EXPE": 1, "CUME": 2, "PERE": 3, "APPE": 4, "REAE": 5},
	uint32(epmdef.ClusterID):   {"DIRC": 0, "ALTC": 1, "POLY": 2, "HARM": 3, "PWRQ": 4},
	uint32(co2def.ClusterID):   concentrationFeatureBits,
	uint32(pm10def.ClusterID):  concentrationFeatureBits,
	uint32(radondef.ClusterID): concentrationFeatureBits,
	uint32(codef.ClusterID):    concentrationFeatureBits,
	uint32(tvocdef.ClusterID):  concentrationFeatureBits,
	uint32(pm25def.ClusterID):  concentrationFeatureBits,
	uint32(o3def.ClusterID):    concentrationFeatureBits,
	uint32(no2def.ClusterID):   concentrationFeatureBits,
	uint32(pm1def.ClusterID):   concentrationFeatureBits,
	uint32(hchodef.ClusterID):  concentrationFeatureBits,
}

// concentrationFeatureBits are the ten concentration clusters' shared
// FeatureMap bits.
var concentrationFeatureBits = map[string]uint32{"MEA": 0, "LEV": 1, "MED": 2, "CRI": 3, "PEA": 4, "AVG": 5}

// selectedFloatSrc is a concentration reading with a selection.
type selectedFloatSrc struct {
	stubFloatSrc
	sel contract.ConcentrationSelection
}

func (s selectedFloatSrc) MatterConcentrationSelection() contract.ConcentrationSelection {
	return s.sel
}

// mandatoryUnderFeatureMap decides whether a matter.js conformance
// expression obliges a server advertising fm to publish the attribute.
// Only the unconditional forms are modelled: "M" (always mandatory) and
// a conjunction of feature names ("BAT", "IMPE & CUME"). Optional forms
// ("O", "[X]", "[REPLC | RECHG]") and desc-driven
// expressions carry no publish obligation in either direction and report
// modelled=false so the caller skips them.
func mandatoryUnderFeatureMap(conformance string, bits map[string]uint32, fm uint32) (required, modelled bool) {
	term := conformance
	// Trailing qualifiers such as ", D" (deprecated) do not change the
	// publish obligation of the leading term.
	if i := strings.Index(term, ","); i >= 0 {
		term = term[:i]
	}
	term = strings.TrimSpace(term)
	if term == "M" {
		return true, true
	}
	if term == "" || strings.ContainsAny(term, "[]|!()<>=") {
		return false, false
	}
	required = true
	for name := range strings.SplitSeq(term, "&") {
		bit, known := bits[strings.TrimSpace(name)]
		if !known {
			return false, false
		}
		if fm&(1<<bit) == 0 {
			required = false
		}
	}
	return required, true
}

// TestParityMatterJS_FeatureGatedAttributesMatchFeatureMap asserts that
// PowerSource, the two Electrical clusters and five concentration
// selections publish, of the attributes whose conformance the test models
// (mandatoryUnderFeatureMap), exactly those their advertised FeatureMap
// makes mandatory. Both halves bite: a feature bit
// set without its mandatory attributes leaves a controller reading
// UnsupportedAttribute for something the cluster declared it has, and an
// attribute served while its gating feature is clear is a schematically
// inconsistent cluster.
func TestParityMatterJS_FeatureGatedAttributesMatchFeatureMap(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	// A cluster server that also advertises its attribute set — the pair
	// the dispatcher reads when it answers a wildcard read.
	type listingServer interface {
		contract.ClusterServer
	}
	cases := []struct {
		name string
		srv  listingServer
	}{
		{"PowerSource", mustServer(NewPowerSource(PowerSourceConfig{Version: versiontest.Profile(), Supply: BatteryChargeLevel{Source: stubBoolSrc(false)}}))},
		{"ElectricalEnergyMeasurement", mustServer(NewElectricalEnergy(ElectricalEnergyConfig{Version: versiontest.Profile(), Source: stubFloatSrc(0)}))},
		{"ElectricalPowerMeasurement", mustServer(NewElectricalPower(ElectricalPowerConfig{Version: versiontest.Profile(), Source: stubFloatSrc(0)}))},
		// The concentration selections (contract.ConcentrationSelection):
		// the numeric reading alone, every feature, the levels alone, and
		// MED closed onto LEV.
		{"CO2/MEA", mustServer(NewCO2Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: stubFloatSrc(0)}))},
		{"CO2/all", mustServer(NewCO2Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: selectedFloatSrc{sel: contract.ConcentrationSelection{
			Level: true, MediumLevel: true, CriticalLevel: true, Peak: true, Average: true,
		}}}))},
		{"PM10/LEV", mustServer(NewPM10Concentration(ConcentrationConfig{Version: versiontest.Profile(), Source: selectedFloatSrc{sel: contract.ConcentrationSelection{Level: true}}}))},
		{"Radon/PEA", mustServer(NewRadonConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: selectedFloatSrc{sel: contract.ConcentrationSelection{Peak: true}}}))},
		{"TVOC/AVG+MED", mustServer(NewTVOCConcentration(ConcentrationConfig{Version: versiontest.Profile(), Source: selectedFloatSrc{sel: contract.ConcentrationSelection{Average: true, MediumLevel: true}}}))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			js, ok := clusterByID(schema, uint32(c.srv.MatterDescribe().ID))
			if !ok {
				t.Fatalf("matter.js schema has no cluster 0x%04X", c.srv.MatterDescribe().ID)
			}
			bits, ok := featureBitsByCluster[uint32(c.srv.MatterDescribe().ID)]
			if !ok {
				t.Fatalf("no pinned feature-bit table for cluster 0x%04X", c.srv.MatterDescribe().ID)
			}
			raw, ok := c.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
			if !ok {
				t.Fatal("MatterRead(FeatureMap) ok = false")
			}
			fm, ok := raw.(uint32)
			if !ok {
				t.Fatalf("FeatureMap is %T, want uint32", raw)
			}
			advertised := make(map[uint32]bool, len(c.srv.MatterDescribe().Attributes))
			for _, id := range c.srv.MatterDescribe().Attributes {
				advertised[uint32(id)] = true
			}
			for _, a := range js.Attributes {
				required, modelled := mandatoryUnderFeatureMap(a.Conformance, bits, fm)
				if !modelled {
					continue
				}
				switch {
				case required && !advertised[a.ID]:
					t.Errorf("%s (0x%04X) is mandatory under FeatureMap 0x%02X (conformance %q) but is not published",
						a.Name, a.ID, fm, a.Conformance)
				case !required && advertised[a.ID]:
					t.Errorf("%s (0x%04X) is published but its gating feature(s) %q are absent from FeatureMap 0x%02X",
						a.Name, a.ID, a.Conformance, fm)
				}
			}
		})
	}
}

// TestParityMatterJS_ConcentrationClustersShareRevision pins the ten
// concentration clusters: they share the spec shape, so one revision
// constant holds for all of them, and matter.js's elements give the revision
// per id.
func TestParityMatterJS_ConcentrationClustersShareRevision(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	concentrationIDs := []struct {
		id   uint32
		name string
	}{
		{0x040D, "CarbonDioxideConcentrationMeasurement"},
		{0x042A, "Pm25ConcentrationMeasurement"},
		{0x042D, "Pm10ConcentrationMeasurement"},
		{0x040C, "CarbonMonoxideConcentrationMeasurement"},
		{0x0413, "NitrogenDioxideConcentrationMeasurement"},
		{0x0415, "OzoneConcentrationMeasurement"},
		{0x042B, "FormaldehydeConcentrationMeasurement"},
		{0x042C, "Pm1ConcentrationMeasurement"},
		{0x042E, "TotalVolatileOrganicCompoundsConcentrationMeasurement"},
		{0x042F, "RadonConcentrationMeasurement"},
	}
	for _, c := range concentrationIDs {
		js, ok := clusterByID(schema, c.id)
		if !ok {
			t.Errorf("matter.js schema has no cluster 0x%04X (%s)", c.id, c.name)
			continue
		}
		t.Run(js.Name, func(t *testing.T) {
			t.Parallel()
			revision := spec.DefinitionsOf(versiontest.Profile()).Cluster(datatype.ClusterID(js.ID)).Revision
			if revision != js.Revision {
				t.Errorf("code revision %d != matter.js %d for %s (0x%04X)",
					revision, js.Revision, js.Name, js.ID)
			}
		})
	}
	// Sanity — make sure we covered the "common shape" assumption.
	revs := []uint16{}
	for _, c := range concentrationIDs {
		js, ok := clusterByID(schema, c.id)
		if ok {
			revs = append(revs, js.Revision)
		}
	}
	slices.Sort(revs)
	if len(revs) > 0 && revs[0] != revs[len(revs)-1] {
		t.Errorf("concentration cluster revisions diverge in matter.js: %v — split the constants", revs)
	}
}
