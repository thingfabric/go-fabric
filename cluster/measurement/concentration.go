// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package measurement

// The seven concentration clusters beyond CO2 / PM2.5 / PM10. Each is the
// ConcentrationMeasurement family shape (the same attribute layout,
// features and revision as the base cluster), so each server is the
// shared concentrationServer bound to its own generated definition and
// MeasurementUnit. matter.js has no server logic for any of them:
// packages/node/src/behaviors/<name>/<Name>Server.ts is an empty
// subclass, and the family base concentration-measurement/ has no server
// file.

import (
	codef "thingfabric.dev/go-fabric/cluster/spec/carbonmonoxideconcentrationmeasurement"
	hchodef "thingfabric.dev/go-fabric/cluster/spec/formaldehydeconcentrationmeasurement"
	no2def "thingfabric.dev/go-fabric/cluster/spec/nitrogendioxideconcentrationmeasurement"
	o3def "thingfabric.dev/go-fabric/cluster/spec/ozoneconcentrationmeasurement"
	pm1def "thingfabric.dev/go-fabric/cluster/spec/pm1concentrationmeasurement"
	radondef "thingfabric.dev/go-fabric/cluster/spec/radonconcentrationmeasurement"
	tvocdef "thingfabric.dev/go-fabric/cluster/spec/totalvolatileorganiccompoundsconcentrationmeasurement"
	"thingfabric.dev/go-fabric/contract"
)

// concUnitBecquerelPerCubicMeter is the MeasurementUnitEnum member for
// Bq/m³, the unit the model carries for radon.
const concUnitBecquerelPerCubicMeter = uint8(radondef.MeasurementUnitBqm3)

// Each server inherits [cluster.DataVersionTracker] via concentrationServer.
var (
	_ contract.ClusterDataVersion = (*COConcentrationServer)(nil)
	_ contract.ClusterDataVersion = (*NO2ConcentrationServer)(nil)
	_ contract.ClusterDataVersion = (*OzoneConcentrationServer)(nil)
	_ contract.ClusterDataVersion = (*FormaldehydeConcentrationServer)(nil)
	_ contract.ClusterDataVersion = (*PM1ConcentrationServer)(nil)
	_ contract.ClusterDataVersion = (*TVOCConcentrationServer)(nil)
	_ contract.ClusterDataVersion = (*RadonConcentrationServer)(nil)
)

// COConcentrationServer projects a [contract.FloatMeasurementSource] onto
// CarbonMonoxideConcentrationMeasurement (0x040C). Model and wire unit:
// ppm.
type COConcentrationServer struct{ concentrationServer }

// NewCOConcentrationServer constructs a COConcentrationServer backed by src.
func NewCOConcentrationServer(src contract.FloatMeasurementSource) *COConcentrationServer {
	return &COConcentrationServer{newConcentrationServer(src, codef.Definition, concUnitPPM)}
}

// NO2ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto NitrogenDioxideConcentrationMeasurement (0x0413). Model and wire
// unit: ppm.
type NO2ConcentrationServer struct{ concentrationServer }

// NewNO2ConcentrationServer constructs a NO2ConcentrationServer backed by src.
func NewNO2ConcentrationServer(src contract.FloatMeasurementSource) *NO2ConcentrationServer {
	return &NO2ConcentrationServer{newConcentrationServer(src, no2def.Definition, concUnitPPM)}
}

// OzoneConcentrationServer projects a [contract.FloatMeasurementSource]
// onto OzoneConcentrationMeasurement (0x0415). Model and wire unit: ppm.
type OzoneConcentrationServer struct{ concentrationServer }

// NewOzoneConcentrationServer constructs an OzoneConcentrationServer backed by src.
func NewOzoneConcentrationServer(src contract.FloatMeasurementSource) *OzoneConcentrationServer {
	return &OzoneConcentrationServer{newConcentrationServer(src, o3def.Definition, concUnitPPM)}
}

