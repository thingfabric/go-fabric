// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fan_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/fan"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// laterFan is a host that applies a write later: its state does not show
// the write when ApplyFanSettings returns. calls counts the setter calls.
type laterFan struct {
	mu    sync.Mutex
	st    fandef.State
	calls int
}

func (l *laterFan) FanState(context.Context) fandef.State {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

func (l *laterFan) ApplyFanSettings(context.Context, fandef.Patch) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return nil
}

// TestFanWriteVerdictIsTheWrittenValueAgainstTheHeldOne pins that a
// write's verdict compares the written value with the one the host holds,
// before the host is called: a value equal to the held one reaches no
// setter and answers unchanged, a different one reaches the setter and
// answers changed — whatever the host's state reads when the setter
// returns. matter.js notes a change, and runs a reactor, only for a value
// that differs from the held one (#noteIfChanged,
// Datasource.ts:1692-1711 at 2fc8945be), and its FanControlServer adds no
// behaviour to a write
// (packages/node/src/behaviors/fan-control/FanControlServer.ts:13-19).
func TestFanWriteVerdictIsTheWrittenValueAgainstTheHeldOne(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	held := fandef.State{
		FanMode: fandef.FanModeLow, PercentSetting: u8(40), SpeedSetting: u8(4),
		RockSetting: fandef.RockRockLeftRight, WindSetting: 0, AirflowDirection: fandef.AirflowDirectionForward,
	}
	for _, tc := range []struct {
		name          string
		attr          datatype.AttributeID
		held, written any
	}{
		{"FanMode", fandef.AttrFanMode, uint64(fandef.FanModeLow), uint64(fandef.FanModeHigh)},
		{"PercentSetting", fandef.AttrPercentSetting, uint64(40), uint64(60)},
		{"SpeedSetting", fandef.AttrSpeedSetting, uint64(4), uint64(6)},
		{"RockSetting", fandef.AttrRockSetting, uint64(fandef.RockRockLeftRight), uint64(fandef.RockRockUpDown)},
		{"WindSetting", fandef.AttrWindSetting, uint64(0), uint64(fandef.WindNaturalWind)},
		{"AirflowDirection", fandef.AttrAirflowDirection, uint64(fandef.AirflowDirectionForward), uint64(fandef.AirflowDirectionReverse)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := &laterFan{st: held}
			srv, err := fan.New(fan.Config{
				Version: versiontest.Profile(),
				Source:  host, Features: allFeatures, Sequence: fandef.FanModeSequenceOffLowMedHighAuto,
				SpeedMax: 10, RockSupport: fandef.RockRockLeftRight | fandef.RockRockUpDown, WindSupport: fandef.WindNaturalWind,
			})
			if err != nil {
				t.Fatal(err)
			}
			v0 := srv.MatterDataVersion()
			if changedIDs, err := srv.MatterWrite(ctx, tc.attr, tc.held); err != nil || (len(changedIDs) > 0) || host.calls != 0 || srv.MatterDataVersion() != v0 {
				t.Errorf("the held %v: changed %v, %v, setter calls %d, DataVersion %d → %d; want unchanged, no call, no advance",
					tc.held, (len(changedIDs) > 0), err, host.calls, v0, srv.MatterDataVersion())
			}
			if changedIDs, err := srv.MatterWrite(ctx, tc.attr, tc.written); err != nil || len(changedIDs) == 0 || host.calls != 1 || srv.MatterDataVersion() != v0+1 {
				t.Errorf("%v over the held %v: changed %v, %v, setter calls %d, DataVersion %d → %d; want changed, one call, one advance",
					tc.written, tc.held, (len(changedIDs) > 0), err, host.calls, v0, srv.MatterDataVersion())
			}
		})
	}
}

// TestFanWriteCommitNamesTheSiblings: a write names the attributes it
// changed — the written one, and each sibling the coupling rules hand the
// host whose value differs from the held one — and advances the version
// once; the held value names nothing. Mirrors matter.js: a commit names a
// property only when its value differs and advances once
// (Datasource.ts:1692-1697, :1672-1673, :1527 at 2fc8945be).
func TestFanWriteCommitNamesTheSiblings(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range []struct {
		name    string
		held    fandef.State
		attr    datatype.AttributeID
		written any
		want    []datatype.AttributeID
	}{
		{
			"FanMode Off moves both settings",
			fandef.State{FanMode: fandef.FanModeLow, PercentSetting: u8(40), SpeedSetting: u8(4)},
			fandef.AttrFanMode, uint64(fandef.FanModeOff),
			[]datatype.AttributeID{fandef.AttrFanMode, fandef.AttrPercentSetting, fandef.AttrSpeedSetting},
		},
		{
			"PercentSetting moves SpeedSetting",
			fandef.State{FanMode: fandef.FanModeLow, PercentSetting: u8(40), SpeedSetting: u8(4)},
			fandef.AttrPercentSetting, uint64(60),
			[]datatype.AttributeID{fandef.AttrPercentSetting, fandef.AttrSpeedSetting},
		},
		{
			"a sibling already there is not named",
			fandef.State{FanMode: fandef.FanModeLow, PercentSetting: u8(40), SpeedSetting: u8(6)},
			fandef.AttrPercentSetting, uint64(60),
			[]datatype.AttributeID{fandef.AttrPercentSetting},
		},
		{
			"SpeedSetting 0 moves FanMode and PercentSetting",
			fandef.State{FanMode: fandef.FanModeLow, PercentSetting: u8(40), SpeedSetting: u8(4)},
			fandef.AttrSpeedSetting, uint64(0),
			[]datatype.AttributeID{fandef.AttrSpeedSetting, fandef.AttrFanMode, fandef.AttrPercentSetting},
		},
		{
			"the held value",
			fandef.State{FanMode: fandef.FanModeLow, PercentSetting: u8(40), SpeedSetting: u8(4)},
			fandef.AttrPercentSetting, uint64(40), nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, err := fan.New(fan.Config{
				Version: versiontest.Profile(),
				Source:  &laterFan{st: tc.held}, Features: allFeatures, Sequence: fandef.FanModeSequenceOffLowMedHighAuto, SpeedMax: 10,
				RockSupport: fandef.RockRockLeftRight | fandef.RockRockUpDown, WindSupport: fandef.WindNaturalWind,
			})
			if err != nil {
				t.Fatal(err)
			}
			v0 := srv.MatterDataVersion()
			got, err := srv.MatterWrite(ctx, tc.attr, tc.written)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("named %v, want %v", got, tc.want)
			}
			advance := uint32(0)
			if len(tc.want) > 0 {
				advance = 1
			}
			if srv.MatterDataVersion() != v0+datatype.DataVersion(advance) {
				t.Errorf("version %d → %d, want +%d", v0, srv.MatterDataVersion(), advance)
			}
		})
	}
}
