// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// rbScenes counts the scene invalidations a server asks for.
type rbScenes struct{ invalidated atomic.Int32 }

func (p *rbScenes) MakeAllFabricSceneInfoEntriesInvalid()                   { p.invalidated.Add(1) }
func (p *rbScenes) StoreGlobalScene(context.Context, datatype.FabricIndex)  {}
func (p *rbScenes) RecallGlobalScene(context.Context, datatype.FabricIndex) {}

// errDeviceRefused is the refusal of rbWriter.
var errDeviceRefused = errors.New("device refused")

// rbWriter refuses every colour while refuse is set.
type rbWriter struct{ refuse atomic.Bool }

func (w *rbWriter) SetColor(context.Context, ccdef.Color) error {
	if w.refuse.Load() {
		return errDeviceRefused
	}
	return nil
}

// TestFailedColorCommandKeepsTheScene holds R2-P6-err-1404 over every
// command that ends the current scene: a command the device refuses
// leaves the scene valid with the rest of the state it rolls back, and the
// same command succeeding ends it once. The table is the class's guard —
// a command that invalidates the scene joins it.
func TestFailedColorCommandKeepsTheScene(t *testing.T) {
	cases := []struct {
		name   string
		cmd    datatype.CommandID
		fields any
	}{
		{"MoveToSaturation", ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 200}},
		{"MoveToHueAndSaturation", ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 100, Saturation: 200}},
		{"MoveToColor", ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 20000, ColorY: 20000}},
		{"EnhancedMoveToHueAndSaturation", ccdef.CmdEnhancedMoveToHueAndSaturation, ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 1000, Saturation: 200}},
		{"ColorLoopSet", ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateAction | ccdef.UpdateFlagsUpdateStartHue | ccdef.UpdateFlagsUpdateTime, Action: ccdef.ColorLoopActionActivateFromColorLoopStartEnhancedHue, StartHue: 5000, Time: 10}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs := ColorModeHueSaturation
			s, err := New(Config{
				Version:          versiontest.Profile(),
				Features:         ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue | ccdef.FeatureColorLoop | ccdef.FeatureXy,
				InitialColorMode: &hs,
			})
			if err != nil {
				t.Fatal(err)
			}
			sc, w := &rbScenes{}, &rbWriter{}
			s.SetScenes(sc)
			s.SetColorWriter(w)
			w.refuse.Store(true)
			if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmd, tc.fields); !errors.Is(err, errDeviceRefused) {
				t.Fatalf("err = %v, want the device's refusal", err)
			}
			if n := sc.invalidated.Load(); n != 0 {
				t.Errorf("a failed %s invalidated the scene %d time(s); the rollback keeps it", tc.name, n)
			}
			w.refuse.Store(false)
			if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmd, tc.fields); err != nil {
				t.Fatal(err)
			}
			if n := sc.invalidated.Load(); n != 1 {
				t.Errorf("a successful %s invalidated the scene %d time(s), want 1", tc.name, n)
			}
		})
	}
}

// TestColorQuiesceDropsQuieterReports: a report the quieters hold back
// when the server is quiesced is dropped with its timer, as
// LevelControl's MatterClose drops its own.
func TestColorQuiesceDropsQuieterReports(t *testing.T) {
	fc := clocktest.New(time.Unix(1000, 0))
	hs := ColorModeHueSaturation
	s, err := New(Config{Version: versiontest.Profile(), Features: ccdef.FeatureHueSaturation, InitialColorMode: &hs, Clock: fc})
	if err != nil {
		t.Fatal(err)
	}
	var reports atomic.Int32
	s.OnAttributeReport(func(context.Context, contract.Change) { reports.Add(1) })
	s.Set(context.Background(), ccdef.Color{Mode: ColorModeHueSaturation, Hue: 10, Saturation: 10})
	fc.Advance(100 * time.Millisecond)
	s.Set(context.Background(), ccdef.Color{Mode: ColorModeHueSaturation, Hue: 20, Saturation: 20})
	if fc.Pending() == 0 {
		t.Fatal("no report is held back; the test proves nothing")
	}
	_ = s.MatterClose(context.Background())
	at := reports.Load()
	fc.Advance(2 * time.Second)
	if n := reports.Load() - at; n != 0 {
		t.Errorf("%d report(s) after MatterClose, want 0", n)
	}
	if n := fc.Pending(); n != 0 {
		t.Errorf("%d timer(s) armed after MatterClose, want 0", n)
	}
	// The quieters stay usable.
	s.Set(context.Background(), ccdef.Color{Mode: ColorModeHueSaturation, Hue: 30, Saturation: 30})
	fc.Advance(2 * time.Second)
	if reports.Load() == at {
		t.Error("no report after quiesce for a later change")
	}
}

