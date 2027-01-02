// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"errors"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	tstat "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The rows of the light, level and thermostat servers for chains and
// valuesUnstated.
func init() {
	maps.Copy(chains, map[string]func(t *testing.T) (paritytest.ChainServer, func(i int) error){
		"levelcontrol.Server": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			return everyLevelWay(t, false, nil)
		},
		"levelcontrol.Server with managed transitions": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			return everyLevelWay(t, true, nil)
		},
		"levelcontrol.Server with a writer": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			return everyLevelWay(t, false, &balkyDimmer{})
		},
		"levelcontrol.Server with a writer and managed transitions": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			return everyLevelWay(t, true, &balkyDimmer{})
		},
		"levelcontrol.Server over a port": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			src := &levelPort{}
			srv, err := levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Features: lvldef.FeatureLighting, Source: src, Transitions: &levelcontrol.Transitions{Clock: clocktest.New(time.Unix(0, 0))}})
			if err != nil {
				t.Fatal(err)
			}
			return srv, func(i int) error { return levelWay(t, srv, i) }
		},
		"light.ColorControlServer": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			return everyColorWay(t, false)
		},
		"light.ColorControlServer with managed transitions": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			return everyColorWay(t, true)
		},
		"thermo.ThermostatServer": everyThermostatWay,
		"thermo.TemperatureControlServer": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			srv, err := thermo.NewTemperatureControl(thermo.TemperatureControlConfig{
				Version: versiontest.Profile(), Features: tcdef.FeatureTemperatureNumber, Setter: agreeing{}, MinTemperature: 0, MaxTemperature: 30000,
			})
			if err != nil {
				t.Fatal(err)
			}
			peer := contract.WithSubject(t.Context(), contract.InternalSubject())
			return srv, func(i int) error {
				target := int16(i % 30000) //nolint:gosec // bounded
				switch i % 3 {
				case 0:
					return srv.SetTemperatureSetpoint(t.Context(), target)
				case 1:
					return srv.SetAttributes(t.Context(), specbase.Values{tcdef.AttrTemperatureSetpoint: target})
				}
				_, err := srv.MatterInvoke(peer, tcdef.CmdSetTemperature, tcdef.SetTemperatureRequest{TargetTemperature: &target})
				return err
			}
		},
	})
	maps.Copy(valuesUnstated, map[string]string{
		"levelcontrol/levelcontrol_server.go: lvldef.AttrOnLevel": "the host's port holds it, and no lock of the server orders the port's writes",
		"levelcontrol/levelcontrol_server.go: lvldef.AttrOptions": "the host's port holds it, and no lock of the server orders the port's writes",
		"levelcontrol/transitions.go: lvldef.AttrRemainingTime":   "computed on read from the running transition; nothing is stored",
		"levelcontrol/typed.go: kept":                             "Options and OnLevel, which the host's port holds",
		"light/colorcontrol_server.go: ccdef.AttrRemainingTime":   "computed on read from the running transition; nothing is stored",
		"levelcontrol/typed.go: onPort":                           "Options and OnLevel, which the host's port holds",
	})
}

// levelPort is a host's level behind the port, without a notifier.
type levelPort struct {
	lvldef.LevelSource
	level, options, onLevel atomic.Uint32
}

func (p *levelPort) CurrentLevel(context.Context) (uint8, bool) { return uint8(p.level.Load()), true } //nolint:gosec // a level

func (p *levelPort) OnLevel(context.Context) (uint8, bool) { return uint8(p.onLevel.Load()), true } //nolint:gosec // a level

func (p *levelPort) Options(context.Context) lvldef.OptionsBitmap {
	return lvldef.OptionsBitmap(p.options.Load()) //nolint:gosec // a map8
}

func (p *levelPort) SetOptions(_ context.Context, options lvldef.OptionsBitmap) error {
	p.options.Store(uint32(options))
	return nil
}

func (p *levelPort) SetOnLevel(_ context.Context, level *uint8) error {
	if level != nil {
		p.onLevel.Store(uint32(*level))
	}
	return nil
}

func (p *levelPort) MoveToLevel(_ context.Context, req lvldef.MoveToLevelRequest) error {
	p.level.Store(uint32(req.Level))
	return nil
}

// onOffBeside is an On/Off cluster as the LevelControl of its endpoint has it.
type onOffBeside struct{ *onoff.Server }

