// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTemperatureControlOrigins is the origin audit of the
// TemperatureControl server: the device's own TemperatureSetpoint is
// OriginHostSet, a SetTemperature OriginCommand, a controller's write of
// the read-only TemperatureSetpoint nothing (the cluster has no writable
// attribute).
func TestTemperatureControlOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		return newTC(t, numberConfig(&setter{}))
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := wrapseam.Wrap[tc.Server](srv).Set(context.Background(), tc.Patch{TemperatureSetpoint: ptr(int16(-1500))}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: ptr(int16(-1700))}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint, int16(-1500)); err == nil {
				tb.Fatal("a write of the read-only TemperatureSetpoint succeeded")
			}
		}},
	)
}
