// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/snapshotPolicy.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"cmp"
	"math"
	"slices"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
)

// snapshotQuality is a fixed number, as no caller has a say in the Quality an
// allocation has to state (§11.2.8.8). It is the reference SDK's.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:11-12
// at 0bd06f2.
const snapshotQuality = 90

// snapshotCapability is one SnapshotCapabilities entry; a missing
// RequiresHardwareEncoder is read as false, like by the reference server.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:14-21
// at 0bd06f2.
type snapshotCapability struct {
	resolution              resolution
	maxFrameRate            int
	imageCodec              csdef.ImageCodecEnum
	requiresEncodedPixels   bool
	requiresHardwareEncoder bool
}

// reachesTarget reports whether r reaches target in every stated
// dimension. Mirrors matterjs-server
// packages/ws-controller/src/camera/snapshotPolicy.ts:31-36 at 0bd06f2.
func reachesTarget(r resolution, target resolutionTarget) bool {
	return (target.width == 0 || r.width >= target.width) && (target.height == 0 || r.height >= target.height)
}

// orderForTarget sorts items by how well they serve the target. The least that
// covers it is best, since scaling down costs the camera work (§11.2.8.13.3);
// one that does not cover it is better the larger it is. nil wants the
// largest.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:38-53
// at 0bd06f2.
func orderForTarget[T any](items []T, resolutionOf func(T) resolution, target *resolutionTarget) []T {
	largestFirst := func(a, b T) int { return cmp.Compare(resolutionOf(b).pixels(), resolutionOf(a).pixels()) }
	if target == nil {
		out := slices.Clone(items)
		slices.SortStableFunc(out, largestFirst)
		return out
	}
	var reaching, short []T
	for _, item := range items {
		if reachesTarget(resolutionOf(item), *target) {
			reaching = append(reaching, item)
		} else {
			short = append(short, item)
		}
	}
	slices.SortStableFunc(reaching, func(a, b T) int { return largestFirst(b, a) })
	slices.SortStableFunc(short, largestFirst)
	return append(reaching, short...)
}

// jsRound is JavaScript's Math.round: halves round up.
func jsRound(v float64) int { return floorInt(v + 0.5) }

// requestedResolution computes CaptureSnapshot's field of that name
// (§11.2.8.13.2): the target cut down to the shape and size of the source,
// since a camera scales down but not up. A target with a width only leaves the
// height to the shape. No side comes out as 0; for a source that states a side
// of 0 it is 1, which the camera refuses (review II, R2-P6-doc-2252).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:55-71
// at 0bd06f2.
func requestedResolution(available resolution, target *resolutionTarget) resolution {
	if target == nil {
		return available
	}
	scale := 1.0
	if target.width != 0 {
		scale = math.Min(scale, float64(target.width)/float64(available.width))
	}
	if target.height != 0 {
		scale = math.Min(scale, float64(target.height)/float64(available.height))
	}
	return resolution{
		width:  max(1, jsRound(float64(available.width)*scale)),
		height: max(1, jsRound(float64(available.height)*scale)),
	}
}

// usesHardwareEncoder needs both flags: a capability without
// RequiresEncodedPixels takes no encoder, whatever its other flag says
// (§11.2.6.9.5).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:73-76
// at 0bd06f2.
func usesHardwareEncoder(c snapshotCapability) bool {
	return c.requiresEncodedPixels && c.requiresHardwareEncoder
}

// encodersExhausted has the snapshot search begin with capabilities that need
// no encoder. A wrong answer changes the order of the attempts, not their
// result. The caller adds the streams that are not reported yet.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:78-94
// at 0bd06f2.
func encodersExhausted(maxConcurrentEncoders ceiling, videoStreams []allocatedVideoStream, snapshotStreams []allocatedSnapshotStream) bool {
	taken := 0
	for _, s := range videoStreams {
		if s.referenceCount > 0 {
			taken++
		}
	}
	for _, s := range snapshotStreams {
		if s.hardwareEncoder {
			taken++
		}
	}
	if !maxConcurrentEncoders.set {
		return taken > 0
	}
	return float64(taken) >= maxConcurrentEncoders.value
}

// snapshotSelection is selectSnapshotCapabilities's answer.
// bestWithinCallerBounds is what isDegradedFrom compares with; unsatisfiable
// is set instead when no capability has the codec or fits the maximum.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:96-102
// at 0bd06f2.
type snapshotSelection struct {
	capabilities           []snapshotCapability
	bestWithinCallerBounds *snapshotCapability
	unsatisfiable          IncompatibleReason
}

// isDegradedFrom tells the host whether its picture, chosen, is a poor one,
// given that best was on offer. A picture that meets the target on one side is
// not poor, for the streams may differ in shape.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:104-123
// at 0bd06f2.
func isDegradedFrom(chosen resolution, best *snapshotCapability, target *resolutionTarget) bool {
	if best == nil {
		return false
	}
	if target == nil {
		return chosen.pixels() < best.resolution.pixels()
	}
	short := func(frame, wanted, available int) bool { return wanted == 0 || frame < min(wanted, available) }
	return short(chosen.width, target.width, best.resolution.width) &&
		short(chosen.height, target.height, best.resolution.height)
}