func (o onOffBeside) SetOnOff(ctx context.Context, on bool) error { return o.Switch(ctx, on) }

func (o onOffBeside) FollowOnOff(stored func(onoffseam.Switched) (tell func(ctx context.Context))) bool {
	return onoffseam.Follow(o.Server, stored)
}

// everyLevelWay changes a server that holds its level by the ways of levelWay,
// by host sets and by the On/Off cluster beside it; writer, when not nil, is asked
// for its levels.
func everyLevelWay(t *testing.T, managed bool, writer *balkyDimmer) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	oo, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Unix(0, 0))
	cfg := levelcontrol.HeldConfig{
		Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, OnOff: onOffBeside{oo},
		OnOffTransitionTime: new(uint16), ManageTransitions: managed, Clock: clk,
	}
	if writer != nil {
		cfg.LevelWriter = writer
	}
	srv, err := levelcontrol.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if writer != nil {
		writer.srv = srv
	}
	return srv, func(i int) error {
		level := uint8(i%254 + 1)
		switch i % 11 {
		case 0:
			return srv.SetAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: level})
		case 1:
			return srv.SetAttributes(t.Context(), specbase.Values{
				lvldef.AttrCurrentLevel: level, lvldef.AttrOnLevel: level, lvldef.AttrOptions: uint8(i % 4), lvldef.AttrStartUpCurrentLevel: level,
			})
		case 2:
			return oo.Switch(t.Context(), i%2 == 0)
		case 3:
			clk.Advance(100 * time.Millisecond)
			return nil
		}
		if err := levelWay(t, srv, i); !errors.Is(err, errBalks) {
			return err
		}
		return nil
	}
}

// errBalks is the refusal of a balkyDimmer.
var errBalks = errors.New("the dimmer is away")

// balkyDimmer refuses every fifth level, and reports another one from inside some of
// those it takes, as a device may.
type balkyDimmer struct {
	n   atomic.Uint32
	srv *levelcontrol.Server
}

func (d *balkyDimmer) SetCurrentLevel(ctx context.Context, level uint8) error {
	switch d.n.Add(1) % 5 {
	case 0:
		return errBalks
	case 1:
		return d.srv.SetAttributes(ctx, specbase.Values{lvldef.AttrCurrentLevel: level/2 + 1})
	}
	return nil
}

// levelWay changes a server by a controller's write or a command.
func levelWay(t *testing.T, srv *levelcontrol.Server, i int) error {
	t.Helper()
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	level := uint8(i%254 + 1)
	const always = lvldef.OptionsExecuteIfOff
	var err error
	switch i % 7 {
	case 0:
		_, err = srv.MatterWrite(peer, lvldef.AttrOptions, uint64(i%4))
	case 1:
		_, err = srv.MatterWrite(peer, lvldef.AttrOnLevel, uint64(level))
	case 2:
		_, err = srv.MatterWrite(peer, lvldef.AttrStartUpCurrentLevel, uint64(level))
	case 3:
		_, err = srv.MatterInvoke(peer, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: level, OptionsMask: always, OptionsOverride: always, TransitionTime: spec.NullOf[uint16]()})
	case 4:
		_, err = srv.MatterInvoke(peer, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: level, TransitionTime: spec.ValueOf(uint16(30))})
	case 5:
		_, err = srv.MatterInvoke(peer, lvldef.CmdStop, lvldef.StopRequest{OptionsMask: always, OptionsOverride: always})
	case 6:
		err = srv.MatterApplySceneValues(peer, map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: uint64(level)}, 200)
	}
	return err
}

// balkyLamp refuses every fifth colour, and reports another one from inside
// some of those it takes, as a device may.
type balkyLamp struct {
	n   atomic.Uint32
	srv *light.ColorControlServer
}

func (l *balkyLamp) SetColor(ctx context.Context, c ccdef.Color) error {
	switch l.n.Add(1) % 5 {
	case 0:
		return errors.New("the lamp is off")
	case 1:
		c.Mode, c.Saturation = light.ColorModeHueSaturation, c.Saturation/2
		l.srv.Set(ctx, c)
	}
	return nil
}

