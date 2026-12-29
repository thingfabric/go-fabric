// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/filter"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/lock"
	acfdef "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	bscdef "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	dwadef "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	doorlockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	hepadef "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	washerdef "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	rfadef "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"
	tadef "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tuidef "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// The host ports of the cases below are interfaces the servers keep and do
// not call while they are built; a nil interface embedded stands for each.
type (
	portColorTemperature struct{ ccdef.ColorTemperatureWriter }
	portColor            struct{ ccdef.ColorWriter }
	portMover            struct{ wcdef.Mover }
	portSink             struct{ thermostatdef.Sink }
	portPresets          struct{ thermostatdef.PresetStore }
	portResetter         struct{ hepadef.Resetter }
	portTimeWriter       struct{ hepadef.LastChangedTimeWriter }
	portAcfResetter      struct{ acfdef.Resetter }
	portAcfTimeWriter    struct{ acfdef.LastChangedTimeWriter }
	portAlarmDelegate    struct{ dwadef.Delegate }
	portFridgeDelegate   struct{ rfadef.Delegate }
	portTempDelegate     struct{ tadef.Delegate }
	portBoolDelegate     struct{ bscdef.Delegate }
	portLockState        struct{ doorlockdef.StateSource }
)

// portSettings is a setting store that keeps its values.
type portSettings map[string]string

func (p portSettings) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	value, ok = p[key.Name()]
	return value, ok, nil
}

func (p portSettings) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	p[key.Name()] = value
	return nil
}

// CreateSetting writes value unless the key holds one.
func (p portSettings) CreateSetting(_ context.Context, key store.SettingKey, value string) (stored string, created bool, err error) {
	if v, ok := p[key.Name()]; ok {
		return v, false, nil
	}
	p[key.Name()] = value
	return value, true, nil
}

// portAuth is a credential store that keeps nothing.
type portAuth struct{ portSettings }

func (portAuth) LoadDoorLockAuth(context.Context, string) (store.DoorLockAuth, bool, error) {
	return store.DoorLockAuth{}, false, nil
}

func (portAuth) SaveDoorLockAuth(context.Context, string, store.DoorLockAuth) error { return nil }

// TestColorControlDefaultTakesTheDeclaration: a declared colour-temperature
// writer and colour writer reach the server, and an unknown feature bit is
// the generated server's.
func TestColorControlDefaultTakesTheDeclaration(t *testing.T) {
	t.Parallel()

	b := defaultBuild{
		version: versiontest.Profile(),
		def:     ccdef.Definition(versiontest.Profile()), opts: specserver.Selection{Features: uint32(ccdef.FeatureColorTemperature | ccdef.FeatureXy)},
		sibling: noSiblings, initial: map[datatype.AttributeID]any{},
		ports: ccdef.Declare{ColorTemperatureWriter: portColorTemperature{}, ColorWriter: portColor{}},
	}
	srv, err := selfHeldDefaults[ccdef.ClusterID](b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.(*light.ColorControlServer); !ok {
		t.Errorf("ColorControl is %T, want the module's server", srv)
	}
	b.opts.Features = 1 << 9
	if _, err := selfHeldDefaults[ccdef.ClusterID](b); !errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("an unknown feature bit: %v, want ErrSelectionNotServed", err)
	}
}

