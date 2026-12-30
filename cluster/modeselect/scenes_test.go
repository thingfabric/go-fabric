// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package modeselect_test

import (
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modeselect"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSceneRecallTakesTheClosestMode: the mode a scene names, or the
// supported one closest to it, the lower of two as close; nothing for the
// mode the device is in, for a scene without CurrentMode and for a device
// without modes (ModeSelectCluster.cpp:45-58 ClosestSupportedMode, :339-370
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
