// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cover_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of the lift's current and
// target position is one commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*cover.WindowCoveringServer", srv, map[datatype.AttributeID]any{
		wcdef.AttrCurrentPositionLiftPercent100ths: uint16(2500),
		wcdef.AttrTargetPositionLiftPercent100ths:  uint16(7500),
	})
}
