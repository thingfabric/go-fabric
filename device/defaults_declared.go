// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/modeselect"
	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	ccldef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cddef "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	ctdef "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	epdef "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	ldcdef "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	mwocdef "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	mwomdef "thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	sadef "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	whmgdef "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The kit's servers of the appliance, closure, energy, pump and valve
// clusters on the ports their declarations carry: a cluster whose server needs a
// port keeps the generated server without one; one that needs none (the dryer's
// controls, the tariff, the energy preference, MicrowaveOvenMode) is the kit's
// once the declaration's Initial holds what it needs. Each takes its
// configuration — the attributes its Config names — from the declaration's
// Initial ([take], configfill_gen.go); a server whose state is its port's (the
// pump, the valve, ModeSelect, SmokeCoAlarm) takes no initial value beyond it.

// declaredDefaults are the servers over a declared host port or value ([selfHeldDefaults]).
var declaredDefaults = map[datatype.ClusterID]serverFactory{
	pumpdef.ClusterID:  newPumpServer,
	valvedef.ClusterID: newValveServer,
	msdef.ClusterID:    newModeSelectServer,
	sadef.ClusterID:    newServiceAreaServer,
	ccldef.ClusterID:   newClosureControlServer,
	cddef.ClusterID:    newClosureDimensionServer,
	tcdef.ClusterID:    newTemperatureControlServer,
	mwocdef.ClusterID:  newMicrowaveControlServer,
	mwomdef.ClusterID:  newMicrowaveModeServer,
	whmgdef.ClusterID:  newWaterHeaterServer,
	demdef.ClusterID:   newDeviceEnergyManagementServer,
	ldcdef.ClusterID:   newDryerControlsServer,
	smokedef.ClusterID: newSmokeCoAlarmServer,
	ctdef.ClusterID:    newCommodityTariffServer,
	epdef.ClusterID:    newEnergyPreferenceServer,
	bsdef.ClusterID:    newBooleanStateServer,
}

// tariffSyncInterval is the kit's CommodityTariff time sync: chip's
// energy-gateway app polls every 30 s
// (commodity-tariff/include/CommodityTariffInstance.h:27
// kTimerPollIntervalInSec).
const tariffSyncInterval = 30 * time.Second

// take sets *dst from initial's value of id — converted to dst's type
// ([spec.Convert]) — and removes the attribute from initial; an absent id,
// and a value dst cannot hold, leave both alone. The generated fill
// functions (configfill_gen.go, script/devicegen's configs table) call it
// for each configuration field a default server takes from its
// declaration's Initial.
func take[T any](initial map[datatype.AttributeID]any, id datatype.AttributeID, dst *T) {
	v, ok := initial[id]
	if !ok {
		return
	}
	if c, ok := spec.Convert(v, reflect.TypeFor[T]()); ok && c.IsValid() {
		reflect.ValueOf(dst).Elem().Set(c)
		delete(initial, id)
	}
}

// hostState drops the initial values of a server whose state is its
// port's: the port reports them.
func hostState(initial map[datatype.AttributeID]any) { clear(initial) }

// newPumpServer is the module's PumpConfigurationAndControl server
// ([pump.New]) on the declared StateSource, with the limits from the
// declaration's Initial and the optional attributes and events of the
// selection.
func newPumpServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(pumpdef.Declare)
	if d.StateSource == nil {
		return nil, notServed(fmt.Errorf("pump: %w", errNoPort))
	}
	cfg := pump.Config{
		Version: b.version,
		Source:  d.StateSource, Features: pumpdef.Feature(b.opts.Features), Attributes: slices.Clone(b.opts.Attributes),
		Events: slices.Clone(b.opts.Events), Logger: b.logger,
	}
	// A limit the declaration's Initial sets is in the selection whether
	// its own feature mandates it or AUTO offers it ("SPD, [AUTO]"); the
	// server counts it toward AUTO's group only under AUTO.
	fillPumpLimits(&cfg.Limits, b.initial)
	hostState(b.initial)
	return pump.New(cfg)
}

