// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"reflect"
	"slices"

	electricalgridconditions "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"

	"thingfabric.dev/go-fabric/cluster/alarmbase"
	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/boolcfg"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/filter"
	"thingfabric.dev/go-fabric/cluster/spec"
	acfdef "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	bscdef "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	cpdef "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	dwadef "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	evsedef "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	hepadef "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	washerdef "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	rfadef "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"
	tadef "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	tuidef "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The appliance, sensor-configuration and energy servers of the
// self-held defaults ([selfHeldDefaults]): each runs on its own state, at
// the configuration the device type's selection names and empty host data
// (no alarm supported, no spin speed, no price) — the state matter.js's
// default servers start with — until the host sets it.

// alarmServer builds an AlarmBase derivation on the declared Delegate:
// Supported, Latch, Mask, State and a TemperatureAlarm's thresholds from
// the declaration's Initial, ModifyEnabledAlarms accepted where the
// selection mandates it. A TemperatureAlarm without the thresholds its
// features serve keeps the generated server.
func alarmServer(b defaultBuild) (contract.ClusterServer, error) {
	var in alarmInitial
	fillAlarmInitial(&in, b.cluster(), b.initial)
	commands, delegate := slices.Clone(b.opts.Commands), alarmDelegateOf(b.ports)
	var (
		srv *alarmbase.Server
		err error
	)
	switch b.def.ID {
	case dwadef.ClusterID:
		srv, err = alarmbase.NewDishwasherAlarm(alarmbase.DishwasherAlarmConfig{
			Version:  b.version,
			Features: dwadef.Feature(b.opts.Features), Supported: in.Supported, Latch: in.Latch, Mask: in.Mask, State: in.State,
			Commands: commands, Delegate: delegate,
		})
	case rfadef.ClusterID:
		srv, err = alarmbase.NewRefrigeratorAlarm(alarmbase.RefrigeratorAlarmConfig{Version: b.version, Supported: in.Supported, Mask: in.Mask, State: in.State})
	default:
		cfg := alarmbase.TemperatureAlarmConfig{
			Version:  b.version,
			Features: tadef.Feature(b.opts.Features), Supported: in.Supported, Latch: in.Latch, Mask: in.Mask, State: in.State,
			Commands: commands, Delegate: delegate,
		}
		for _, id := range []datatype.AttributeID{
			tadef.AttrCriticalOverTemperatureThreshold, tadef.AttrMajorOverTemperatureThreshold, tadef.AttrMinorOverTemperatureThreshold,
			tadef.AttrMinorUnderTemperatureThreshold, tadef.AttrMajorUnderTemperatureThreshold, tadef.AttrCriticalUnderTemperatureThreshold,
		} {
			if v, ok := b.initial[id].(int16); ok {
				if cfg.Thresholds == nil {
					cfg.Thresholds = map[datatype.AttributeID]int16{}
				}
				cfg.Thresholds[id] = v
				delete(b.initial, id)
			}
		}
		srv, err = alarmbase.NewTemperatureAlarm(cfg)
	}
	if errors.Is(err, alarmbase.ErrThresholds) || errors.Is(err, alarmbase.ErrAdjustableThresholds) {
		return nil, notServed(err)
	}
	return srv, err
}

// alarmInitial are the alarm bitmaps of an AlarmBase derivation's
// Initial (fillAlarmInitial).
type alarmInitial struct{ Supported, Latch, Mask, State uint32 }

// alarmDelegateOf is the Delegate an AlarmBase derivation's declaration
// carries, nil without one.
func alarmDelegateOf(ports any) alarmbase.Delegate {
	switch d := ports.(type) {
	case dwadef.Declare:
		if d.Delegate != nil {
			return alarmDelegate[dwadef.AlarmBitmap]{d.Delegate}
		}
	case rfadef.Declare:
		if d.Delegate != nil {
			return alarmDelegate[rfadef.AlarmBitmap]{d.Delegate}
		}
	case tadef.Declare:
		if d.Delegate != nil {
			return alarmDelegate[tadef.AlarmBitmap]{d.Delegate}
		}
	}
	return nil
}

