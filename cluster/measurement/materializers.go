// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package measurement

// This file holds the built-in materialisers of the measurement classes.
// They live here, unexported, rather than in package contract because
// the dependency runs one way: contract declares the classes and keeps
// the host kinds' registry, this package owns the constructors that turn
// a source into cluster servers, and contract must not learn about them.
// A host cannot replace a built-in projection; it registers a kind of
// its own.
//
// Each entry below is the arm the FromMeasurementClass switch used to
// carry, moved verbatim so a built-in class materialises exactly what it
// always did. Three classes get no entry at all, and
// [FromMeasurementClass] then returns nothing for them, which the
// assembler renders as "mount nothing":
//
//   - MeasurementNone has no Matter projection by design.
//   - MeasurementPower / MeasurementEnergy are per-parameter classes
//     that the host folds into one ElectricalGroup and dispatches as
//     MeasurementElectrical; neither builds an endpoint of its own.
//
// Two of the entries need the endpoint id, which they take from the
// [contract.MeasurementContext] the assembler passes in: MomentarySwitch
// at construction and Battery straight after it. They are registered
// here like every other built-in precisely so that nothing about their
// shape is library-only — a host kind reaches the same context through
// the same seam.

import (
	"fmt"

	"thingfabric.dev/go-fabric/cluster/sensing"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	switchcluster "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/schema"

	switchserver "thingfabric.dev/go-fabric/cluster/switch"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

func init() {
	setMaterializer(contract.MeasurementTemperature, floatServer(
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewTemperature(TemperatureConfig{Version: p, Source: f}))
		},
	))
	setMaterializer(contract.MeasurementHumidity, floatServer(
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewHumidity(HumidityConfig{Version: p, Source: f}))
		},
	))
	setMaterializer(contract.MeasurementIlluminance, floatServer(
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewIlluminance(IlluminanceConfig{Version: p, Source: f}))
		},
	))
	setMaterializer(contract.MeasurementPressure, floatServer(
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewPressure(PressureConfig{Version: p, Source: f}))
		},
	))
	setMaterializer(contract.MeasurementFlow, floatServer(
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewFlow(FlowConfig{Version: p, Source: f}))
		},
	))

	// The air-quality classes return two servers: the concentration
	// cluster plus [AirQualityServer], which the AirQualitySensor device
	// type mandates while listing every concentration cluster as
	// optional. The class is closed over because AirQualityServer derives
	// its rating thresholds from which pollutant it reports on.
	setMaterializer(contract.MeasurementCO2, airQualityServers(
		contract.MeasurementCO2,
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewCO2Concentration(ConcentrationConfig{Version: p, Source: f}))
		},
	))
	setMaterializer(contract.MeasurementPM25, airQualityServers(
		contract.MeasurementPM25,
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewPM25Concentration(ConcentrationConfig{Version: p, Source: f}))
		},
	))
	setMaterializer(contract.MeasurementPM10, airQualityServers(
		contract.MeasurementPM10,
		func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error) {
			return served(NewPM10Concentration(ConcentrationConfig{Version: p, Source: f}))
		},
	))
	concentrationMaterializers() // the seven further concentration kinds (concentration.go)

	// The boolean classes materialise the one server of their cluster,
	// which holds the attribute and emits its event on a change of it: the
	// source's readings are stored into it
	// ([HeldBooleanStateConfig].Source, [sensing.OccupancyConfig].Source),
	// and the endpoint keeps the instance.
	booleanState := boolServer(func(p *schema.VersionProfile, b contract.BoolMeasurementSource) (contract.ClusterServer, error) {
		return served(sourcedBooleanState(p, b))
	})
	setMaterializer(contract.MeasurementContact, booleanState)
	setMaterializer(contract.MeasurementLeak, booleanState)
	setMaterializer(contract.MeasurementOccupancy, boolServer(func(p *schema.VersionProfile, b contract.BoolMeasurementSource) (contract.ClusterServer, error) {
		return served(sourcedOccupancy(p, b))
	}))

	setMaterializer(contract.MeasurementBattery, powerSourceServers)
	setMaterializer(contract.MeasurementElectrical, electricalSensorServers)
	setMaterializer(contract.MeasurementMomentarySwitch, genericSwitchServers)
	setMaterializer(contract.MeasurementSoilMoisture, soilServer) // soil.go
}

// version is the profile of the Matter version mc names. It panics for one
// the module does not serve, the empty one among them: a materialiser was
// called without the version of its node, a wiring fault.
func version(mc contract.MeasurementContext) *schema.VersionProfile {
	p, ok := schema.VersionProfileOf(mc.Version)
	if !ok {
		panic(fmt.Sprintf("measurement: a measurement of endpoint %d is materialised for Matter version %q, which is not served: contract.MeasurementContext.Version is the version of the node", mc.EndpointID, mc.Version))
	}
	return p
}

