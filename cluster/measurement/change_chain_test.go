// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestChangesFormAChain: StateValue, which emits the event of its change from inside
// the store, is told in the order of the stores.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.ChangesFormAChain(t, "measurement.HeldBooleanState", srv, 200, func(i int) {
		if err := srv.SetAttributes(t.Context(), specbase.Values{bsdef.AttrStateValue: i/2%2 == 0}); err != nil {
			t.Error(err)
		}
	})
}