// newValveServer is the module's ValveConfigurationAndControl server
// ([valve.New]) on the declared StateSource, with the selection's Level
// and TimeSync features and optional attributes, LevelStep from the
// declaration's Initial. With TimeSync the server reads the node's Matter
// time, the root TimeSynchronization's UTC, which the node hands it as the
// device joins the topology (valve.Server.AttachMatterTime).
func newValveServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(valvedef.Declare)
	if d.StateSource == nil {
		return nil, notServed(fmt.Errorf("valve: %w", errNoPort))
	}
	cfg := valve.Config{
		Version: b.version,
		Source:  d.StateSource, Events: slices.Clone(b.opts.Events),
		Features: valvedef.Feature(b.opts.Features), Attributes: slices.Clone(b.opts.Attributes),
		Logger: b.logger,
	}
	fillValveConfig(&cfg, b.initial)
	hostState(b.initial)
	srv, err := valve.New(cfg)
	if errors.Is(err, valve.ErrSelection) {
		return nil, notServed(err)
	}
	return srv, err
}

// newModeSelectServer is the module's ModeSelect server
// ([modeselect.New]) on the declared ModeSource.
func newModeSelectServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(msdef.Declare)
	if d.ModeSource == nil {
		return nil, notServed(fmt.Errorf("modeselect: %w", errNoPort))
	}
	hostState(b.initial)
	return modeselect.New(modeselect.Config{Version: b.version, Source: d.ModeSource})
}

// newServiceAreaServer is the module's ServiceArea server
// ([servicearea.New]) on the declared Selector (and Skipper), with the
// areas, maps, selection and progress from the declaration's Initial.
func newServiceAreaServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(sadef.Declare)
	if d.Selector == nil {
		return nil, notServed(fmt.Errorf("servicearea: %w", errNoPort))
	}
	cfg := servicearea.Config{
		Version:  b.version,
		Features: sadef.Feature(b.opts.Features), Selector: d.Selector, Skipper: d.Skipper,
		CurrentArea:      slices.Contains(b.opts.Attributes, sadef.AttrCurrentArea),
		EstimatedEndTime: slices.Contains(b.opts.Attributes, sadef.AttrEstimatedEndTime),
		Clock:            b.clock,
	}
	if v, ok := b.initial[sadef.AttrCurrentArea]; ok {
		delete(b.initial, sadef.AttrCurrentArea)
		if id, ok := v.(uint32); ok {
			cfg.InitialCurrentArea = &id
		}
	}
	fillServiceareaConfig(&cfg, b.initial)
	return servicearea.New(cfg)
}

// newClosureControlServer is the module's ClosureControl server
// ([closure.NewControl]) on the declared Mover.
func newClosureControlServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(ccldef.Declare)
	if d.Mover == nil {
		return nil, notServed(fmt.Errorf("closurecontrol: %w", errNoPort))
	}
	srv, err := closure.NewControl(closure.ControlConfig{Version: b.version, Features: ccldef.Feature(b.opts.Features), Mover: d.Mover})
	if errors.Is(err, closure.ErrFeatures) {
		return nil, notServed(err)
	}
	return srv, err
}

// newClosureDimensionServer is the module's ClosureDimension server
// ([closure.NewDimension]) on the declared DimensionHandler, its
// configuration and initial states from the declaration's Initial.
func newClosureDimensionServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(cddef.Declare)
	if d.DimensionHandler == nil {
		return nil, notServed(fmt.Errorf("closuredimension: %w", errNoPort))
	}
	cfg := closure.DimensionConfig{
		Version:  b.version,
		Features: cddef.Feature(b.opts.Features), Handler: d.DimensionHandler,
		Clock: b.clock,
	}
	fillClosureDimensionConfig(&cfg, b.initial)
	return closure.NewDimension(cfg)
}

