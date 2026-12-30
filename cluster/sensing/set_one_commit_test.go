// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sensing_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/sensing"
	def "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetIsOneCommit: one host SetAttributes that changes several
// attributes of a sensing server is one commit — the change listeners
// hear one Change.
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	t.Run("OccupancySensing", func(t *testing.T) {
		t.Parallel()
		o, _ := newOcc(t, sensing.OccupancyConfig{
			Version: versiontest.Profile(),
			Clock:   newFake(), Attributes: holdTimeAttrs, HoldTimeLimits: occLimits(1, 10, 1), HoldTime: ptr[uint16](5),
		})
		paritytest.SetIsOneCommit(t, "*sensing.Occupancy", o, map[datatype.AttributeID]any{
			occdef.AttrOccupancy: occdef.OccupancyOccupied,
			occdef.AttrHoldTime:  uint16(8),
		})
	})
	t.Run("AmbientContextSensing", func(t *testing.T) {
		t.Parallel()
		c := newACS(t, sensing.AmbientContextConfig{
			Version:  versiontest.Profile(),
			Features: def.FeatureHumanActivity, HoldTimeLimits: limits(10, 300, 20), HoldTime: ptr[uint16](20),
			SimultaneousDetectionLimit: 3, AmbientContextTypeSupported: []def.Semtag{haFall}, Clock: newFake(),
		})
		paritytest.SetIsOneCommit(t, "*sensing.AmbientContext", c, map[datatype.AttributeID]any{
			def.AttrHoldTime:                   uint16(30),
			def.AttrSimultaneousDetectionLimit: uint8(4),
		})
	})
}
