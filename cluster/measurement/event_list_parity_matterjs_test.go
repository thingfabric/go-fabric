// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package measurement_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestPowerServersListNoEvent: PowerSource and ElectricalPowerMeasurement have events in the model,
// and neither server emits one, so each lists none — an event path on them selects nothing.
// matter.js gives a server's cluster type an event only when the selection
// makes it mandatory or the behaviour implements it
// (packages/node/src/node/integration/ProtocolService.ts:532-534,
// packages/node/src/behavior/internal/ClusterDerivation.ts:244-248 at
// 2fc8945be). PowerSource's three events are optional under every feature
// ("[WIRED]", "[BAT]", "[RECHG]",
// packages/model/src/standard/elements/power-source-cluster.element.ts:135,
// :147, :159) and PowerSourceServer emits none
// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:21-63);
// MeasurementPeriodRanges is mandatory with the optional Ranges attribute
// (electrical-power-measurement.element.ts:124, :47), which the server does
// not serve, and ElectricalPowerMeasurementServer emits nothing
// (packages/node/src/behaviors/electrical-power-measurement/ElectricalPowerMeasurementServer.ts:18).
func TestPowerServersListNoEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		srv  contract.ClusterServer
	}{
		{"PowerSource, battery level", mustServer(measurement.NewPowerSource(measurement.PowerSourceConfig{Version: versiontest.Profile(), Supply: measurement.BatteryChargeLevel{Source: fakeBool{val: false, obs: true}}}))},
		{"PowerSource, battery percentage", mustServer(measurement.NewPowerSource(measurement.PowerSourceConfig{Version: versiontest.Profile(), Supply: measurement.BatteryPercentRemaining{Source: fakeFloat{val: 50, obs: true}}}))},
		{"PowerSource, wired", mustServer(measurement.NewPowerSource(measurement.PowerSourceConfig{Version: versiontest.Profile(), Supply: measurement.WiredSupply{Current: contract.WiredCurrentAC}}))},
		{"ElectricalPowerMeasurement", mustServer(measurement.NewElectricalPower(measurement.ElectricalPowerConfig{Version: versiontest.Profile(), Source: fakeFloat{class: contract.MeasurementPower, val: 1500, obs: true}}))},
	} {
		if got := tc.srv.MatterDescribe().Events; len(got) != 0 {
			t.Errorf("%s: lists events %v, want none — the server emits none", tc.name, got)
		}
	}
}
