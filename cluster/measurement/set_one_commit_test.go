// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestHeldBooleanStateSetAttributesIsOneCommit: one host set of one attribute is one commit (F-db91886c-10).
func TestHeldBooleanStateSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Features: bsdef.FeatureChangeEvent})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*measurement.HeldBooleanState", srv, map[datatype.AttributeID]any{bsdef.AttrStateValue: true})
}