// everyColorWay changes a light by its host methods, writes, commands, scene
// recalls and the level it follows.
func everyColorWay(t *testing.T, managed bool) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	clk := clocktest.New(time.Unix(0, 0))
	srv, err := light.New(light.Config{
		Version: versiontest.Profile(), MinMireds: 153, MaxMireds: 500, InitialMireds: 250, ManageTransitions: managed, Clock: clk,
		Features: ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue | ccdef.FeatureColorLoop | ccdef.FeatureXy | ccdef.FeatureColorTemperature,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetColorWriter(&balkyLamp{srv: srv})
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	return srv, func(i int) error {
		n8, n16, tenths := uint8(i%254), uint16(i%60000), uint16(i%2*30) //nolint:gosec // bounded
		var err error
		// The commands, the recall and the level fail where the lamp refuses,
		// which rolls the colour back.
		switch i % 13 {
		case 0:
			srv.Set(t.Context(), ccdef.Color{Mode: light.ColorModeXY, X: n16, Y: n16})
		case 1:
			srv.Set(t.Context(), ccdef.Color{Mode: light.ColorModeHueSaturation, Hue: n8, Saturation: n8})
		case 2:
			err = srv.SetAttributes(t.Context(), specbase.Values{ccdef.AttrCurrentX: n16, ccdef.AttrOptions: uint8(i % 2), ccdef.AttrStartUpColorTemperatureMireds: n16 + 1})
		case 3:
			_, err = srv.MatterWrite(peer, ccdef.AttrOptions, uint64(i%2))
		case 4:
			_, err = srv.MatterWrite(peer, ccdef.AttrStartUpColorTemperatureMireds, uint64(n16)+1)
		case 5:
			_, _ = srv.MatterInvoke(peer, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: n8, Saturation: n8, TransitionTime: tenths})
		case 6:
			_, _ = srv.MatterInvoke(peer, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: n16, ColorY: n16, TransitionTime: tenths})
		case 7:
			_, _ = srv.MatterInvoke(peer, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 153 + uint16(n8), TransitionTime: tenths})
		case 8:
			_, _ = srv.MatterInvoke(peer, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
				UpdateFlags: ccdef.UpdateFlagsUpdateAction | ccdef.UpdateFlagsUpdateTime, Time: n16, Action: ccdef.ColorLoopActionEnum(i / 13 % 3), //nolint:gosec // bounded
			})
		case 9:
			_, _ = srv.MatterInvoke(peer, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{})
		case 10:
			_ = srv.SyncColorTemperatureWithLevel(t.Context(), n8)
		case 11:
			_ = srv.MatterApplySceneValues(peer, map[datatype.AttributeID]uint64{
				ccdef.AttrEnhancedColorMode: uint64(light.ColorModeEnhancedHueSaturation), ccdef.AttrEnhancedCurrentHue: uint64(n16), ccdef.AttrCurrentSaturation: uint64(n8),
			}, uint32(tenths)*100)
		case 12:
			clk.Advance(100 * time.Millisecond)
		}
		return err
	}
}

// agreeing is a device that takes every change.
type agreeing struct{}

func (agreeing) SetTemperature(context.Context, *int16, *uint8) error { return nil }

func (agreeing) SetSystemMode(context.Context, tstat.SystemModeEnum) error { return nil }

func (agreeing) SetSetpoint(context.Context, datatype.AttributeID, int16, []tstat.SetpointChange) error {
	return nil
}

func (agreeing) SetTemperatureSetpointHold(context.Context, tstat.TemperatureSetpointHoldEnum) error {
	return nil
}