// alarmPort is an AlarmBase derivation's declared Delegate, over the
// derivation's own generated AlarmBitmap B.
type alarmPort[B ~uint32] interface {
	ModifyEnabledAlarms(ctx context.Context, mask B) error
	ResetAlarms(ctx context.Context, alarms B) error
}

// alarmDelegate is an alarmPort as the [alarmbase.Delegate] the one engine
// asks for all three derivations.
type alarmDelegate[B ~uint32] struct{ p alarmPort[B] }

// ModifyEnabledAlarms implements [alarmbase.Delegate].
func (d alarmDelegate[B]) ModifyEnabledAlarms(ctx context.Context, mask uint32) error {
	return d.p.ModifyEnabledAlarms(ctx, B(mask))
}

// ResetAlarms implements [alarmbase.Delegate].
func (d alarmDelegate[B]) ResetAlarms(ctx context.Context, alarms uint32) error {
	return d.p.ResetAlarms(ctx, B(alarms))
}

// newBooleanStateConfigurationServer is the module's
// BooleanStateConfiguration server without a delegate ([boolcfg.New]),
// with the optional attributes the selection mandates.
func newBooleanStateConfigurationServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := boolcfg.Config{Version: b.version, Features: bscdef.Feature(b.opts.Features), Attributes: slices.Clone(b.opts.Attributes)}
	if d, ok := b.ports.(bscdef.Declare); ok && d.Delegate != nil {
		cfg.Delegate = d.Delegate
	}
	// The sensitivity levels and the alarms the sensor supports are its
	// configuration.
	fillBoolcfgConfig(&cfg, b.initial)
	srv, err := boolcfg.New(cfg)
	if errors.Is(err, boolcfg.ErrInvalidConfig) {
		return nil, notServed(err)
	}
	return srv, err
}

// filterServer builds a resource-monitoring server with the optional
// attributes the selection mandates, DegradationDirection and
// ReplacementProducts from the declaration's Initial, and the declared
// Resetter and LastChangedTimeWriter. ResetCondition needs the Resetter:
// a selection that mandates it without one keeps the generated server.
func filterServer(build func(filter.Config) (*filter.Server, error)) serverFactory {
	return func(b defaultBuild) (contract.ClusterServer, error) {
		resetter, writer := filterPortsOf(b.ports)
		reset := slices.Contains(b.opts.Commands, hepadef.CmdResetCondition)
		if reset && resetter == nil {
			return nil, notServed(filter.ErrNoResetter)
		}
		cfg := filter.Config{
			Version:  b.version,
			Features: hepadef.Feature(b.opts.Features), Attributes: slices.Clone(b.opts.Attributes), Commands: slices.Clone(b.opts.Commands),
			Resetter: resetter, LastChangedTimeWriter: writer,
			Clock: b.clock,
		}
		fillFilterConfig(&cfg, b.cluster(), b.initial)
		// ReplacementProductList is Config.ReplacementProducts.
		if v, ok := b.initial[hepadef.AttrReplacementProductList]; ok {
			if c, ok := spec.Convert(v, reflect.TypeFor[[]hepadef.ReplacementProductStruct]()); ok && c.IsValid() {
				cfg.ReplacementProducts, _ = c.Interface().([]hepadef.ReplacementProductStruct)
				delete(b.initial, hepadef.AttrReplacementProductList)
			}
		}
		return build(cfg)
	}
}

// filterPortsOf are the ports a resource-monitoring declaration carries.
func filterPortsOf(ports any) (filter.Resetter, filter.LastChangedTimeWriter) {
	var (
		r filter.Resetter
		w filter.LastChangedTimeWriter
	)
	switch d := ports.(type) {
	case hepadef.Declare:
		if d.Resetter != nil {
			r = d.Resetter
		}
		if d.LastChangedTimeWriter != nil {
			w = d.LastChangedTimeWriter
		}
	case acfdef.Declare:
		if d.Resetter != nil {
			r = d.Resetter
		}
		if d.LastChangedTimeWriter != nil {
			w = d.LastChangedTimeWriter
		}
	}
	return r, w
}

