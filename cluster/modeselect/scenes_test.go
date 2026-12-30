// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package modeselect_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modeselect"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSceneRecallTakesTheClosestMode: the mode a scene names, or the
// supported one closest to it, the lower of two as close; nothing for the
// mode the device is in, for a scene without CurrentMode and for a device
// without modes (ModeSelectCluster.cpp:45-60 ClosestSupportedMode, :339-374
// ApplyScene at 043d5633).
func TestSceneRecallTakesTheClosestMode(t *testing.T) {
	t.Parallel()
	mode := func(v uint64) map[datatype.AttributeID]uint64 {
		return map[datatype.AttributeID]uint64{msdef.AttrCurrentMode: v}
	}
	for _, c := range []struct {
		name   string
		modes  []uint8
		values map[datatype.AttributeID]uint64
		want   []uint8
	}{
		{"supported", []uint8{8, 2, 4}, mode(4), []uint8{4}},
		{"the lower of two", []uint8{8, 2, 4}, mode(6), []uint8{4}},
		{"the lower, listed last", []uint8{8, 4}, mode(6), []uint8{4}},
		{"above all", []uint8{8, 2, 4}, mode(255), []uint8{8}},
		{"below all", []uint8{8, 2, 4}, mode(0), []uint8{2}},
		{"the current one", []uint8{8, 1, 4}, mode(1), nil},
		{"no CurrentMode", []uint8{8, 1, 4}, nil, nil},
		{"no modes", nil, mode(4), nil},
	} {
		src := &fakeSource{current: 1}
		for _, m := range c.modes {
			src.modes = append(src.modes, msdef.ModeOptionStruct{Mode: m})
		}
		srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Of("1.7"), Source: src}))
		if err := srv.MatterApplySceneValues(t.Context(), c.values, 5000); err != nil || !slices.Equal(src.changed, c.want) {
			t.Errorf("%s: changed to %v, %v; want %v", c.name, src.changed, err, c.want)
		}
	}
}

// TestSceneRecallRefused: the host's refusal is the recall's error, and a
// server without a source has none to ask.
func TestSceneRecallRefused(t *testing.T) {
	t.Parallel()
	values := map[datatype.AttributeID]uint64{msdef.AttrCurrentMode: 4}
	busy := errors.New("busy")
	src := &fakeSource{modes: []msdef.ModeOptionStruct{{Mode: 4}}, changeErr: busy}
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Of("1.7"), Source: src}))
	if err := srv.MatterApplySceneValues(t.Context(), values, 0); !errors.Is(err, busy) {
		t.Errorf("refused: %v, want the host's error", err)
	}
	none := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Of("1.7")}))
	if err := none.MatterApplySceneValues(t.Context(), values, 0); err == nil {
		t.Error("a server without a source recalled a mode")
	}
}

// fakeScenes counts how often the current scene was ended.
type fakeScenes struct{ ended int }

func (f *fakeScenes) MakeAllFabricSceneInfoEntriesInvalid()                   { f.ended++ }
func (f *fakeScenes) StoreGlobalScene(context.Context, datatype.FabricIndex)  {}
func (f *fakeScenes) RecallGlobalScene(context.Context, datatype.FabricIndex) {}

// TestChangeToModeEndsTheCurrentScene: at a version that gives CurrentMode the
// scene quality an accepted ChangeToMode to another mode ends the current
// scene. One to the same mode, one the host refuses and one without a scenes
// port do not, nor does any at the version before.
func TestChangeToModeEndsTheCurrentScene(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		version string
		mode    uint8
		refused error
		removed bool
		ends    bool
		want    int
	}{
		{name: "another mode", version: "1.7", mode: 4, ends: true, want: 1},
		{name: "the same mode", version: "1.7", mode: 1, ends: true},
		{name: "refused", version: "1.7", mode: 4, refused: errors.New("busy"), ends: true},
		{name: "the port removed", version: "1.7", mode: 4, removed: true},
		{name: "no scene quality", version: "1.6", mode: 4},
	} {
		src := &fakeSource{current: 1, modes: []msdef.ModeOptionStruct{{Mode: 1}, {Mode: 4}}, changeErr: c.refused}
		srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Of(c.version), Source: src}))
		sc := &fakeScenes{}
		srv.SetScenes(sc)
		if c.removed {
			srv.SetScenes(nil)
		}
		if got := srv.MatterInvalidatesScenes(); got != c.ends {
			t.Errorf("%s: MatterInvalidatesScenes %v, want %v", c.name, got, c.ends)
		}
		ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
		if _, err := srv.MatterInvoke(ctx, msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: c.mode}); !errors.Is(err, c.refused) {
			t.Errorf("%s: %v, want %v", c.name, err, c.refused)
		}
		if sc.ended != c.want {
			t.Errorf("%s: the scene was ended %d times, want %d", c.name, sc.ended, c.want)
		}
	}
}