// floatServer adapts a single-server constructor over
// [contract.FloatMeasurementSource] to a materialiser. A src of another
// shape yields no cluster: the class says what the reading means, the
// interface says whether it can be read at all, and only both together
// make an endpoint honest.
func floatServer(build func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error)) contract.MeasurementMaterializer {
	return func(src any, mc contract.MeasurementContext) []contract.ClusterServer {
		f, ok := src.(contract.FloatMeasurementSource)
		if !ok {
			return nil
		}
		srv, err := build(version(mc), f)
		if err != nil {
			return nil
		}
		return []contract.ClusterServer{srv}
	}
}

// served is a constructor's server as a [contract.ClusterServer]: a
// refused configuration is no server, never a typed nil.
func served[T contract.ClusterServer](srv T, err error) (contract.ClusterServer, error) {
	if err != nil {
		return nil, err
	}
	return srv, nil
}

// boolServer is floatServer's counterpart for the boolean classes.
func boolServer(build func(p *schema.VersionProfile, b contract.BoolMeasurementSource) (contract.ClusterServer, error)) contract.MeasurementMaterializer {
	return func(src any, mc contract.MeasurementContext) []contract.ClusterServer {
		b, ok := src.(contract.BoolMeasurementSource)
		if !ok {
			return nil
		}
		srv, err := build(version(mc), b)
		if err != nil {
			return nil
		}
		return []contract.ClusterServer{srv}
	}
}

// sourcedBooleanState is the BooleanState server of the Contact and Leak
// classes: the held server with ChangeEvent — the feature matter.js
// BooleanStateServer enables by default — whose StateValue follows b.
func sourcedBooleanState(p *schema.VersionProfile, b contract.BoolMeasurementSource) (*HeldBooleanState, error) {
	return NewHeldBooleanState(HeldBooleanStateConfig{Version: p, Features: bsdef.FeatureChangeEvent, Source: b})
}

// sourcedOccupancy is the OccupancySensing server of the Occupancy class:
// cluster/sensing's server, with the features of the selection b states
// ([OccupancyFeatures]), whose Occupancy follows b. HoldTime is not
// served.
func sourcedOccupancy(p *schema.VersionProfile, b contract.BoolMeasurementSource) (*sensing.Occupancy, error) {
	var sel contract.OccupancySelection
	if ss, ok := b.(contract.OccupancySelectionSource); ok {
		sel = ss.MatterOccupancySelection()
	}
	return sensing.NewOccupancy(sensing.OccupancyConfig{Version: p, Features: occdef.Feature(OccupancyFeatures(sel)), Source: b})
}

// airQualityServers pairs the mandatory AirQualityServer with a
// concentration cluster, AirQuality first: the ServerList the assembler
// derives preserves the order, and the AirQuality cluster is the one the
// device type requires (the comment named the reverse).
func airQualityServers(class contract.MeasurementClass, build func(p *schema.VersionProfile, f contract.FloatMeasurementSource) (contract.ClusterServer, error)) contract.MeasurementMaterializer {
	return func(src any, mc contract.MeasurementContext) []contract.ClusterServer {
		f, ok := src.(contract.FloatMeasurementSource)
		if !ok {
			return nil
		}
		aq, err := NewAirQuality(AirQualityConfig{Version: version(mc), Class: class, Source: f})
		if err != nil {
			return nil
		}
		conc, err := build(version(mc), f)
		if err != nil {
			return nil
		}
		return []contract.ClusterServer{aq, conc}
	}
}

// powerSourceServers materialises PowerSource (0x002F). A battery has no
// endpoint of its own — it rides on the endpoint of the device it
// powers, and mc.EndpointID names that endpoint. EndpointList (Matter
// §11.7.7.32) must report it, so the id is stamped here, immediately
// after construction: the assembler rebuilds these servers on every
// dispatch, so a stamp applied further out would not survive.
//
// Two source shapes project onto PowerSource: a low-battery bool
// (BatChargeLevel) or a derived battery-percentage float (e.g. an
// operating-voltage-level sensor — BatPercentRemaining). Checked in this
// order because both interfaces are structurally possible on a source
// that also implements other measurement surfaces; a bool source is the
// more specific and more common signal. A source whose
// [contract.PowerSourceSelection] is Wired is a mains-powered device's: the
// Wired server, whatever reading it carries.
func powerSourceServers(src any, mc contract.MeasurementContext) []contract.ClusterServer {
	var sel contract.PowerSourceSelection
	if ss, ok := src.(contract.PowerSourceSelectionSource); ok {
		sel = ss.MatterPowerSourceSelection()
	}
	var supply PowerSupply
	switch s := src.(type) {
	case contract.BoolMeasurementSource:
		supply = BatteryChargeLevel{Source: s}
	case contract.FloatMeasurementSource:
		supply = BatteryPercentRemaining{Source: s}
	}
	if sel.Wired {
		supply = WiredSupply{Current: sel.WiredCurrent}
	}
	ps, err := NewPowerSource(PowerSourceConfig{Version: version(mc), Supply: supply, Replaceability: sel.BatteryReplaceability})
	if err != nil {
		return nil
	}
	ps.SetEndpoint(mc.EndpointID)
	return []contract.ClusterServer{ps}
}

