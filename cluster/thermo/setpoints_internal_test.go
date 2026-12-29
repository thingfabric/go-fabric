// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/im"
)

// TestCompanionsMovedNamesTheWrittenSetpoint: the re-run after the Sink
// that moves the written setpoint itself is reported with the companions
// (matter.thermostat.sink_companions_moved), and a companion the host
// echoed is not. The re-run cannot move the written setpoint through the
// public API (TestSinkHearsTheValueTheServerStores says why), so the check
// is held here on the function.
func TestCompanionsMovedNamesTheWrittenSetpoint(t *testing.T) {
	t.Parallel()
	st := setpointState{heat: modeSetpoints{occupied: 2500}, cool: modeSetpoints{occupied: 2700}}
	next := setpointState{heat: modeSetpoints{occupied: 2400}, cool: modeSetpoints{occupied: 2700}}
	saw := []tdef.SetpointChange{{AttrID: tdef.AttrOccupiedCoolingSetpoint, Value: 2700}}
	got := companionsMoved(tdef.AttrOccupiedHeatingSetpoint, st, next, saw, nil)
	if len(got) != 1 || got[0] != (tdef.SetpointChange{AttrID: tdef.AttrOccupiedHeatingSetpoint, Value: 2400}) {
		t.Errorf("moved %v, want the written heating setpoint at 2400 alone", got)
	}
	if got := companionsMoved(tdef.AttrOccupiedHeatingSetpoint, st, st, saw, nil); len(got) != 0 {
		t.Errorf("moved %v on an unchanged state, want none", got)
	}
}

// TestSetpointRaiseLowerDeadbandRefusals: when the companion setpoint
// cannot be clamped into its limits, Heat and Cool answer INVALID_COMMAND
// and store nothing — matter.js setpointRaiseLower
// (SetpointRaiseLowerMode.Cool and .Heat, ThermostatServer.ts:447-489 at
// 2fc8945be). The AUTO limit invariants make that state unreachable
// through the server's API, so the limits are set here directly.
func TestSetpointRaiseLowerDeadbandRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		mode  uint8
		amt   int8
		spoil func(*ThermostatServer)
	}{
		{"Heat: cooling companion above MaxCool", 0, 50, func(s *ThermostatServer) { s.setpoints.cool.max = 2600 }},
		{"Cool: heating companion below MinHeat", 1, -20, func(s *ThermostatServer) { s.setpoints.heat.occupied, s.setpoints.heat.min = 2300, 2300 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := mustServer(NewThermostat(DefaultThermostatConfig(versiontest.Profile())))
			c.spoil(s)
			before := s.setpoints
			_, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.CmdSetpointRaiseLower,
				tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeEnum(c.mode), Amount: c.amt})
			var sc im.StatusCodeError
			if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusInvalidCommand {
				t.Fatalf("err %v, want INVALID_COMMAND", err)
			}
			if s.setpoints != before {
				t.Errorf("setpoints moved to %+v", s.setpoints)
			}
		})
	}
}
