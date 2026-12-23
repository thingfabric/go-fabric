// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"testing"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/internal/changetest"
)

// TestThermostatRepeatTellsNothing: the presets the thermostat holds and the
// schedule it follows, set again, report nothing.
func TestThermostatRepeatTellsNothing(t *testing.T) {
	t.Parallel()
	t.Run("SetPresets", func(t *testing.T) {
		t.Parallel()
		srv := mustNew(t, thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 2000, 2600)}))
		changetest.Repeat(t, srv, func() {
			if err := srv.SetPresets(context.Background(), []tdef.PresetStruct{setpointPreset(1, 2100, 2600)}); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("SetActiveScheduleRequest", func(t *testing.T) {
		t.Parallel()
		srv := newMSCH(t, mschConfig(withSchedules(builtInSchedule(1))))
		changetest.Repeat(t, srv, func() {
			if err := invokeSetActiveSchedule(srv, []byte{1}); err != nil {
				t.Fatal(err)
			}
		})
	})
}
