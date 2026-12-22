// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fan

import (
	"context"
	"testing"

	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
)

// scribbler is a port that changes every value of the patch it is handed.
type scribbler struct{ fandef.StateSource }

func (scribbler) ApplyFanSettings(_ context.Context, p fandef.Patch) error {
	*p.FanMode = fandef.FanModeHigh
	p.PercentSetting.Value, p.PercentSetting.Null = 99, true
	p.SpeedSetting.Value = 99
	return nil
}

// TestPortGetsCopies (review C-G2 N5): the patch a port is handed holds
// copies of the server's resolved settings, so a port that changes it
// does not change what the server reads after the port returned.
func TestPortGetsCopies(t *testing.T) {
	t.Parallel()
	mode := fandef.FanModeLow
	set := settings{FanMode: &mode, PercentSetting: &setting{Value: 30}, SpeedSetting: &setting{Value: 3}}
	if err := (portSource{scribbler{}}).ApplyFanSettings(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	if mode != fandef.FanModeLow || *set.PercentSetting != (setting{Value: 30}) || *set.SpeedSetting != (setting{Value: 3}) {
		t.Errorf("the port changed the server's settings: %v %+v %+v", mode, *set.PercentSetting, *set.SpeedSetting)
	}
}
