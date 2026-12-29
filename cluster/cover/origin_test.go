// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cover_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestWindowCoveringWriteOrigins is the controller-write row of the
// WindowCovering server's origin audit: a write of Mode reaches the
// change listeners — the host's OnChanged — as Mode, from the write
// (Datasource.ts:1702-1708 at 2fc8945be).
func TestWindowCoveringWriteOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift})
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	},
		spectest.Write(wcdef.AttrMode, uint64(1)), // MotorDirectionReversed
	)
}
