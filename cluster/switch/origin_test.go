// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package switchserver

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestSwitchOrigins is the origin audit of the Switch server: the host's
// write of the debounced CurrentPosition (a typed Set) is OriginHostSet, a
// controller's write of the read-only CurrentPosition nothing. No command
// row: the cluster defines no command.
func TestSwitchOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureLatchingSwitch})
		if err != nil {
			tb.Fatal(err)
		}
		return s
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			one := uint8(1)
			if err := wrapseam.Wrap[swdef.Server](srv).Set(context.Background(), swdef.Patch{CurrentPosition: &one}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), swdef.AttrCurrentPosition, uint8(1)); err == nil {
				tb.Fatal("a write of the read-only CurrentPosition succeeded")
			}
		}},
	)
}