// TestColorConfigFromTheInitialState: the physical range, the coupling
// floor, the colour and the mode the declaration's Initial states are the
// server's configuration.
func TestColorConfigFromTheInitialState(t *testing.T) {
	t.Parallel()

	initial := map[datatype.AttributeID]any{
		ccdef.AttrColorTempPhysicalMinMireds:       uint16(100),
		ccdef.AttrColorTempPhysicalMaxMireds:       uint16(400),
		ccdef.AttrColorTemperatureMireds:           uint16(250),
		ccdef.AttrCoupleColorTempToLevelMinMireds:  uint16(120),
		ccdef.AttrCurrentX:                         uint16(300),
		ccdef.AttrCurrentY:                         uint16(310),
		ccdef.AttrEnhancedCurrentHue:               uint16(1000),
		ccdef.AttrCurrentHue:                       uint8(10),
		ccdef.AttrCurrentSaturation:                uint8(20),
		ccdef.AttrColorMode:                        uint8(light.ColorModeColorTemperature),
		0xFFFF:                                     uint8(1), // not a colour attribute: left alone
		ccdef.AttrRemainingTime:                    uint16(5),
		ccdef.AttrColorTempPhysicalMinMireds + 100: uint16(1),
	}
	var cfg light.Config
	colorConfigFrom(&cfg, initial)
	if cfg.MinMireds != 100 || cfg.MaxMireds != 400 || cfg.InitialMireds != 250 || cfg.CoupleColorTempToLevelMinMireds != 120 ||
		cfg.InitialX != 300 || cfg.InitialY != 310 || cfg.InitialEnhancedHue != 1000 || cfg.InitialHue != 10 || cfg.InitialSaturation != 20 {
		t.Errorf("configuration %+v", cfg)
	}
	if cfg.InitialColorMode == nil || *cfg.InitialColorMode != light.ColorModeColorTemperature {
		t.Errorf("InitialColorMode %v", cfg.InitialColorMode)
	}
	if _, ok := initial[ccdef.AttrCurrentX]; ok {
		t.Error("a consumed attribute is still in Initial")
	}
	if _, ok := initial[ccdef.AttrRemainingTime]; !ok {
		t.Error("an attribute that is no configuration was consumed")
	}

	// The enhanced mode wins over ColorMode; a value beyond the width is
	// left alone.
	both := map[datatype.AttributeID]any{
		ccdef.AttrEnhancedColorMode: uint8(light.ColorModeXY), ccdef.AttrColorMode: uint8(light.ColorModeColorTemperature),
		ccdef.AttrCurrentX: uint32(70000),
	}
	var cfg2 light.Config
	colorConfigFrom(&cfg2, both)
	if cfg2.InitialColorMode == nil || *cfg2.InitialColorMode != light.ColorModeXY || cfg2.InitialX != 0 {
		t.Errorf("mode %v, InitialX %d", cfg2.InitialColorMode, cfg2.InitialX)
	}
}