// newTemperatureControlServer is the module's TemperatureControl server
// ([thermo.NewTemperatureControl]) on the declared TemperatureSetter, its
// limits, levels and initial setpoint from the declaration's Initial.
func newTemperatureControlServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(tcdef.Declare)
	if d.TemperatureSetter == nil {
		return nil, notServed(fmt.Errorf("temperaturecontrol: %w", errNoPort))
	}
	cfg := thermo.TemperatureControlConfig{
		Version:  b.version,
		Features: tcdef.Feature(b.opts.Features), Setter: d.TemperatureSetter,
	}
	fillThermoTemperatureControlConfig(&cfg, b.initial)
	return thermo.NewTemperatureControl(cfg)
}

// newMicrowaveControlServer is the module's MicrowaveOvenControl server
// ([appliance.NewMicrowaveOvenControl]) on the declared Oven, its cook
// time and power configuration from the declaration's Initial.
func newMicrowaveControlServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(mwocdef.Declare)
	if d.Oven == nil {
		return nil, notServed(fmt.Errorf("microwaveovencontrol: %w", errNoPort))
	}
	cfg := appliance.MicrowaveConfig{
		Version:  b.version,
		Features: mwocdef.Feature(b.opts.Features), Oven: d.Oven,
		Commands: slices.Clone(b.opts.Commands),
	}
	fillApplianceMicrowaveConfig(&cfg, b.initial)
	return appliance.NewMicrowaveOvenControl(cfg)
}

// newMicrowaveModeServer is the module's MicrowaveOvenMode server
// ([modebase.NewMicrowaveOvenMode]): no ChangeToMode, the modes from the
// declaration's Initial; without them the cluster keeps the generated
// server.
func newMicrowaveModeServer(b defaultBuild) (contract.ClusterServer, error) {
	v, ok := b.initial[modeAttrSupportedModes]
	if !ok {
		return nil, notServed(errors.New("device: microwaveovenmode: the declaration's Initial carries no SupportedModes"))
	}
	delete(b.initial, modeAttrSupportedModes)
	cfg := modebase.Config{Version: b.version, SupportedModes: modeOptionsOf(v), Features: modebase.Feature(b.opts.Features), Logger: b.logger}
	if m, ok := consume8(b.initial, modeAttrCurrentMode); ok {
		cfg.CurrentMode = m
	}
	return modebase.NewMicrowaveOvenMode(cfg)
}

// newWaterHeaterServer is the module's WaterHeaterManagement server
// ([energy.NewWaterHeaterManagement]) on the declared Booster, HeaterTypes
// from the declaration's Initial.
func newWaterHeaterServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(whmgdef.Declare)
	if d.Booster == nil {
		return nil, notServed(fmt.Errorf("waterheatermanagement: %w", errNoPort))
	}
	cfg := energy.WaterHeaterConfig{Version: b.version, Features: whmgdef.Feature(b.opts.Features), Booster: d.Booster}
	fillEnergyWaterHeaterConfig(&cfg, b.initial)
	return energy.NewWaterHeaterManagement(cfg)
}

// newDeviceEnergyManagementServer is the module's DeviceEnergyManagement
// server ([energy.NewDeviceEnergyManagement]) on the declared DemManager,
// the ESA's description from the declaration's Initial.
func newDeviceEnergyManagementServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(demdef.Declare)
	if d.DemManager == nil {
		return nil, notServed(fmt.Errorf("deviceenergymanagement: %w", errNoPort))
	}
	cfg := energy.DeviceEnergyConfig{
		Version:  b.version,
		Features: demdef.Feature(b.opts.Features), Manager: d.DemManager, Clock: b.clock,
	}
	fillEnergyDeviceEnergyConfig(&cfg, b.initial)
	return energy.NewDeviceEnergyManagement(cfg)
}

