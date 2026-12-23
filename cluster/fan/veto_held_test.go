// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fan_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"

	"thingfabric.dev/go-fabric/datatype"
)

// TestVetoHearsAChangeOnly (R2-P5-apispec-02): a write of every writable
// attribute's held value reaches no veto; a change of each reaches it and
// is refused by it.
func TestVetoHearsAChangeOnly(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := newFull(t, &device{})
	refusal := errors.New("the host says no")
	calls := 0
	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { calls++; return refusal })
	for _, id := range []datatype.AttributeID{fandef.AttrFanMode, fandef.AttrPercentSetting, fandef.AttrSpeedSetting, fandef.AttrRockSetting, fandef.AttrWindSetting, fandef.AttrAirflowDirection} {
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
		if !ok {
			t.Fatalf("0x%04X not served", id)
		}
		var w any
		switch x := v.(type) {
		case uint8:
			w = uint64(x)
		case nil:
			continue
		default:
			t.Fatalf("0x%04X reads %T", id, v)
		}
		if _, err := srv.MatterWrite(ctx, id, w); err != nil {
			t.Errorf("held 0x%04X: %v", id, err)
		}
	}
	if calls != 0 {
		t.Fatalf("held writes reached the veto %d times", calls)
	}
	for _, c := range []struct {
		id uint32
		v  uint64
	}{
		{uint32(fandef.AttrFanMode), uint64(fandef.FanModeHigh)},
		{uint32(fandef.AttrPercentSetting), 55},
		{uint32(fandef.AttrSpeedSetting), 7},
		{uint32(fandef.AttrRockSetting), uint64(fandef.RockRockUpDown)},
		{uint32(fandef.AttrWindSetting), uint64(fandef.WindNaturalWind)},
		{uint32(fandef.AttrAirflowDirection), 1},
	} {
		if _, err := srv.MatterWrite(ctx, datatype.AttributeID(c.id), c.v); !errors.Is(err, refusal) {
			t.Errorf("change of 0x%04X: %v, want the veto", c.id, err)
		}
	}
}