// TestWindowCoveringDefaultTakesTheDeclaration: a declared mover, the
// transitions and the position the covering starts at are the server's
// configuration.
func TestWindowCoveringDefaultTakesTheDeclaration(t *testing.T) {
	t.Parallel()

	b := defaultBuild{
		version: versiontest.Profile(),
		def:     wcdef.Definition(versiontest.Profile()), sibling: noSiblings,
		opts:  specserver.Selection{Features: uint32(wcdef.FeatureLift | wcdef.FeatureTilt | wcdef.FeaturePositionAwareLift | wcdef.FeaturePositionAwareTilt)},
		ports: wcdef.Declare{Mover: portMover{}},
		initial: map[datatype.AttributeID]any{
			wcdef.AttrType: uint8(wcdef.TypeTiltBlindLift), wcdef.AttrEndProductType: uint8(wcdef.EndProductTypeInteriorBlind),
			wcdef.AttrCurrentPositionLiftPercent100ths: uint16(2500), wcdef.AttrTargetPositionLiftPercent100ths: uint16(9),
			wcdef.AttrCurrentPositionTiltPercent100ths: uint16(5000), wcdef.AttrTargetPositionTiltPercent100ths: uint16(9),
		},
	}
	srv, err := selfHeldDefaults[wcdef.ClusterID](b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.(*cover.WindowCoveringServer); !ok {
		t.Errorf("WindowCovering is %T, want the module's server", srv)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths); v != uint16(2500) {
		t.Errorf("lift %v, want 2500", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionTiltPercent100ths); v != uint16(5000) {
		t.Errorf("tilt %v, want 5000", v)
	}
	for _, id := range []datatype.AttributeID{wcdef.AttrTargetPositionLiftPercent100ths, wcdef.AttrTargetPositionTiltPercent100ths} {
		if _, ok := b.initial[id]; ok {
			t.Errorf("the target 0x%04X is still in Initial: the position is both", id)
		}
	}
	// Without a mover the declaration's Transitions travel the covering.
	moving := defaultBuild{
		version: versiontest.Profile(),
		def:     wcdef.Definition(versiontest.Profile()), sibling: noSiblings, transitions: true,
		initial: map[datatype.AttributeID]any{wcdef.AttrType: uint8(wcdef.TypeTiltBlindLift), wcdef.AttrEndProductType: uint8(wcdef.EndProductTypeInteriorBlind)},
		opts:    specserver.Selection{Features: uint32(wcdef.FeatureLift | wcdef.FeatureTilt | wcdef.FeaturePositionAwareLift | wcdef.FeaturePositionAwareTilt)},
	}
	if _, err := selfHeldDefaults[wcdef.ClusterID](moving); err != nil {
		t.Fatalf("with transitions: %v", err)
	}
	// Lift alone is served, as matter.js serves it (WindowCoveringServer.ts:123-141
	// at 2fc8945be); AbsolutePosition is not.
	b.opts.Features = 0x1
	if _, err := selfHeldDefaults[wcdef.ClusterID](b); err != nil {
		t.Errorf("Lift alone: %v", err)
	}
	b.opts.Features = 0x1 | 0x4 | 0x8
	if _, err := selfHeldDefaults[wcdef.ClusterID](b); !errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("AbsolutePosition: %v, want ErrSelectionNotServed", err)
	}
}

// TestThermostatDefaultTakesTheDeclaration: a declared sink and preset
// store, and the setpoints the declaration's Initial states.
func TestThermostatDefaultTakesTheDeclaration(t *testing.T) {
	t.Parallel()

	b := defaultBuild{
		version: versiontest.Profile(),
		def:     thermostatdef.Definition(versiontest.Profile()), sibling: noSiblings,
		opts: specserver.Selection{Features: uint32(thermostatdef.FeatureHeating | thermostatdef.FeatureCooling | thermostatdef.FeatureOccupancy)},
		ports: thermostatdef.Declare{
			Sink: portSink{}, PresetStore: portPresets{},
		},
		initial: map[datatype.AttributeID]any{
			thermostatdef.AttrOccupiedHeatingSetpoint:   int16(2100),
			thermostatdef.AttrOccupiedCoolingSetpoint:   int16(2700),
			thermostatdef.AttrUnoccupiedHeatingSetpoint: int16(1600),
			thermostatdef.AttrUnoccupiedCoolingSetpoint: int16(2900),
		},
	}
	srv, err := selfHeldDefaults[thermostatdef.ClusterID](b)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[datatype.AttributeID]int16{
		thermostatdef.AttrOccupiedHeatingSetpoint: 2100, thermostatdef.AttrOccupiedCoolingSetpoint: 2700,
		thermostatdef.AttrUnoccupiedHeatingSetpoint: 1600, thermostatdef.AttrUnoccupiedCoolingSetpoint: 2900,
	} {
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); v != want {
			t.Errorf("attribute 0x%04X = %v, want %d", id, v, want)
		}
		if _, ok := b.initial[id]; ok {
			t.Errorf("attribute 0x%04X is still in Initial", id)
		}
	}
}