// newDryerControlsServer is the module's LaundryDryerControls server
// ([appliance.NewLaundryDryerControls]), its dryness levels from the
// declaration's Initial; without them the cluster keeps the generated
// server.
func newDryerControlsServer(b defaultBuild) (contract.ClusterServer, error) {
	if _, ok := b.initial[ldcdef.AttrSupportedDrynessLevels]; !ok {
		return nil, notServed(errors.New("device: laundrydryercontrols: the declaration's Initial carries no SupportedDrynessLevels"))
	}
	cfg := appliance.DryerConfig{Version: b.version}
	fillApplianceDryerConfig(&cfg, b.initial)
	return appliance.NewLaundryDryerControls(cfg)
}

// newSmokeCoAlarmServer is the module's SmokeCoAlarm server
// ([alarm.New]) on the declared StateSource, with the optional
// attributes of the selection.
func newSmokeCoAlarmServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(smokedef.Declare)
	if d.StateSource == nil {
		return nil, notServed(fmt.Errorf("smokecoalarm: %w", errNoPort))
	}
	hostState(b.initial)
	return alarm.New(alarm.Config{
		Version: b.version,
		Source:  d.StateSource, Features: smokedef.Feature(b.opts.Features), Attributes: slices.Clone(b.opts.Attributes),
		Logger: b.logger,
	})
}

// newCommodityTariffServer is the module's CommodityTariff server
// ([energy.NewCommodityTariff]) on the device's clock, syncing itself
// every [tariffSyncInterval]; the host sets the tariff through the typed
// Set. A declared TimeSource is the server's time, inside a node ahead of
// the node's Matter time (issue 491).
func newCommodityTariffServer(b defaultBuild) (contract.ClusterServer, error) {
	clk := b.clock
	d, _ := b.ports.(ctdef.Declare)
	if d.TimeSource != nil {
		clk = sourceClock{Clock: b.clock, now: d.TimeSource.Now}
	}
	srv, err := energy.NewCommodityTariff(energy.CommodityTariffConfig{
		Version:  b.version,
		Features: ctdef.Feature(b.opts.Features), Clock: clk, ClockDeclared: d.TimeSource != nil,
		SyncInterval: tariffSyncInterval,
	})
	if err != nil {
		return nil, notServed(err)
	}
	if n, ok := d.TimeSource.(contract.ChangeNotifier); ok && b.bind != nil {
		// Not for a refused or a removed device.
		logger := b.logger
		b.bind(func() func() {
			return n.OnMatterValueChanged(func(ctx context.Context) {
				if err := srv.SyncTime(ctx); err != nil && logger != nil {
					logger.Warn("device.tariff.sync", slog.Any("err", err))
				}
			})
		})
	}
	return srv, nil
}

// sourceClock is a clock whose Now is a declared TimeSource's; its timers
// run on the device's clock.
type sourceClock struct {
	clock.Clock
	now func() time.Time
}

// Now implements [clock.Clock].
func (c sourceClock) Now() time.Time { return c.now() }

// newBooleanStateServer is the module's BooleanState server that holds
// StateValue ([measurement.NewHeldBooleanState]) — matter.js's
// BooleanStateServer, which emits StateChange on every change with the
// ChangeEvent feature; the host sets StateValue through the typed Set.
func newBooleanStateServer(b defaultBuild) (contract.ClusterServer, error) {
	return measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{
		Version:  b.version,
		Features: bsdef.Feature(b.opts.Features),
	})
}

// newEnergyPreferenceServer is the module's EnergyPreference server
// ([energy.NewEnergyPreference]), its lists and indexes from the
// declaration's Initial; a selection whose lists it lacks keeps the
// generated server.
func newEnergyPreferenceServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := energy.PreferenceConfig{Version: b.version, Features: epdef.Feature(b.opts.Features)}
	fillEnergyPreferenceConfig(&cfg, b.initial)
	srv, err := energy.NewEnergyPreference(cfg)
	if err != nil {
		return nil, notServed(err)
	}
	return srv, nil
}
