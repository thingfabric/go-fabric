// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// blockingMover is a covering whose GoTo runs until release is closed.
type blockingMover struct{ release chan struct{} }

func (m blockingMover) GoTo(context.Context, *uint16, *uint16) error { <-m.release; return nil }
func (blockingMover) Stop(context.Context) error                     { return nil }

// TestABlockedPortHoldsBackNobodyElse: while a host's port runs, what the device
// reports is told in its order, and a peer's write is told before its response
// without the bound of the dispatcher's wait.
func TestABlockedPortHoldsBackNobodyElse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		port := blockingMover{make(chan struct{})}
		s := chainCover(t, port)
		var mu sync.Mutex
		var lifts []uint16
		mode := 0
		s.OnAttributeChange(func(_ context.Context, c contract.Change) {
			mu.Lock()
			defer mu.Unlock()
			for _, v := range c.Values {
				switch v.ID {
				case wcdef.AttrCurrentPositionLiftPercent100ths:
					lift, _ := v.New.(uint16)
					lifts = append(lifts, lift)
				case wcdef.AttrMode:
					mode++
				}
			}
		})
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		returned := false
		go func() {
			if _, err := s.MatterInvoke(peer, wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 100}); err != nil {
				t.Errorf("GoTo: %v", err)
			}
			returned = true
		}()
		synctest.Wait()
		start := time.Now()
		want := make([]uint16, 0, 6)
		for i := range 6 {
			lift := uint16(1000 + i)
			want = append(want, lift)
			s.SetCurrentPosition(t.Context(), &lift, nil)
			synctest.Wait()
			mu.Lock()
			if !slices.Equal(lifts, want) {
				t.Errorf("told of the positions %v after the report %d, want %v", lifts, i, want)
			}
			mu.Unlock()
		}
		if _, err := s.MatterWrite(peer, wcdef.AttrMode, uint8(1)); err != nil {
			t.Fatal(err)
		}
		s.SettleChanges(t.Context())
		mu.Lock()
		if mode != 1 {
			t.Errorf("the write of Mode was told %d times when its response is due, want once", mode)
		}
		mu.Unlock()
		if returned || time.Since(start) != 0 {
			t.Errorf("the command returned: %t; %v went by, want none", returned, time.Since(start))
		}
		close(port.release)
	})
}

// TestAWriteOfWhatStandsDoesNotWaitForAPort: a peer's write that changes nothing has
// nothing to be told; what the command stored ahead of its port does not make its
// answer wait for the port. The command's own answer still follows its changes.
func TestAWriteOfWhatStandsDoesNotWaitForAPort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		port := blockingMover{make(chan struct{})}
		s := chainCover(t, port)
		var mu sync.Mutex
		told := 0
		s.OnAttributeChange(func(context.Context, contract.Change) { mu.Lock(); told++; mu.Unlock() })
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		mode, ok := s.MatterRead(peer, wcdef.AttrMode)
		if !ok {
			t.Fatal("no Mode")
		}
		answered := false
		go func() {
			if _, err := s.MatterInvoke(peer, wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 100}); err != nil {
				t.Errorf("GoTo: %v", err)
			}
			s.SettleChanges(t.Context())
			mu.Lock()
			defer mu.Unlock()
			if told == 0 {
				t.Error("the command is answered before any of its changes was told")
			}
			answered = true
		}()
		synctest.Wait()
		start := time.Now()
		if _, err := s.MatterWrite(peer, wcdef.AttrMode, mode); err != nil {
			t.Fatal(err)
		}
		bounded, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		s.SettleChanges(bounded)
		if answered || time.Since(start) != 0 {
			t.Errorf("the command was answered: %t; %v went by, want none", answered, time.Since(start))
		}
		close(port.release)
		synctest.Wait()
		if !answered {
			t.Error("the command is not answered though its port returned")
		}
	})
}

// blockingLevel is a level port whose MoveToLevel runs until release is closed.
type blockingLevel struct {
	levelPort
	release chan struct{}
}

func (p *blockingLevel) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	<-p.release
	return p.levelPort.MoveToLevel(ctx, req)
}

// TestABlockedLevelPortHoldsBackNoCoupledCluster: a level operation tells the On/Off
// and the colour cluster after the level, but what another act changes there while
// the level's port runs does not wait for it.
func TestABlockedLevelPortHoldsBackNoCoupledCluster(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		port := &blockingLevel{release: make(chan struct{})}
		onOff, colour, level := coupledLight(t, port, nil, nil)
		var mu sync.Mutex
		told := map[string]int{}
		for name, srv := range map[string]contract.AttributeChangeNotifier{"OnOff": onOff, "ColorControl": colour, "LevelControl": level} {
			srv.OnAttributeChange(func(context.Context, contract.Change) { mu.Lock(); told[name]++; mu.Unlock() })
		}
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		go func() {
			_, err := level.MatterInvoke(peer, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
				Level: 90, OptionsMask: lvldef.OptionsExecuteIfOff, OptionsOverride: lvldef.OptionsExecuteIfOff, TransitionTime: spec.NullOf[uint16](),
			})
			if err != nil {
				t.Errorf("MoveToLevel: %v", err)
			}
		}()
		synctest.Wait()
		if err := onOff.SetAttributes(t.Context(), specbase.Values{onoffdef.AttrStartUpOnOff: uint8(1)}); err != nil {
			t.Fatal(err)
		}
		colour.Set(t.Context(), ccdef.Color{Mode: light.ColorModeColorTemperature, ColorTemperatureMireds: 300})
		if err := level.SetAttributes(t.Context(), specbase.Values{lvldef.AttrStartUpCurrentLevel: uint8(7)}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		mu.Lock()
		for _, name := range []string{"OnOff", "ColorControl", "LevelControl"} {
			if told[name] != 1 {
				t.Errorf("%s told %d changes while the port of the level runs, want 1", name, told[name])
			}
		}
		mu.Unlock()
		close(port.release)
	})
}

