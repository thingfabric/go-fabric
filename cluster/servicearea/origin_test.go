// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package servicearea_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestServiceAreaOrigins is the origin audit of the ServiceArea server:
// the device's own CurrentArea is OriginHostSet, a SelectAreas
// OriginCommand, a controller's write of the read-only SelectedAreas
// nothing (the cluster has no writable attribute).
func TestServiceAreaOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		return newServer(t, vacuum(&device{}))
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := wrapseam.Wrap[sa.Server](srv).Set(context.Background(), sa.Patch{CurrentArea: ptr(spec.ValueOf(uint32(7)))}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{7}}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrSelectedAreas, []uint32{7}); err == nil {
				tb.Fatal("a write of the read-only SelectedAreas succeeded")
			}
		}},
	)
}
