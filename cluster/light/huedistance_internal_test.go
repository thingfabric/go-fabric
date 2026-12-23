// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light

import (
	"testing"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
)

// TestHueDistanceByDirection pins matter.js ColorControlServer
// #getHueDistanceByDirection (ColorControlServer.ts:1720-1746 at
// effbe2151) for the four directions, on a wheel of 255 hues.
func TestHueDistanceByDirection(t *testing.T) {
	const maxHue = 254
	for _, tc := range []struct {
		current, target float64
		dir             ccdef.DirectionEnum
		want            float64
	}{
		{128, 129, ccdef.DirectionUp, 1},
		{128, 129, ccdef.DirectionDown, -254},
		{128, 129, ccdef.DirectionShortest, 1},
		{128, 129, ccdef.DirectionLongest, -254},
		{200, 10, ccdef.DirectionUp, 65},
		{200, 10, ccdef.DirectionDown, -190},
		{200, 10, ccdef.DirectionShortest, 65},
		{200, 10, ccdef.DirectionLongest, -190},
		{10, 200, ccdef.DirectionShortest, -65},
		{10, 200, ccdef.DirectionLongest, 190},
		{50, 50, ccdef.DirectionUp, 0}, // an equal hue is no distance
		{50, 50, 9, 0},                 // unknown direction
	} {
		if got := hueDistance(tc.current, tc.target, tc.dir, maxHue); got != tc.want {
			t.Errorf("hueDistance(%v, %v, %v) = %v, want %v", tc.current, tc.target, tc.dir, got, tc.want)
		}
	}
}
