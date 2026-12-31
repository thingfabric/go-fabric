// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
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
	})
	maps.Copy(valuesUnstated, map[string]string{
		"levelcontrol/levelcontrol_server.go: lvldef.AttrOnLevel": "the host's port holds it, and no lock of the server orders the port's writes",
		"levelcontrol/levelcontrol_server.go: lvldef.AttrOptions": "the host's port holds it, and no lock of the server orders the port's writes",
		"levelcontrol/transitions.go: lvldef.AttrRemainingTime":   "computed on read from the running transition; nothing is stored",
		"levelcontrol/typed.go: kept":                             "Options and OnLevel, which the host's port holds",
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
