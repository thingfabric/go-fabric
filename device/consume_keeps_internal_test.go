// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"testing"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// TestUnconvertibleInitialIsRefused (R2-P6-err-2506): a declared Initial
// value the kit's server cannot take — a negative int, a value beyond the
// attribute's width — is refused by New, not dropped: the self-held
// server's constructor leaves it for the definition's check.
func TestUnconvertibleInitialIsRefused(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func() error{
		"LevelControl OnLevel int -1": func() error {
			_, err := NewDimmableLight(context.Background(), testOptions("on-level"), withInitial(lvldef.ClusterID, map[datatype.AttributeID]any{lvldef.AttrOnLevel: -1}))
			return err
		},
		"LevelControl Options 300": func() error {
			_, err := NewDimmableLight(context.Background(), testOptions("options"), withInitial(lvldef.ClusterID, map[datatype.AttributeID]any{lvldef.AttrOptions: uint64(300)}))
			return err
		},
		"ColorControl ColorTempPhysicalMinMireds 70000": func() error {
			_, err := NewColorTemperatureLight(context.Background(), testOptions("mireds"), withInitial(ccdef.ClusterID, map[datatype.AttributeID]any{ccdef.AttrColorTempPhysicalMinMireds: uint64(70000)}))
			return err
		},
	} {
		if err := build(); !errors.Is(err, ErrConfiguration) {
			t.Errorf("%s: New = %v, want ErrConfiguration", name, err)
		}
	}
}

// TestConsumeKeepsWhatItDoesNotTake (R2-P6-err-2506): consume removes an
// attribute from the Initial only when it takes the value.
func TestConsumeKeepsWhatItDoesNotTake(t *testing.T) {
	t.Parallel()
	initial := map[datatype.AttributeID]any{1: int64(-1), 2: "x", 3: uint64(300), 4: uint64(7)}
	for _, id := range []uint32{1, 2} {
		if _, ok := consume(initial, datatype.AttributeID(id)); ok {
			t.Errorf("consume(%d) took %v", id, initial[datatype.AttributeID(id)])
		}
	}
	if _, ok := consume8(initial, 3); ok {
		t.Error("consume8 took 300")
	}
	if v, ok := consume8(initial, 4); !ok || v != 7 {
		t.Errorf("consume8(7) = %d, %v", v, ok)
	}
	for _, id := range []uint32{1, 2, 3} {
		if _, kept := initial[datatype.AttributeID(id)]; !kept {
			t.Errorf("attribute %d was dropped without being taken", id)
		}
	}
	if _, kept := initial[4]; kept {
		t.Error("attribute 4 was taken but kept")
	}
}
