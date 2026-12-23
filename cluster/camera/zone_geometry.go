// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/zone-management/TwoDCartesianGeometry.ts (matter.js) — pin lifts are followed function by function.

package camera

import (
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
)

// The zone polygon rules, a port of matter.js
// packages/node/src/behaviors/zone-management/TwoDCartesianGeometry.ts at
// effbe2151. connectedhomeip's ZoneGeometry (zone-geometry.h:59-198 at
// 043d5633) states the same rules.

// orientation is the turn from q to r seen from p: 1 one way, -1 the other, 0
// when the three points are on one line, in any order. Mirrors matter.js TwoDCartesianGeometry.ts:63-69 at effbe2151.
func orientation(p, q, r zmdef.TwoDCartesianVertexStruct) int {
	v := (int64(q.X)-int64(p.X))*(int64(r.Y)-int64(p.Y)) - (int64(q.Y)-int64(p.Y))*(int64(r.X)-int64(p.X))
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

// onSegment is only for an r with orientation(p, q, r) 0, for which the
// ranges of X and Y decide. Mirrors matter.js TwoDCartesianGeometry.ts:71-78
// at effbe2151.
func onSegment(p, q, r zmdef.TwoDCartesianVertexStruct) bool {
	return r.X >= min(p.X, q.X) && r.X <= max(p.X, q.X) && r.Y >= min(p.Y, q.Y) && r.Y <= max(p.Y, q.Y)
}

// segmentsIntersect reports whether p1q1 and p2q2 share a point. Mirrors
// matter.js TwoDCartesianGeometry.ts:80-96 at effbe2151.
func segmentsIntersect(p1, q1, p2, q2 zmdef.TwoDCartesianVertexStruct) bool {
	o1, o2 := orientation(p1, q1, p2), orientation(p1, q1, q2)
	o3, o4 := orientation(p2, q2, p1), orientation(p2, q2, q1)
	if o1 != o2 && o3 != o4 {
		return true
	}
	return o1 == 0 && onSegment(p1, q1, p2) || o2 == 0 && onSegment(p1, q1, q2) ||
		o3 == 0 && onSegment(p2, q2, p1) || o4 == 0 && onSegment(p2, q2, q1)
}

// ZoneSelfIntersecting reports whether vertices are no polygon a zone may
// have. Duplicates come first; three distinct vertices then need an area, and
// more need every two edges apart that do not follow each other. Mirrors
// matter.js TwoDCartesianGeometry.ts:24-60 at effbe2151 (isSelfIntersecting).
func ZoneSelfIntersecting(vertices []zmdef.TwoDCartesianVertexStruct) bool {
	seen := make(map[zmdef.TwoDCartesianVertexStruct]bool, len(vertices))
	for _, v := range vertices {
		if seen[v] {
			return true
		}
		seen[v] = true
	}
	n := len(vertices)
	if n == 3 {
		return orientation(vertices[0], vertices[1], vertices[2]) == 0
	}
	for first := 0; first+1 < n; first++ {
		// Edge n-1 follows edge 0 again.
		end := n
		if first == 0 {
			end = n - 1
		}
		for second := first + 2; second < end; second++ {
			if segmentsIntersect(vertices[first], vertices[first+1], vertices[second], vertices[(second+1)%n]) {
				return true
			}
		}
	}
	return false
}
