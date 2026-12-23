// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/overlayPolicy.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
)

// overlayBounds are the overlay flags of a request or a stream. Mirrors
// matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:9-13 at
// 0bd06f2.
type overlayBounds struct {
	watermark overlayFlag
	osd       overlayFlag
}

// overlaySupport is the WMARK and OSD bits of the camera's feature map, with a
// third state for a map not read yet: the camera then has to judge the request
// itself.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:15-22
// at 0bd06f2.
type overlaySupport struct {
	watermark overlayFlag
	osd       overlayFlag
}

// overlaySelection is resolveOverlays's answer. If unsupported is set the
// request cannot be met at all, so the ladder is not worth trying.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:24-27
// at 0bd06f2.
type overlaySelection struct {
	overlays overlayBounds
	// unsupported is the feature the camera does not advertise; 0 when the
	// selection holds.
	unsupported csdef.Feature
}

// featureMapStated tells an unread FeatureMap from a real one, which has at
// least one of these three (§11.2.5, O.a+). matter.js reads as empty before
// the first report.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/devicePolicy.ts:13-19
// at 0bd06f2.
func featureMapStated(features csdef.Feature) bool {
	return features&(csdef.FeatureAudio|csdef.FeatureVideo|csdef.FeatureSnapshot) != 0
}

// supportOf derives the overlay support from the camera's FeatureMap.
// Mirrors matterjs-server packages/ws-controller/src/camera/devicePolicy.ts:30-33
// at 0bd06f2.
func supportOf(features csdef.Feature) overlaySupport {
	if !featureMapStated(features) {
		return overlaySupport{}
	}
	return overlaySupport{
		watermark: flagOf(features&csdef.FeatureWatermark != 0),
		osd:       flagOf(features&csdef.FeatureOnScreenDisplay != 0),
	}
}

// overlayField is the flag sent for one overlay. Mirrors matterjs-server
// packages/ws-controller/src/camera/overlayPolicy.ts:29-34 at 0bd06f2.
func overlayField(stated, supported overlayFlag) overlayFlag {
	switch supported {
	case flagOn:
		if stated == flagUnstated {
			return flagOff
		}
		return stated
	case flagOff:
		// A stated on never reaches here: resolveOverlays refuses it.
		return flagUnstated
	default:
		return stated
	}
}

// resolveOverlays keeps an allocation from failing over WatermarkEnabled and
// OSDEnabled: the reference server refuses the command if one is missing that
// the feature asks for, or there without the feature (§11.2.8.4, §11.2.8.8).
// What the caller left open becomes false (overlayField).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:36-52
// at 0bd06f2.
func resolveOverlays(stated overlayBounds, support overlaySupport) overlaySelection {
	if stated.watermark == flagOn && support.watermark == flagOff {
		return overlaySelection{unsupported: csdef.FeatureWatermark}
	}
	if stated.osd == flagOn && support.osd == flagOff {
		return overlaySelection{unsupported: csdef.FeatureOnScreenDisplay}
	}
	return overlaySelection{overlays: overlayBounds{
		watermark: overlayField(stated.watermark, support.watermark),
		osd:       overlayField(stated.osd, support.osd),
	}}
}

// overlaysMatch tells whether an existing stream can serve the request. A
// caller that stated nothing takes any; a stream that states nothing has the
// overlay off (§11.2.6.11, §11.2.6.13).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:54-64
// at 0bd06f2.
func overlaysMatch(carried, wanted overlayBounds) bool {
	on := func(f overlayFlag) bool { return f == flagOn }
	if wanted.watermark != flagUnstated && on(carried.watermark) != on(wanted.watermark) {
		return false
	}
	if wanted.osd != flagUnstated && on(carried.osd) != on(wanted.osd) {
		return false
	}
	return true
}
