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

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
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
			return everyLevelWay(t, false)
		},
		"levelcontrol.Server with managed transitions": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
			t.Helper()
			return everyLevelWay(t, true)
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
// by host sets and by the On/Off cluster beside it.
func everyLevelWay(t *testing.T, managed bool) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	oo, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Unix(0, 0))
	srv, err := levelcontrol.New(levelcontrol.HeldConfig{
		Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, OnOff: onOffBeside{oo},
		OnOffTransitionTime: new(uint16), ManageTransitions: managed, Clock: clk,
	})
	if err != nil {
		t.Fatal(err)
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
		return levelWay(t, srv, i)
	}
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