// genericSwitchServers materialises Switch (0x003B) for a momentary
// press source: the cluster/switch server, with the behaviour of
// matter.js SwitchServer.ts. Unlike every other built-in it needs mc.EndpointID at
// construction rather than after it: the server emits events, and a Matter
// event carries the endpoint as its routing key, so the cluster must know
// the endpoint before it can report its first press.
//
// The source shape is cluster/wire's, not one of the value-reading
// interfaces the other built-ins assert, because this cluster is
// event-driven rather than attribute-driven: the source states what the
// switch can tell (positions, long press, multi press, action switch), and
// the readings arrive as positions (the source's WireMatterSwitchPositions)
// or as narrated gestures (WireMatterSwitchHandler), both wired by the
// bridge at assembly.
func genericSwitchServers(src any, mc contract.MeasurementContext) []contract.ClusterServer {
	s, ok := src.(switchserver.GenericSwitchSource)
	if !ok {
		return nil
	}
	srv, err := switchserver.New(switchConfig(version(mc), mc.EndpointID, s))
	if err != nil {
		// switchConfig only builds selections inside the model.
		return nil
	}
	return []contract.ClusterServer{srv}
}

// switchConfig is the server configuration a source states. MS always; AS
// when the source is an action switch, MSR otherwise (the two exclude each
// other: MSR is "[MS & !AS]"); MSL when it tells a long press from a short
// one; MSM when it counts presses (MultiPressMax 2 or more), and always
// with AS, which makes it mandatory ("AS, [MS & MSR]", matter.js
// switch.element.ts). Two positions at the least ("min 2"); the start
// position is the source's live one, when it has one in range.
func switchConfig(p *schema.VersionProfile, endpoint datatype.EndpointNumber, s switchserver.GenericSwitchSource) switchserver.Config {
	features := switchcluster.FeatureMomentarySwitch
	action := false
	if a, ok := s.(switchserver.GenericSwitchActionSource); ok && a.MatterSwitchActionSwitch() {
		action = true
		features |= switchcluster.FeatureActionSwitch
	} else {
		features |= switchcluster.FeatureMomentarySwitchRelease
	}
	if s.MatterSwitchSupportsLongPress() {
		features |= switchcluster.FeatureMomentarySwitchLongPress
	}
	var multiPressMax uint8
	if m, ok := s.(switchserver.GenericSwitchMultiPressSource); ok && m.MatterSwitchMultiPressMax() >= 2 {
		multiPressMax = m.MatterSwitchMultiPressMax()
	}
	if multiPressMax >= 2 || action {
		features |= switchcluster.FeatureMomentarySwitchMultiPress
	}
	n := max(s.MatterSwitchPositions(), 2)
	cfg := switchserver.Config{Version: p, Features: features, Endpoint: endpoint, NumberOfPositions: n, MultiPressMax: multiPressMax}
	if p, ok := s.(switchserver.GenericSwitchPositionSource); ok && p.MatterSwitchCurrentPosition() < n {
		cfg.CurrentPosition = p.MatterSwitchCurrentPosition()
	}
	return cfg
}

// electricalSensorServers materialises the ElectricalSensor endpoint's
// full surface. PowerTopology is mandatory for the device type, so it
// ships whether or not the device has anything topological to say;
// ElectricalEnergyMeasurement joins only when the channel actually
// reports a counter, since conformance O.a+ requires at least one of the
// two measurement clusters, not both.
func electricalSensorServers(src any, mc contract.MeasurementContext) []contract.ClusterServer {
	r, ok := src.(ElectricalReadingsSource)
	if !ok {
		return nil
	}
	power, err := NewElectricalPower(ElectricalPowerConfig{Version: version(mc), Source: r, Readings: r})
	if err != nil {
		return nil
	}
	topology, err := NewPowerTopology(PowerTopologyConfig{Version: version(mc)})
	if err != nil {
		return nil
	}
	servers := []contract.ClusterServer{power, topology}
	if r.HasEnergy() {
		energy, err := NewElectricalEnergy(ElectricalEnergyConfig{Version: version(mc), Source: energyOf{r}})
		if err != nil {
			return nil
		}
		servers = append(servers, energy)
	}
	return servers
}

// builtinMaterializers are the built-in classes' materialisers, filled by
// this package's init; read-only afterwards.
var builtinMaterializers = map[contract.MeasurementClass]contract.MeasurementMaterializer{}

// setMaterializer installs one built-in class's materialiser; a nil one
// and a class a host registered are wiring mistakes of this package.
func setMaterializer(class contract.MeasurementClass, m contract.MeasurementMaterializer) {
	if m == nil {
		panic(fmt.Sprintf("measurement: nil materializer for class %d", class))
	}
	if kind, ok := contract.MeasurementKindFor(class); !ok || kind.Materialize != nil {
		panic(fmt.Sprintf("measurement: class %d is not a built-in", class))
	}
	builtinMaterializers[class] = m
}
