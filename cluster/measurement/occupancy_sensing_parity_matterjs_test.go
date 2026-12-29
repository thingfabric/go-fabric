// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/occupancy-sensing/OccupancySensingServerTest.ts
// at 2fc8945be on the server the measurement class materialises; the emission of
// OccupancyChanged is bridge:TestOccupancyChangedEvent here and
// cluster/sensing:TestOccupancySensingServerParityMatterJS on the device
// kit's server.
//
// matter.js builds OccupancySensingServer.with("Radar") for the first two
// cases; the materialised server takes the source's detector selection
// (contract.OccupancySelection), so they run on Radar. The defaults case
// asserts the HoldTime-dependent PirUnoccupiedToOccupiedThreshold absent:
// matter.js clears every HoldTime dependent when HoldTime is unset
// (OccupancySensingServer.ts initialize, holdTimeDependencies), and the
// materialised server serves no HoldTime and none of its dependents. The
// third case's PirOccupancySensing (OccupancySensingServerTest.ts:15) is the
// projection's default selection, PassiveInfrared with OccupancyEvent.
package measurement_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/spec"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestOccupancySensingServerParityMatterJS ports the describe
// "OccupancySensingServer" (OccupancySensingServerTest.ts:18-55).
func TestOccupancySensingServerParityMatterJS(t *testing.T) {
	t.Parallel()
	src := radarOccupancy{fakeBool{class: contract.MeasurementOccupancy, val: false, obs: true}}

	// OccupancySensingServerTest.ts:19-23. The endpoint constructs with
	// sensor type Pir (the type a Radar selection leaves at its default);
	// nothing is asserted beyond it.
	t.Run("instantiates", func(t *testing.T) {
		t.Parallel()
		s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), src))
		if v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), occdef.AttrOccupancySensorType); !ok || v != uint8(occdef.OccupancySensorTypeEnumPir) {
			t.Errorf("OccupancySensorType %v, %v, want Pir", v, ok)
		}
	})

	// OccupancySensingServerTest.ts:25-31.
	t.Run("chooses correct defaults", func(t *testing.T) {
		t.Parallel()
		s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), src))
		if slices.Contains(s.MatterDescribe().Attributes, occdef.AttrPirUnoccupiedToOccupiedThreshold) {
			t.Error("AttributeList holds PirUnoccupiedToOccupiedThreshold without HoldTime")
		}
		if v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), occdef.AttrPirUnoccupiedToOccupiedThreshold); ok {
			t.Errorf("PirUnoccupiedToOccupiedThreshold reads %v, want undefined", v)
		}
	})

	// OccupancySensingServerTest.ts:33-54: the default selection is
	// PassiveInfrared with OccupancyEvent, so the server advertises the
	// feature and lists the event it emits on each change
	// (TestSourcedServersEmitOncePerChange).
	t.Run("emits OccupancyChanged when occupancy changes and the OccupancyEvent feature is enabled", func(t *testing.T) {
		t.Parallel()
		s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: false, obs: true}))
		fm, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
		if fm != uint32(occdef.FeaturePassiveInfrared|occdef.FeatureOccupancyEvent) {
			t.Errorf("FeatureMap %v, want PassiveInfrared|OccupancyEvent", fm)
		}
		if !slices.Contains(s.MatterDescribe().Events, occdef.EventOccupancyChanged) {
			t.Errorf("described events %v lack OccupancyChanged", s.MatterDescribe().Events)
		}
	})
}

// radarOccupancy is an occupancy reading of a Radar sensor.
type radarOccupancy struct{ fakeBool }

func (radarOccupancy) MatterOccupancySelection() contract.OccupancySelection {
	return contract.OccupancySelection{Detectors: contract.OccupancyDetectorRadar}
}
