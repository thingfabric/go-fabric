// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/boolean-state/BooleanStateServerTest.ts
// at 2fc8945be, "enables the ChangeEvent feature by default"; the emission
// is bridge:TestBooleanStateChangeEvent and TestSourcedServersEmitOncePerChange.
//
// matter.js adds a ContactSensorDevice and finds the StateChange event on
// its BooleanStateServer, which exists only with the ChangeEvent feature;
// the Go server built for a contact sensor's reading advertises the
// feature in its FeatureMap and describes the StateChange event.
package measurement_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/spec"
	booldef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestBooleanStateServerParityMatterJS ports BooleanStateServerTest.ts:12-17.
func TestBooleanStateServerParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("enables the ChangeEvent feature by default", func(t *testing.T) {
		t.Parallel()
		s := mustServer(measurement.SourcedBooleanState(versiontest.Profile(), fakeBool{class: contract.MeasurementContact, val: false, obs: true}))
		fm, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
		if v, isU32 := fm.(uint32); !ok || !isU32 || v&uint32(booldef.FeatureChangeEvent) == 0 {
			t.Errorf("FeatureMap %v, want ChangeEvent set", fm)
		}
		if !slices.Contains(s.MatterDescribe().Events, booldef.EventStateChange) {
			t.Errorf("described events %v lack StateChange", s.MatterDescribe().Events)
		}
	})
}
