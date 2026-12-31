// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package threadbr_test

import (
	"context"
	"testing"

	tnd "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestChangesFormAChain: what a refresh finds moved at the border router is told in
// the order of the stores.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	br := newFake()
	move := func(i int) {
		br.set(func(f *fakeBorderRouter) {
			f.enabled, f.name = i%3 != 0, []string{"one", "two"}[i%2]
			f.active = timestamped(uint64(i%50 + 1))
		})
	}
	management, err := threadbr.NewManagement(context.Background(), threadbr.ManagementConfig{Version: versiontest.Profile(), BorderRouter: br})
	mustT(t, err)
	paritytest.ChangesFormAChain(t, "threadbr.ManagementServer", management, 100, func(i int) {
		move(i)
		mustT(t, management.Refresh(t.Context()))
	})
	diagnostics, err := threadbr.NewDiagnostics(context.Background(), threadbr.DiagnosticsConfig{Version: versiontest.Profile(), BorderRouter: br, Features: tnd.FeatureErrorCounts})
	mustT(t, err)
	paritytest.ChangesFormAChain(t, "threadbr.DiagnosticsServer", diagnostics, 100, func(i int) {
		br.set(func(f *fakeBorderRouter) {
			f.active, f.diag = chipDataset, meshDiagnostics()
			f.diag.LeaderData.Weighting, f.diag.Rloc16 = uint8(i%200), uint16(i)
			if i%7 == 0 {
				f.active = nil // reads as not configured
			}
		})
		mustT(t, diagnostics.Refresh(t.Context()))
	})
}