// TestDoorLockDefaultTakesTheDeclaration: a declared actuator and
// credential store reach the server, and an unserved feature bit is the
// generated server's.
func TestDoorLockDefaultTakesTheDeclaration(t *testing.T) {
	t.Parallel()

	b := defaultBuild{
		version: versiontest.Profile(),
		def:     doorlockdef.Definition(versiontest.Profile()), sibling: noSiblings, key: "test:lock", initial: map[datatype.AttributeID]any{},
		opts:  specserver.Selection{Features: 0},
		ports: doorlockdef.Declare{StateSource: portLockState{}, AuthStore: portAuth{portSettings{}}},
	}
	srv, err := selfHeldDefaults[doorlockdef.ClusterID](b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.(*lock.DoorLockServer); !ok {
		t.Errorf("DoorLock is %T, want the module's server", srv)
	}
}

// TestAlarmDelegateOfTheDeclaration: the delegate of each AlarmBase
// derivation's declaration, nil without one.
func TestAlarmDelegateOfTheDeclaration(t *testing.T) {
	t.Parallel()

	for name, ports := range map[string]any{
		"DishwasherAlarm":    dwadef.Declare{Delegate: portAlarmDelegate{}},
		"RefrigeratorAlarm":  rfadef.Declare{Delegate: portFridgeDelegate{}},
		"TemperatureAlarm":   tadef.Declare{Delegate: portTempDelegate{}},
		"another declaraton": bscdef.Declare{},
	} {
		got := alarmDelegateOf(ports)
		if (got != nil) != (name != "another declaraton") {
			t.Errorf("%s: delegate %v", name, got)
		}
	}
	for name, ports := range map[string]any{
		"DishwasherAlarm": dwadef.Declare{}, "RefrigeratorAlarm": rfadef.Declare{}, "TemperatureAlarm": tadef.Declare{}, "none": nil,
	} {
		if got := alarmDelegateOf(ports); got != nil {
			t.Errorf("%s without a delegate: %v", name, got)
		}
	}
}

// TestTemperatureAlarmWithoutItsThresholds: the features serve thresholds
// the declaration does not state, so the cluster keeps the generated
// server.
func TestTemperatureAlarmWithoutItsThresholds(t *testing.T) {
	t.Parallel()

	_, err := selfHeldDefaults[tadef.ClusterID](defaultBuild{
		version: versiontest.Profile(),
		def:     tadef.Definition(versiontest.Profile()), sibling: noSiblings, initial: map[datatype.AttributeID]any{},
		opts:  specserver.Selection{Features: uint32(tadef.FeatureOverTemperature)},
		ports: tadef.Declare{Delegate: portTempDelegate{}},
	})
	if !errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("TemperatureAlarm without thresholds: %v, want ErrSelectionNotServed", err)
	}
}

// TestBooleanStateConfigurationDefault: a declared delegate reaches the
// server, a selection it does not serve is the generated server's.
func TestBooleanStateConfigurationDefault(t *testing.T) {
	t.Parallel()

	b := defaultBuild{
		version: versiontest.Profile(),
		def:     bscdef.Definition(versiontest.Profile()), sibling: noSiblings, initial: map[datatype.AttributeID]any{},
		opts:  specserver.Selection{Features: uint32(bscdef.FeatureVisual)},
		ports: bscdef.Declare{Delegate: portBoolDelegate{}},
	}
	if _, err := selfHeldDefaults[bscdef.ClusterID](b); err != nil {
		t.Fatalf("with a delegate: %v", err)
	}
	b.opts.Features = uint32(bscdef.FeatureAlarmSuppress)
	if _, err := selfHeldDefaults[bscdef.ClusterID](b); !errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("SPRS without VIS or AUD: %v, want ErrSelectionNotServed", err)
	}
}

// TestFilterPortsOfTheDeclarations: the resetter and the writer of both
// resource-monitoring declarations, none for another.
func TestFilterPortsOfTheDeclarations(t *testing.T) {
	t.Parallel()

	for name, ports := range map[string]any{
		"HepaFilterMonitoring":            hepadef.Declare{Resetter: portResetter{}, LastChangedTimeWriter: portTimeWriter{}},
		"ActivatedCarbonFilterMonitoring": acfdef.Declare{Resetter: portAcfResetter{}, LastChangedTimeWriter: portAcfTimeWriter{}},
	} {
		if r, w := filterPortsOf(ports); r == nil || w == nil {
			t.Errorf("%s: resetter %v, writer %v", name, r, w)
		}
	}
	for name, ports := range map[string]any{"Hepa": hepadef.Declare{}, "ActivatedCarbon": acfdef.Declare{}, "none": nil} {
		if r, w := filterPortsOf(ports); r != nil || w != nil {
			t.Errorf("%s without ports: resetter %v, writer %v", name, r, w)
		}
	}
}

