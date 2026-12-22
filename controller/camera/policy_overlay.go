// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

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

// overlaySupport is what the camera's feature map says of each overlay: with
// flagOn an allocation must state the field, with flagOff it must not, and
// with flagUnstated, before the map has arrived, either is let through.
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:15-22
// at 0bd06f2.
type overlaySupport struct {
	watermark overlayFlag
	osd       overlayFlag
}

// overlaySelection is resolveOverlays's answer: the overlays to send, or the
// overlay a caller insists on although the camera has no such feature; no
// other stream configuration helps against that.
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:24-27
// at 0bd06f2.
type overlaySelection struct {
	overlays overlayBounds
	// unsupported is the feature the camera does not advertise; 0 when the
	// selection holds.
	unsupported csdef.Feature
}

// featureMapStated reports whether the camera's FeatureMap has arrived:
// matter.js shows an empty map until the device reports it, and a camera has
// at least one of Audio, Video and Snapshot (§11.2.5, O.a+).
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

// resolveOverlays decides the overlay fields of an allocation. Each depends on
// its feature: WatermarkEnabled is mandatory with WMARK and OSDEnabled with
// OSD, and without the feature neither may be sent (§11.2.8.4, §11.2.8.8); the
// reference server's answer to a wrong combination is INVALID_COMMAND. Where
// the camera has the feature and the caller says nothing, off is sent, the
// fallback of §11.2.6.11.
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

// overlaysMatch reports whether a stream carrying carried serves a request
// wanting wanted. A stream of a camera without the feature has no such flag
// (§11.2.6.11, §11.2.6.13), which counts as off.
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