// newLaundryWasherControlsServer is the module's LaundryWasherControls
// server, its spin speeds and rinses from the declaration's Initial
// (SpinSpeeds, SpinSpeedCurrent, SupportedRinses, NumberOfRinses). The
// rinses a RINSE selection serves are host data (an empty list leaves no
// valid NumberOfRinses): without them that selection keeps the generated
// server.
func newLaundryWasherControlsServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := appliance.WasherConfig{Version: b.version, Features: washerdef.Feature(b.opts.Features)}
	fillApplianceWasherConfig(&cfg, b.initial)
	srv, err := appliance.NewLaundryWasherControls(cfg)
	if errors.Is(err, appliance.ErrLaundryValue) {
		return nil, notServed(err)
	}
	return srv, err
}

// newThermostatUIServer is the module's
// ThermostatUserInterfaceConfiguration server ([thermo.NewThermostatUserInterfaceConfiguration]):
// Celsius, no lockout, ScheduleProgrammingVisibility where the selection
// mandates it.
func newThermostatUIServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := thermo.ThermostatUIConfig{Version: b.version, Logger: b.logger}
	if d, ok := b.ports.(tuidef.Declare); ok && d.SettingStore != nil {
		cfg.Settings = d.SettingStore
		if b.key != "" {
			cfg.SettingKey = b.key + ".keypad_lockout"
		}
	}
	if slices.Contains(b.opts.Attributes, tuidef.AttrScheduleProgrammingVisibility) {
		v := tuidef.ScheduleProgrammingVisibilityScheduleProgrammingPermitted
		cfg.ScheduleProgrammingVisibility = &v
	}
	return thermo.NewThermostatUserInterfaceConfiguration(cfg)
}

// newCommodityPriceServer is the module's CommodityPrice server
// ([energy.NewCommodityPrice]), without a price until the host sets one.
func newCommodityPriceServer(b defaultBuild) (contract.ClusterServer, error) {
	return energy.NewCommodityPrice(energy.CommodityPriceConfig{
		Version:          b.version,
		Features:         cpdef.Feature(b.opts.Features),
		DetailedPrice:    slices.Contains(b.opts.Commands, cpdef.CmdGetDetailedPriceRequest),
		DetailedForecast: slices.Contains(b.opts.Commands, cpdef.CmdGetDetailedForecastRequest),
	})
}

// newGridConditionsServer is the module's ElectricalGridConditions server
// ([energy.NewElectricalGridConditions]).
func newGridConditionsServer(b defaultBuild) (contract.ClusterServer, error) {
	return energy.NewElectricalGridConditions(energy.GridConditionsConfig{
		Version:  b.version,
		Features: electricalgridconditions.Feature(b.opts.Features),
	})
}

// newEnergyEvseServer is the module's EnergyEvse state machine without a
// host ([energy.NewEnergyEvse]), on the device's clock, with the optional
// attributes and commands the selection mandates.
func newEnergyEvseServer(b defaultBuild) (contract.ClusterServer, error) {
	return energy.NewEnergyEvse(energy.EvseConfig{
		Version:                  b.version,
		Features:                 evsedef.Feature(b.opts.Features),
		UserMaximumChargeCurrent: slices.Contains(b.opts.Attributes, evsedef.AttrUserMaximumChargeCurrent),
		RandomizationDelayWindow: slices.Contains(b.opts.Attributes, evsedef.AttrRandomizationDelayWindow),
		ApproximateEvEfficiency:  slices.Contains(b.opts.Attributes, evsedef.AttrApproximateEvEfficiency),
		StartDiagnostics:         slices.Contains(b.opts.Commands, evsedef.CmdStartDiagnostics),
		Clock:                    b.clock,
	})
}

// newCommodityMeteringServer is the module's CommodityMetering server
// ([energy.NewCommodityMetering]), every attribute null until the host
// sets it.
func newCommodityMeteringServer(b defaultBuild) (contract.ClusterServer, error) {
	return energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: b.version})
}