// chooseSnapshotStreamToFree picks the one whose release brings most: pixel
// rate, counted as frameRate × maxResolution like the reference server, if the
// camera has a budget for it. Do not pass in streams of another controller
// unless they may go: their ReferenceCount is 0 even while pictures are taken
// from them (§11.2.8.10.2).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:125-146
// at 0bd06f2.
func chooseSnapshotStreamToFree(candidates []allocatedSnapshotStream, maxEncodedPixelRate ceiling) *allocatedSnapshotStream {
	freesPixelRate := func(s *allocatedSnapshotStream) bool { return s.encodedPixels && maxEncodedPixelRate.set }
	footprint := func(s *allocatedSnapshotStream) int64 {
		if freesPixelRate(s) {
			return s.maxResolution.pixels() * int64(s.frameRate)
		}
		return 0
	}
	var eligible []*allocatedSnapshotStream
	for i := range candidates {
		s := &candidates[i]
		if s.referenceCount == 0 && (s.hardwareEncoder || freesPixelRate(s)) {
			eligible = append(eligible, s)
		}
	}
	hw := func(s *allocatedSnapshotStream) int {
		if s.hardwareEncoder {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(eligible, func(a, b *allocatedSnapshotStream) int {
		if d := hw(b) - hw(a); d != 0 {
			return d
		}
		if d := cmp.Compare(footprint(b), footprint(a)); d != 0 {
			return d
		}
		return int(a.snapshotStreamID) - int(b.snapshotStreamID)
	})
	if len(eligible) == 0 {
		return nil
	}
	return eligible[0]
}

// guaranteedFrame is the worst answer the camera may give to
// requestedResolution: it need not scale, and every native size the stream
// allows is a valid picture (§11.2.8.13.3).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:148-158
// at 0bd06f2.
func guaranteedFrame(s *allocatedSnapshotStream, target *resolutionTarget) resolution {
	requested := requestedResolution(s.maxResolution, target)
	return resolution{width: min(requested.width, s.minResolution.width), height: min(requested.height, s.minResolution.height)}
}

// snapshotBounds are the caller's bounds, zero or nil for none; overlays must
// have been through resolveOverlays.
type snapshotBounds struct {
	maxResolution resolution
	codec         *csdef.ImageCodecEnum
	overlays      overlayBounds
	target        *resolutionTarget
}

// findAdoptableSnapshotStream saves an allocation if a stream is there whose
// picture is sure to be no worse than best's would be. Sure means by
// guaranteedFrame, not by the stream's maximum; what counts is the target's
// sides, or both when there is no target.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:160-184
// at 0bd06f2.
func findAdoptableSnapshotStream(streams []allocatedSnapshotStream, best snapshotCapability, bounds snapshotBounds) *allocatedSnapshotStream {
	needed := requestedResolution(best.resolution, bounds.target)
	checksWidth := bounds.target == nil || bounds.target.width != 0
	checksHeight := bounds.target == nil || bounds.target.height != 0
	var candidates []*allocatedSnapshotStream
	for i := range streams {
		s := &streams[i]
		switch {
		case bounds.codec != nil && s.imageCodec != *bounds.codec,
			!overlaysMatch(s.overlays, bounds.overlays),
			bounds.maxResolution != (resolution{}) && !s.maxResolution.fitsUnder(bounds.maxResolution):
			continue
		}
		frame := guaranteedFrame(s, bounds.target)
		if (!checksWidth || frame.width >= needed.width) && (!checksHeight || frame.height >= needed.height) {
			candidates = append(candidates, s)
		}
	}
	ordered := orderForTarget(candidates, func(s *allocatedSnapshotStream) resolution { return s.maxResolution }, bounds.target)
	if len(ordered) == 0 {
		return nil
	}
	return ordered[0]
}

// snapshotOptions are selectSnapshotCapabilities's request: a zero
// maxResolution and a nil codec or target state none.
type snapshotOptions struct {
	encodersExhausted bool
	maxResolution     resolution
	codec             *csdef.ImageCodecEnum
	target            *resolutionTarget
}

// selectSnapshotCapabilities makes the list a snapshot works through when it
// has to allocate: filtered by the caller's codec and maximum, sorted for its
// target. With the encoders taken, a capability that does without one is tried
// first, whatever the target says. The others stay in the list for the case
// that an encoder is free after all.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:186-224
// at 0bd06f2.
func selectSnapshotCapabilities(capabilities []snapshotCapability, opts snapshotOptions) snapshotSelection {
	eligible := capabilities
	if opts.codec != nil {
		before := len(eligible)
		eligible = slices.DeleteFunc(slices.Clone(eligible), func(c snapshotCapability) bool { return c.imageCodec != *opts.codec })
		if len(eligible) == 0 && before > 0 {
			return snapshotSelection{unsatisfiable: ReasonCodec}
		}
	}
	if opts.maxResolution != (resolution{}) {
		before := len(eligible)
		eligible = slices.DeleteFunc(slices.Clone(eligible), func(c snapshotCapability) bool {
			return !c.resolution.fitsUnder(opts.maxResolution)
		})
		if len(eligible) == 0 && before > 0 {
			return snapshotSelection{unsatisfiable: ReasonBounds}
		}
	}
	preferred := orderForTarget(eligible, func(c snapshotCapability) resolution { return c.resolution }, opts.target)
	var best *snapshotCapability
	if len(preferred) > 0 {
		b := preferred[0]
		best = &b
	}
	if opts.encodersExhausted {
		free := slices.DeleteFunc(slices.Clone(preferred), usesHardwareEncoder)
		using := slices.DeleteFunc(slices.Clone(preferred), func(c snapshotCapability) bool { return !usesHardwareEncoder(c) })
		return snapshotSelection{capabilities: append(free, using...), bestWithinCallerBounds: best}
	}
	return snapshotSelection{capabilities: preferred, bestWithinCallerBounds: best}
}