// TestAHeldBackColorReportNamesItsOwnChange: a command's hue the throttle
// held back is reported as the command's, though the host changed the
// saturation before it went out.
func TestAHeldBackColorReportNamesItsOwnChange(t *testing.T) {
	fc := clocktest.New(time.Unix(1000, 0))
	hs := ColorModeHueSaturation
	s, err := New(Config{Version: versiontest.Profile(), Features: ccdef.FeatureHueSaturation, InitialColorMode: &hs, Clock: fc})
	if err != nil {
		t.Fatal(err)
	}
	hue := map[contract.Origin]int{}
	s.OnAttributeReport(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, ccdef.AttrCurrentHue) {
			hue[c.Origin]++
		}
	})
	tell := func(origin contract.Origin, prev, next colorState) {
		hold := s.changes.Lock(&s.mu)
		defer hold.Unlock()
		s.report(t.Context(), hold, origin, s.served, &prev, &next)
	}
	tell(contract.OriginCommand, colorState{hue: 1}, colorState{hue: 10})
	fc.Advance(100 * time.Millisecond)
	tell(contract.OriginCommand, colorState{hue: 10}, colorState{hue: 20})
	tell(contract.OriginHostSet, colorState{hue: 20}, colorState{hue: 20, saturation: 5})
	fc.Advance(2 * time.Second)
	if hue[contract.OriginCommand] != 2 || len(hue) != 1 {
		t.Errorf("hue reports by origin %v, want two of the command's", hue)
	}
}

// TestHueTransitionRateFromTheEngineRead: MoveToHue's rate follows the
// hue the engine reads when it starts the transition (RateFrom), not a
// value the command read before, which a step of a running transition may
// have moved since.
func TestHueTransitionRateFromTheEngineRead(t *testing.T) {
	hs := ColorModeHueSaturation
	s, err := New(Config{Version: versiontest.Profile(), Features: ccdef.FeatureHueSaturation, InitialColorMode: &hs})
	if err != nil {
		t.Fatal(err)
	}
	tr := s.hueTransition(100, ccdef.DirectionUp, 10, false)
	if tr.RateFrom == nil {
		t.Fatal("hueTransition carries no RateFrom: its rate comes from a read before the engine's")
	}
	if got := tr.RateFrom(60); got != 40 {
		t.Errorf("RateFrom(60) towards 100 over 1 s = %v, want 40", got)
	}
}

// TestRefusedSceneApplyRollsBack, at the ColorControl server: a scene
// recall whose step the device refuses returns the refusal and leaves
// every attribute as it was, the mode switch included, as a failed
// command does (BD-Matter-ColorControl-SceneRecallRollback).
func TestRefusedSceneApplyRollsBack(t *testing.T) {
	attrs := []datatype.AttributeID{
		ccdef.AttrColorMode, ccdef.AttrEnhancedColorMode, ccdef.AttrCurrentHue, ccdef.AttrEnhancedCurrentHue,
		ccdef.AttrCurrentSaturation, ccdef.AttrCurrentX, ccdef.AttrCurrentY, ccdef.AttrColorTemperatureMireds,
		ccdef.AttrColorLoopActive,
	}
	cases := []struct {
		name   string
		values map[datatype.AttributeID]uint64
	}{
		{"XY", map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: uint64(ColorModeXY), ccdef.AttrCurrentX: 16000, ccdef.AttrCurrentY: 13000}},
		{"ColorTemperature", map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: uint64(ColorModeColorTemperature), ccdef.AttrColorTemperatureMireds: 250}},
		{"HueSaturation", map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: uint64(ColorModeHueSaturation), ccdef.AttrEnhancedCurrentHue: 0xC800, ccdef.AttrCurrentSaturation: 50}},
		{"EnhancedHueSaturation", map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: uint64(ColorModeEnhancedHueSaturation), ccdef.AttrEnhancedCurrentHue: 12000, ccdef.AttrCurrentSaturation: 70}},
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs := ColorModeHueSaturation
			s, err := New(Config{
				Version: versiontest.Profile(),
				Features: ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue | ccdef.FeatureColorLoop |
					ccdef.FeatureXy | ccdef.FeatureColorTemperature,
				InitialColorMode: &hs,
			})
			if err != nil {
				t.Fatal(err)
			}
			w := &rbWriter{}
			s.SetColorWriter(w)
			if _, err := s.MatterInvoke(ctx, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 100, Saturation: 120}); err != nil {
				t.Fatal(err)
			}
			before := map[datatype.AttributeID]any{}
			for _, id := range attrs {
				before[id], _ = s.MatterRead(ctx, id)
			}
			w.refuse.Store(true)
			if err := s.MatterApplySceneValues(ctx, tc.values, 0); !errors.Is(err, errDeviceRefused) {
				t.Fatalf("err = %v, want the device's refusal", err)
			}
			for _, id := range attrs {
				if got, _ := s.MatterRead(ctx, id); got != before[id] {
					t.Errorf("attribute 0x%04X = %v after a refused recall, want %v", id, got, before[id])
				}
			}
		})
	}
}