// FormaldehydeConcentrationServer projects a
// [contract.FloatMeasurementSource] onto
// FormaldehydeConcentrationMeasurement (0x042B). Model and wire unit: ppm.
type FormaldehydeConcentrationServer struct{ concentrationServer }

// NewFormaldehydeConcentrationServer constructs a FormaldehydeConcentrationServer backed by src.
func NewFormaldehydeConcentrationServer(src contract.FloatMeasurementSource) *FormaldehydeConcentrationServer {
	return &FormaldehydeConcentrationServer{newConcentrationServer(src, hchodef.Definition, concUnitPPM)}
}

// PM1ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Pm1ConcentrationMeasurement (0x042C). Model and wire unit: µg/m³,
// as PM2.5 and PM10.
type PM1ConcentrationServer struct{ concentrationServer }

// NewPM1ConcentrationServer constructs a PM1ConcentrationServer backed by src.
func NewPM1ConcentrationServer(src contract.FloatMeasurementSource) *PM1ConcentrationServer {
	return &PM1ConcentrationServer{newConcentrationServer(src, pm1def.Definition, concUnitMicroGramPerCubicMeter)}
}

// TVOCConcentrationServer projects a [contract.FloatMeasurementSource]
// onto TotalVolatileOrganicCompoundsConcentrationMeasurement (0x042E).
// Model and wire unit: ppm.
type TVOCConcentrationServer struct{ concentrationServer }

// NewTVOCConcentrationServer constructs a TVOCConcentrationServer backed by src.
func NewTVOCConcentrationServer(src contract.FloatMeasurementSource) *TVOCConcentrationServer {
	return &TVOCConcentrationServer{newConcentrationServer(src, tvocdef.Definition, concUnitPPM)}
}

// RadonConcentrationServer projects a [contract.FloatMeasurementSource]
// onto RadonConcentrationMeasurement (0x042F). Model and wire unit: Bq/m³.
type RadonConcentrationServer struct{ concentrationServer }

// NewRadonConcentrationServer constructs a RadonConcentrationServer backed by src.
func NewRadonConcentrationServer(src contract.FloatMeasurementSource) *RadonConcentrationServer {
	return &RadonConcentrationServer{newConcentrationServer(src, radondef.Definition, concUnitBecquerelPerCubicMeter)}
}

// concentrationMaterializers installs the seven kinds the same way the
// CO2 / PM2.5 / PM10 kinds are installed: the concentration cluster plus
// the mandatory AirQuality cluster. None of the seven has a guideline in
// airQualityBands, so their AirQuality reads Unknown.
func concentrationMaterializers() {
	for class, build := range map[contract.MeasurementClass]func(contract.FloatMeasurementSource) contract.ClusterServer{
		contract.MeasurementCO:    func(f contract.FloatMeasurementSource) contract.ClusterServer { return NewCOConcentrationServer(f) },
		contract.MeasurementNO2:   func(f contract.FloatMeasurementSource) contract.ClusterServer { return NewNO2ConcentrationServer(f) },
		contract.MeasurementOzone: func(f contract.FloatMeasurementSource) contract.ClusterServer { return NewOzoneConcentrationServer(f) },
		contract.MeasurementFormaldehyde: func(f contract.FloatMeasurementSource) contract.ClusterServer {
			return NewFormaldehydeConcentrationServer(f)
		},
		contract.MeasurementPM1:   func(f contract.FloatMeasurementSource) contract.ClusterServer { return NewPM1ConcentrationServer(f) },
		contract.MeasurementTVOC:  func(f contract.FloatMeasurementSource) contract.ClusterServer { return NewTVOCConcentrationServer(f) },
		contract.MeasurementRadon: func(f contract.FloatMeasurementSource) contract.ClusterServer { return NewRadonConcentrationServer(f) },
	} {
		setMaterializer(class, airQualityServers(class, build))
	}
}
