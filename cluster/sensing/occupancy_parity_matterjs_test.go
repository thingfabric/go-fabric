// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/occupancy-sensing/OccupancySensingServerTest.ts
// at 2fc8945be on the device kit's server ([sensing.Occupancy]); the
// measurement-projected server's port is
// cluster/measurement:TestOccupancySensingServerParityMatterJS.
package sensing_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	"thingfabric.dev/go-fabric/cluster/sensing"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
)

// TestOccupancySensingServerParityMatterJS ports the describe
// "OccupancySensingServer" (OccupancySensingServerTest.ts:18-55).
func TestOccupancySensingServerParityMatterJS(t *testing.T) {
	// OccupancySensingServerTest.ts:19-23 on
	// OccupancySensingServer.with("Radar") with the type Pir set.
	t.Run("instantiates", func(t *testing.T) {
		o, _ := newOcc(t, sensing.OccupancyConfig{Version: versiontest.Profile(), Features: occdef.FeatureRadar, Clock: newFake()})
		pir := occdef.OccupancySensorTypeEnumPir
		if err := wrapseam.Wrap[occdef.Server](o).Set(context.Background(), occdef.Patch{OccupancySensorType: &pir}); err != nil {
			t.Fatal(err)
		}
	})

	// OccupancySensingServerTest.ts:25-31: without HoldTime its dependents
	// are not served.
	t.Run("chooses correct defaults", func(t *testing.T) {
		o, _ := newOcc(t, sensing.OccupancyConfig{Version: versiontest.Profile(), Features: occdef.FeatureRadar, Clock: newFake()})
		if slices.Contains(o.MatterDescribe().Attributes, occdef.AttrPirUnoccupiedToOccupiedThreshold) {
			t.Error("AttributeList holds PirUnoccupiedToOccupiedThreshold without HoldTime")
		}
		if v, ok := o.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), occdef.AttrPirUnoccupiedToOccupiedThreshold); ok && v != nil {
			t.Errorf("PirUnoccupiedToOccupiedThreshold reads %v, want undefined", v)
		}
	})

	// OccupancySensingServerTest.ts:33-54 on PirOccupancySensing (:15): the
	// host's change of Occupancy emits one OccupancyChanged carrying the new
	// bitmap.
	t.Run("emits OccupancyChanged when occupancy changes and the OccupancyEvent feature is enabled", func(t *testing.T) {
		o, em := newOcc(t, sensing.OccupancyConfig{Version: versiontest.Profile(), Features: occdef.FeaturePassiveInfrared | occdef.FeatureOccupancyEvent, Clock: newFake()})
		if !slices.Contains(o.MatterDescribe().Events, occdef.EventOccupancyChanged) {
			t.Fatalf("EventList %v lacks OccupancyChanged", o.MatterDescribe().Events)
		}
		setOccupied(t, o, true)
		if got := occupancyEvents(em); !slices.Equal(got, []occdef.OccupancyBitmap{occdef.OccupancyOccupied}) {
			t.Errorf("emitted %v, want [occupied]", got)
		}
	})
}