// TestFilterDefaultResetsAndReplacementProducts: ResetCondition with its
// resetter, and the ReplacementProductList the declaration's Initial
// states.
func TestFilterDefaultResetsAndReplacementProducts(t *testing.T) {
	t.Parallel()

	products := []hepadef.ReplacementProductStruct{{ProductIdentifierType: hepadef.ProductIdentifierTypeUpc, ProductIdentifierValue: "12345"}}
	b := defaultBuild{
		version: versiontest.Profile(),
		def:     hepadef.Definition(versiontest.Profile()), sibling: noSiblings,
		opts: specserver.Selection{
			Features:   uint32(hepadef.FeatureCondition | hepadef.FeatureReplacementProductList),
			Commands:   []datatype.CommandID{hepadef.CmdResetCondition},
			Attributes: []datatype.AttributeID{hepadef.AttrLastChangedTime},
		},
		ports:   hepadef.Declare{Resetter: portResetter{}, LastChangedTimeWriter: portTimeWriter{}},
		initial: map[datatype.AttributeID]any{hepadef.AttrReplacementProductList: products},
	}
	srv, err := selfHeldDefaults[hepadef.ClusterID](b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.(*filter.Server); !ok {
		t.Errorf("HepaFilterMonitoring is %T, want the module's server", srv)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepadef.AttrReplacementProductList); !ok || reflect.ValueOf(v).Len() != 1 {
		t.Errorf("ReplacementProductList %v, %t", v, ok)
	}
	if _, ok := b.initial[hepadef.AttrReplacementProductList]; ok {
		t.Error("the list is still in Initial")
	}
}

// TestLaundryWasherControlsWithoutItsRinses: a RINSE selection without the
// rinses the host states keeps the generated server.
func TestLaundryWasherControlsWithoutItsRinses(t *testing.T) {
	t.Parallel()

	_, err := selfHeldDefaults[washerdef.ClusterID](defaultBuild{
		version: versiontest.Profile(),
		def:     washerdef.Definition(versiontest.Profile()), sibling: noSiblings, initial: map[datatype.AttributeID]any{},
		opts: specserver.Selection{Features: uint32(washerdef.FeatureRinse)},
	})
	if !errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("RINSE without rinses: %v, want ErrSelectionNotServed", err)
	}
}

// TestThermostatUIDefaultTakesItsSettingStore: a declared store keeps the
// keypad lockout under the device's key.
func TestThermostatUIDefaultTakesItsSettingStore(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"test:ui", ""} {
		if _, err := selfHeldDefaults[tuidef.ClusterID](defaultBuild{
			version: versiontest.Profile(),
			def:     tuidef.Definition(versiontest.Profile()), sibling: noSiblings, key: key, initial: map[datatype.AttributeID]any{},
			ports: tuidef.Declare{SettingStore: portSettings{}},
		}); err != nil {
			t.Errorf("key %q: %v", key, err)
		}
	}
}

// TestWindowCoveringDefaultUnknownPosition: a covering whose Initial
// carries no position reads null on the position attributes of each
// position-aware axis and on its target — matter.js's defaults for them
// (window-covering-cluster.element.ts:47-48, :51-52, :59-64, :71-72,
// :75-76 at 2fc8945be) — until the host reports one.
func TestWindowCoveringDefaultUnknownPosition(t *testing.T) {
	t.Parallel()
	b := defaultBuild{
		version: versiontest.Profile(),
		def:     wcdef.Definition(versiontest.Profile()), sibling: noSiblings,
		opts:    specserver.Selection{Features: uint32(wcdef.FeatureLift | wcdef.FeatureTilt | wcdef.FeaturePositionAwareLift | wcdef.FeaturePositionAwareTilt)},
		initial: map[datatype.AttributeID]any{wcdef.AttrType: uint8(wcdef.TypeTiltBlindLift), wcdef.AttrEndProductType: uint8(wcdef.EndProductTypeInteriorBlind)},
	}
	srv, err := selfHeldDefaults[wcdef.ClusterID](b)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []datatype.AttributeID{
		wcdef.AttrCurrentPositionLiftPercent100ths, wcdef.AttrCurrentPositionLiftPercentage, wcdef.AttrTargetPositionLiftPercent100ths,
		wcdef.AttrCurrentPositionTiltPercent100ths, wcdef.AttrCurrentPositionTiltPercentage, wcdef.AttrTargetPositionTiltPercent100ths,
	} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != nil {
			t.Errorf("attribute 0x%04X reads %v (served %v), want null", id, v, ok)
		}
	}
}
