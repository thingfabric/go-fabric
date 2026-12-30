// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement_test

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/spec"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// changingOccupancy states a selection that a later call changes.
type changingOccupancy struct{ detectors atomic.Uint32 }

func (*changingOccupancy) MatterBoolValue(_ context.Context) (value, observed bool) {
	return true, true
}

func (*changingOccupancy) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementOccupancy
}

func (c *changingOccupancy) MatterOccupancySelection() contract.OccupancySelection {
	return contract.OccupancySelection{Detectors: contract.OccupancyDetector(c.detectors.Load())} //nolint:gosec // a detector bit
}

// TestOccupancySelectionIsResolvedAtConstruction holds the server's
// FeatureMap to the selection its source stated at construction: the
// FeatureMap is fixed (quality F), and the selection is resolved — and a
// refused one would fail — when the server is built, never at a read.
func TestOccupancySelectionIsResolvedAtConstruction(t *testing.T) {
	t.Parallel()
	src := &changingOccupancy{}
	src.detectors.Store(uint32(occdef.FeatureRadar))
	srv, err := measurement.SourcedOccupancy(versiontest.Profile(), src)
	if err != nil {
		t.Fatal(err)
	}
	src.detectors.Store(uint32(occdef.FeatureVision))
	want := uint32(occdef.FeatureRadar | occdef.FeatureOccupancyEvent)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if v, _ := srv.MatterRead(ctx, spec.AttrFeatureMap); v != want {
		t.Errorf("FeatureMap %v after the source changed its selection, want 0x%X", v, want)
	}
}