// blockingWriter is a level writer that runs until release is closed.
type blockingWriter struct{ release chan struct{} }

func (w blockingWriter) SetCurrentLevel(context.Context, uint8) error { <-w.release; return nil }

// TestABlockedLevelWriterHoldsNoLock: while the writer runs, on a light its command
// switches on, the level and the switch are read and set by others, and what they
// change is told. A level set meanwhile stands.
func TestABlockedLevelWriterHoldsNoLock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		writer := blockingWriter{make(chan struct{})}
		onOff, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
		if err != nil {
			t.Fatal(err)
		}
		level, err := levelcontrol.New(levelcontrol.HeldConfig{
			Version: versiontest.Profile(), Features: lvldef.FeatureLighting | lvldef.FeatureOnOff, CurrentLevel: new(uint8(10)),
			OnOff: onOffBeside{onOff}, LevelWriter: writer,
		})
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		told := map[string]int{}
		for name, srv := range map[string]contract.AttributeChangeNotifier{"OnOff": onOff, "LevelControl": level} {
			srv.OnAttributeChange(func(context.Context, contract.Change) { mu.Lock(); told[name]++; mu.Unlock() })
		}
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		go func() {
			if _, err := level.MatterInvoke(peer, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 90, TransitionTime: spec.NullOf[uint16]()}); err != nil {
				t.Errorf("MoveToLevelWithOnOff: %v", err)
			}
		}()
		synctest.Wait()
		if on, _ := onOff.MatterRead(peer, onoffdef.AttrOnOff); on != false {
			t.Errorf("OnOff %v before the level is accepted, want false", on)
		}
		if at, _ := level.MatterRead(peer, lvldef.AttrCurrentLevel); at != uint8(10) {
			t.Errorf("CurrentLevel %v before the level is accepted, want 10", at)
		}
		if err := onOff.SetAttributes(t.Context(), specbase.Values{onoffdef.AttrStartUpOnOff: uint8(1)}); err != nil {
			t.Fatal(err)
		}
		if err := level.SetAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: uint8(33)}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		mu.Lock()
		if told["OnOff"] != 1 || told["LevelControl"] != 1 {
			t.Errorf("told %v while the writer runs, want one change of each", told)
		}
		mu.Unlock()
		close(writer.release)
		synctest.Wait()
		if at, _ := level.MatterRead(peer, lvldef.AttrCurrentLevel); at != uint8(33) || !onOff.OnOff() {
			t.Errorf("on %t at %v, want on at the level set meanwhile", onOff.OnOff(), at)
		}
	})
}

// coupledLight is the three clusters of a light over a host's ports, coupled.
func coupledLight(t *testing.T, port lvldef.LevelSource, sink onoffdef.Sink, writer ccdef.ColorWriter) (onOff *onoff.Server, colour *light.ColorControlServer, level *levelcontrol.Server) {
	t.Helper()
	version := versiontest.Profile()
	var err error
	onOff, err = onoff.New(onoff.Config{Version: version, Features: onoffdef.FeatureLighting, Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	colour, err = light.New(light.Config{Version: version, MinMireds: 153, MaxMireds: 500, InitialMireds: 250, Features: ccdef.FeatureColorTemperature})
	if err != nil {
		t.Fatal(err)
	}
	if writer != nil {
		colour.SetColorWriter(writer)
	}
	level, err = levelcontrol.New(levelcontrol.PortConfig{
		Version: version, Features: lvldef.FeatureLighting | lvldef.FeatureOnOff, Source: port,
		Transitions: &levelcontrol.Transitions{OnOff: onOffBeside{onOff}, ColorTemperature: colour},
	})
	if err != nil {
		t.Fatal(err)
	}
	return onOff, colour, level
}

// lookingPorts are the ports of a light that look, in each call, who was told so far.
type lookingPorts struct {
	levelPort
	look func()
}

func (p *lookingPorts) SetOnOff(context.Context, bool) error        { p.look(); return nil }
func (p *lookingPorts) SetColor(context.Context, ccdef.Color) error { p.look(); return nil }
func (p *lookingPorts) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	p.look()
	return p.levelPort.MoveToLevel(ctx, req)
}

// TestACoupledCommandTellsByItself: a level command that moves three clusters
// through three ports, with no other act beside it, tells them once it let go of its
// turn and before it returns: no port that takes its time has them told without it.
func TestACoupledCommandTellsByItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		told := map[string]int{}
		calls := 0
		ports := &lookingPorts{}
		ports.level.Store(1)
		ports.look = func() {
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			calls++
			if len(told) > 0 {
				t.Errorf("told inside the port call %d: %v", calls, told)
			}
		}
		onOff, colour, level := coupledLight(t, ports, ports, ports)
		for name, srv := range map[string]contract.AttributeChangeNotifier{"OnOff": onOff, "ColorControl": colour, "LevelControl": level} {
			srv.OnAttributeChange(func(context.Context, contract.Change) { mu.Lock(); told[name]++; mu.Unlock() })
		}
		const options = lvldef.OptionsExecuteIfOff | lvldef.OptionsBitmap(levelcontrol.OptionCoupleColorTempToLevel)
		_, err := level.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{
			Level: 90, OptionsMask: options, OptionsOverride: options, TransitionTime: spec.NullOf[uint16](),
		})
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if calls != 3 || len(told) != 3 {
			t.Errorf("%d port calls, told when the command returned: %v; want 3 and every cluster", calls, told)
		}
	})
}
