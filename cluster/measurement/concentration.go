// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// concUnitBecquerelPerCubicMeter is the MeasurementUnitEnum member for
// Bq/m³, the unit the model carries for radon.
const concUnitBecquerelPerCubicMeter = uint8(radondef.MeasurementUnitBqm3)

// Each server forwards its source's notifier through concentrationServer.
var (
	_ contract.ChangeNotifier = (*COConcentrationServer)(nil)
	_ contract.ChangeNotifier = (*NO2ConcentrationServer)(nil)
	_ contract.ChangeNotifier = (*OzoneConcentrationServer)(nil)
	_ contract.ChangeNotifier = (*FormaldehydeConcentrationServer)(nil)
	_ contract.ChangeNotifier = (*PM1ConcentrationServer)(nil)
	_ contract.ChangeNotifier = (*TVOCConcentrationServer)(nil)
	_ contract.ChangeNotifier = (*RadonConcentrationServer)(nil)
)

// COConcentrationServer projects a [contract.FloatMeasurementSource] onto
// CarbonMonoxideConcentrationMeasurement (0x040C). Model and wire unit:
// ppm.
type COConcentrationServer struct{ concentrationServer }

// NewCOConcentration constructs a COConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewCOConcentration(cfg ConcentrationConfig) (*COConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &COConcentrationServer{}
	if err := s.bind(cfg.Source, codef.Definition(cfg.Version), concUnitPPM); err != nil {
		return nil, err
	}
	return s, nil
}

// NO2ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto NitrogenDioxideConcentrationMeasurement (0x0413). Model and wire
// unit: ppm.
type NO2ConcentrationServer struct{ concentrationServer }

// NewNO2Concentration constructs a NO2ConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewNO2Concentration(cfg ConcentrationConfig) (*NO2ConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &NO2ConcentrationServer{}
	if err := s.bind(cfg.Source, no2def.Definition(cfg.Version), concUnitPPM); err != nil {
		return nil, err
	}
	return s, nil
}

// OzoneConcentrationServer projects a [contract.FloatMeasurementSource]
// onto OzoneConcentrationMeasurement (0x0415). Model and wire unit: ppm.
type OzoneConcentrationServer struct{ concentrationServer }

// NewOzoneConcentration constructs an OzoneConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewOzoneConcentration(cfg ConcentrationConfig) (*OzoneConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &OzoneConcentrationServer{}
	if err := s.bind(cfg.Source, o3def.Definition(cfg.Version), concUnitPPM); err != nil {
		return nil, err
	}
	return s, nil
}

// FormaldehydeConcentrationServer projects a
// [contract.FloatMeasurementSource] onto
// FormaldehydeConcentrationMeasurement (0x042B). Model and wire unit: ppm.
type FormaldehydeConcentrationServer struct{ concentrationServer }

// NewFormaldehydeConcentration constructs a FormaldehydeConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewFormaldehydeConcentration(cfg ConcentrationConfig) (*FormaldehydeConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &FormaldehydeConcentrationServer{}
	if err := s.bind(cfg.Source, hchodef.Definition(cfg.Version), concUnitPPM); err != nil {
		return nil, err
	}
	return s, nil
}

// PM1ConcentrationServer projects a [contract.FloatMeasurementSource]
// onto Pm1ConcentrationMeasurement (0x042C). Model and wire unit: µg/m³,
// as PM2.5 and PM10.
type PM1ConcentrationServer struct{ concentrationServer }

// NewPM1Concentration constructs a PM1ConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewPM1Concentration(cfg ConcentrationConfig) (*PM1ConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &PM1ConcentrationServer{}
	if err := s.bind(cfg.Source, pm1def.Definition(cfg.Version), concUnitMicroGramPerCubicMeter); err != nil {
		return nil, err
	}
	return s, nil
}

// TVOCConcentrationServer projects a [contract.FloatMeasurementSource]
// onto TotalVolatileOrganicCompoundsConcentrationMeasurement (0x042E).
// Model and wire unit: ppm.
type TVOCConcentrationServer struct{ concentrationServer }

// NewTVOCConcentration constructs a TVOCConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewTVOCConcentration(cfg ConcentrationConfig) (*TVOCConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &TVOCConcentrationServer{}
	if err := s.bind(cfg.Source, tvocdef.Definition(cfg.Version), concUnitPPM); err != nil {
		return nil, err
	}
	return s, nil
}

// RadonConcentrationServer projects a [contract.FloatMeasurementSource]
// onto RadonConcentrationMeasurement (0x042F). Model and wire unit: Bq/m³.
type RadonConcentrationServer struct{ concentrationServer }

// NewRadonConcentration constructs a RadonConcentrationServer backed by
// cfg.Source; a selection the definition refuses is its error.
func NewRadonConcentration(cfg ConcentrationConfig) (*RadonConcentrationServer, error) {
	if err := versiondef.Check(cfg.Version, "measurement.ConcentrationConfig"); err != nil {
		return nil, err
	}
	s := &RadonConcentrationServer{}
	if err := s.bind(cfg.Source, radondef.Definition(cfg.Version), concUnitBecquerelPerCubicMeter); err != nil {
		return nil, err
	}
	return s, nil
}

// concentrationMaterializers installs the seven kinds the same way the
// CO2 / PM2.5 / PM10 kinds are installed: the concentration cluster plus
// the mandatory AirQuality cluster. None of the seven has a guideline in
// airQualityBands, so their AirQuality reads Unknown.
func concentrationMaterializers() {
	for class, build := range map[contract.MeasurementClass]func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error){
		contract.MeasurementCO: func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewCOConcentration(ConcentrationConfig{Version: p, Source: f}))
		},
		contract.MeasurementNO2: func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewNO2Concentration(ConcentrationConfig{Version: p, Source: f}))
		},
		contract.MeasurementOzone: func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewOzoneConcentration(ConcentrationConfig{Version: p, Source: f}))
		},
		contract.MeasurementFormaldehyde: func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewFormaldehydeConcentration(ConcentrationConfig{Version: p, Source: f}))
		},
		contract.MeasurementPM1: func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewPM1Concentration(ConcentrationConfig{Version: p, Source: f}))
		},
		contract.MeasurementTVOC: func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewTVOCConcentration(ConcentrationConfig{Version: p, Source: f}))
		},
		contract.MeasurementRadon: func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewRadonConcentration(ConcentrationConfig{Version: p, Source: f}))
		},
	} {
		setMaterializer(class, airQualityServers(class, build))
	}
}
