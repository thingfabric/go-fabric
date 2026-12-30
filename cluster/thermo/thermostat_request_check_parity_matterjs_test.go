// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js
// packages/node/test/behaviors/thermostat/ThermostatBehaviorTest.ts at
// 2fc8945be: describe("SetpointRaiseLower through the interaction layer")
// (:511-551) — the request gate before the handler
// (packages/node/src/node/integration/ProtocolService.ts:664-697 at
// 2fc8945be): a member its conformance disallows only gets a warning and the
// handler refuses it, a value that is none of the enum's does not reach the
// handler. matter.js invokes over the wire of a MockServerNode; the port
// calls the endpoint dispatcher's gate (specserver.CheckRequest) and, when
// it passes, the server's MatterInvoke.

package thermo_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
)

func TestThermostatRequestCheckParityMatterJS(t *testing.T) {
	t.Parallel()
	// raiseLowerOnCoolingThermostat is ThermostatBehaviorTest.ts:512-540: a
	// thermostat with the Cooling feature alone, CoolingOnly and SystemMode
	// Cool.
	raiseLowerOnCoolingThermostat := func(t *testing.T, mode tdef.SetpointRaiseLowerModeEnum) contract.Status {
		t.Helper()
		srv := mustServer(thermo.NewThermostat(thermo.ThermostatConfig{
			Version:                 versiontest.Profile(),
			Features:                tdef.FeatureCooling,
			AbsMinCoolSetpointLimit: 1600,
			AbsMaxCoolSetpointLimit: 3200,
			InitialCoolingSetpoint:  2600,
		}))
		// The request passes the endpoint dispatcher's gate first, as an
		// interaction-layer invoke does: the server's FeatureMap and
		// attributes.
		ctx, req := context.Background(), tdef.SetpointRaiseLowerRequest{Mode: mode, Amount: 5}
		fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC)
		features, _ := fm.(uint32)
		if err := specserver.CheckRequest(ctx, tdef.Definition(versiontest.Profile()), features, tdef.CmdSetpointRaiseLower, req, specserver.LocalRead(srv)); err != nil {
			return specserver.StatusOf(err)
		}
		_, err := srv.MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, req)
		return specserver.StatusOf(err)
	}
	t.Run("SetpointRaiseLower through the interaction layer", func(t *testing.T) {
		t.Parallel()
		t.Run("leaves refusing Heat without the Heating feature to the handler, with INVALID_COMMAND", func(t *testing.T) {
			t.Parallel()
			if got := raiseLowerOnCoolingThermostat(t, tdef.SetpointRaiseLowerModeHeat); got != contract.StatusInvalidCommand {
				t.Errorf("status %v, want INVALID_COMMAND", got)
			}
		})
		t.Run("refuses a mode the enum does not define with CONSTRAINT_ERROR", func(t *testing.T) {
			t.Parallel()
			if got := raiseLowerOnCoolingThermostat(t, tdef.SetpointRaiseLowerModeEnum(3)); got != contract.StatusConstraintError {
				t.Errorf("status %v, want CONSTRAINT_ERROR", got)
			}
		})
	})
}