// everyThermostatWay changes a thermostat with every feature by its host
// methods, sets, writes, commands and atomic writes, and by the re-evaluation of
// its suggestions, which runs before each act returns.
func everyThermostatWay(t *testing.T) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	clk := clocktest.New(time.Unix(1700000000, 0))
	off, running := tstat.TemperatureSetpointHoldSetpointHoldOff, tstat.RelayStateBitmap(0)
	perDay := uint8(4)
	preset := func(handle byte, heat int16) tstat.PresetStruct {
		cool := heat + 600
		return tstat.PresetStruct{PresetHandle: spec.ValueOf([]byte{handle}), PresetScenario: tstat.PresetScenarioEnum(handle), HeatingSetpoint: &heat, CoolingSetpoint: &cool, BuiltIn: spec.ValueOf(false)}
	}
	schedule := func(handle byte, heat int16) tstat.ScheduleStruct {
		return tstat.ScheduleStruct{
			ScheduleHandle: spec.ValueOf([]byte{handle}), SystemMode: tstat.SystemModeHeat, BuiltIn: spec.ValueOf(false),
			Transitions: []tstat.ScheduleTransitionStruct{{DayOfWeek: tstat.ScheduleDayOfWeekMonday, HeatingSetpoint: &heat}},
		}
	}
	srv, err := thermo.NewThermostat(thermo.ThermostatConfig{
		Version: versiontest.Profile(), Sink: agreeing{}, Clock: clk, SuggestionTime: clock.MatterTimeOf(clk),
		Features: tstat.FeatureHeating | tstat.FeatureCooling | tstat.FeatureAutoMode | tstat.FeatureOccupancy | tstat.FeatureEvents |
			tstat.FeaturePresets | tstat.FeatureThermostatSuggestions | tstat.FeatureMatterScheduleConfiguration,
		AbsMinHeatSetpointLimit: 700, AbsMaxHeatSetpointLimit: 3000, AbsMinCoolSetpointLimit: 1000, AbsMaxCoolSetpointLimit: 3500,
		InitialHeatingSetpoint: 2000, InitialCoolingSetpoint: 2600, TemperatureSetpointHold: &off, ThermostatRunningState: &running,
		NumberOfPresets: 5, PresetTypes: []tstat.PresetTypeStruct{{PresetScenario: tstat.PresetScenarioOccupied, NumberOfPresets: 1}, {PresetScenario: tstat.PresetScenarioUnoccupied, NumberOfPresets: 1}},
		Presets:           []tstat.PresetStruct{preset(1, 1800), preset(2, 2200)},
		NumberOfSchedules: 4, NumberOfScheduleTransitions: 8, NumberOfScheduleTransitionPerDay: &perDay,
		ScheduleTypes: []tstat.ScheduleTypeStruct{{SystemMode: tstat.SystemModeHeat, NumberOfSchedules: 4, ScheduleTypeFeatures: tstat.ScheduleTypeFeaturesSupportsSetpoints}},
		Schedules:     []tstat.ScheduleStruct{schedule(1, 1800), schedule(2, 2200)},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetEndpoint(1)
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	atomicWrite := func(i int, attrID datatype.AttributeID, value any) {
		// Two administrators, of which one may find the attribute busy.
		ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: datatype.NodeID(i%2 + 1), FabricFiltered: true}) //nolint:gosec // bounded
		ctx = im.WithAuthority(ctx, func(datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
			return contract.StatusSuccess
		})
		timeout := uint16(9000)
		for _, step := range []tstat.AtomicRequestTypeEnum{tstat.AtomicRequestTypeBeginWrite, tstat.AtomicRequestTypeCommitWrite} {
			_, _ = srv.MatterInvoke(ctx, tstat.CmdAtomicRequest, tstat.AtomicRequestRequest{RequestType: step, AttributeRequests: []datatype.AttributeID{attrID}, Timeout: &timeout})
			if step == tstat.AtomicRequestTypeBeginWrite {
				_, _ = srv.MatterWrite(ctx, attrID, value)
			}
		}
	}
	return srv, func(i int) error {
		defer clk.Advance(0) // runs a re-evaluation a host's act scheduled
		n := int16(i % 900)  //nolint:gosec // bounded
		handle := byte(i%2 + 1)
		var err error
		switch i % 29 {
		case 0:
			err = srv.SetOccupiedHeatingSetpoint(t.Context(), 1500+n)
		case 1:
			err = srv.SetOccupiedCoolingSetpoint(t.Context(), 1500+n)
		case 2:
			_, err = srv.MatterWrite(peer, tstat.AttrOccupiedHeatingSetpoint, int64(1500+n))
		case 3:
			_, err = srv.MatterWrite(peer, tstat.AttrUnoccupiedCoolingSetpoint, int64(1500+n))
		case 4:
			_, err = srv.MatterWrite(peer, tstat.AttrMinHeatSetpointLimit, int64(700+n%200))
		case 5:
			err = srv.SetAbsoluteSetpointLimit(t.Context(), tstat.AttrAbsMaxCoolSetpointLimit, 3500+n)
		case 6:
			_, err = srv.MatterInvoke(peer, tstat.CmdSetpointRaiseLower, tstat.SetpointRaiseLowerRequest{Mode: tstat.SetpointRaiseLowerModeBoth, Amount: int8(i%20 - 10)}) //nolint:gosec // bounded
		case 7:
			err = srv.SetSystemMode(t.Context(), []tstat.SystemModeEnum{tstat.SystemModeOff, tstat.SystemModeHeat, tstat.SystemModeCool}[i/29%3])
		case 8:
			_, err = srv.MatterWrite(peer, tstat.AttrSystemMode, []uint64{0, 4, 3}[i/29%3])
		case 9:
			err = srv.SetThermostatRunningMode(t.Context(), []tstat.ThermostatRunningModeEnum{tstat.ThermostatRunningModeOff, tstat.ThermostatRunningModeHeat}[i/29%2])
		case 10:
			err = srv.SetThermostatRunningState(t.Context(), tstat.RelayStateBitmap(i/29%4)) //nolint:gosec // bounded
		case 11:
			err = srv.SetOccupied(t.Context(), i/29%4 != 0)
		case 12:
			err = srv.SetTemperatureSetpointHold(t.Context(), tstat.TemperatureSetpointHoldEnum(i/29%2)) //nolint:gosec // bounded
		case 13:
			_, err = srv.MatterWrite(peer, tstat.AttrTemperatureSetpointHold, uint64(i/29%2)) //nolint:gosec // bounded
		case 14:
			_, err = srv.MatterWrite(peer, tstat.AttrTemperatureSetpointHoldDuration, uint64(n))
		case 15:
			_, err = srv.MatterWrite(peer, tstat.AttrLocalTemperatureCalibration, int64(i%20))
		case 16:
			// A preset the server changes in place would show here.
			err = srv.SetPresets(t.Context(), []tstat.PresetStruct{preset(1, 1500+n), preset(2, 2200)})
		case 17:
			err = srv.SetActivePresetHandle(t.Context(), []byte{handle})
		case 18:
			err = srv.ActivatePreset(t.Context(), []byte{handle})
		case 19:
			_, err = srv.MatterInvoke(peer, tstat.CmdSetActivePresetRequest, tstat.SetActivePresetRequestRequest{PresetHandle: spec.ValueOf([]byte{handle})})
		case 20:
			atomicWrite(i, tstat.AttrPresets, spec.List[tstat.PresetStruct]{preset(1, 1500+n), preset(2, 2200)})
		case 21:
			// Every second one drops the schedule the act before made active.
			list := []tstat.ScheduleStruct{schedule(1, 1500+n), schedule(2, 2200)}
			if i/29%2 == 1 {
				list = []tstat.ScheduleStruct{schedule(2-byte(i/58%2), 1500+n)}
			}
			err = srv.SetSchedules(t.Context(), list)
		case 22:
			_ = srv.SetActiveScheduleHandle(t.Context(), []byte{byte(i/58%2 + 1)}) // refused when the set before dropped it
		case 23:
			atomicWrite(i, tstat.AttrSchedules, spec.List[tstat.ScheduleStruct]{schedule(1, 1500+n), schedule(2, 2200)})
		case 24:
			// Refused when the list is full.
			_, _ = srv.MatterInvoke(peer, tstat.CmdAddThermostatSuggestion, tstat.AddThermostatSuggestionRequest{PresetHandle: []byte{handle}, ExpirationInMinutes: 30, EffectiveTime: spec.NullOf[uint32]()})
		case 25:
			_, _ = srv.MatterInvoke(peer, tstat.CmdRemoveThermostatSuggestion, tstat.RemoveThermostatSuggestionRequest{UniqueId: uint8(i / 29)}) //nolint:gosec // any
			clk.Advance(5 * time.Minute)
		case 26:
			now, _ := clock.MatterTimeOf(clk)()
			err = srv.SetAttributes(t.Context(), specbase.Values{
				tstat.AttrPresets: []tstat.PresetStruct{preset(1, 1500+n), preset(2, 2200)}, tstat.AttrActivePresetHandle: []byte{handle},
				tstat.AttrOccupiedHeatingSetpoint: 1500 + n, tstat.AttrSystemMode: uint8(tstat.SystemModeHeat), tstat.AttrOccupancy: uint8(1),
				tstat.AttrLocalTemperature: 2000 + n, tstat.AttrThermostatRunningState: uint16(1),
				tstat.AttrThermostatSuggestions: []tstat.ThermostatSuggestionStruct{{UniqueId: uint8(i), PresetHandle: []byte{handle}, EffectiveTime: now, ExpirationTime: now + 1800}}, //nolint:gosec // any
			})
		case 27:
			err = srv.SetLocalTemperature(t.Context(), new(2000+n))
		case 28:
			err = srv.SetMeasuredTemperature(t.Context(), new(1900+n))
		}
		return err
	}
}
