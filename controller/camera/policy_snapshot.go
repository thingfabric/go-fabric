// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"cmp"
	"math"
	"slices"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
)

// snapshotQuality is the Quality of every SnapshotStreamAllocate, which the
// command makes mandatory (§11.2.8.8). The value is the one in the reference
// SDK, in its camera app and its tests.
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:11-12
// at 0bd06f2.
const snapshotQuality = 90

// snapshotCapability is one SnapshotCapabilities entry.
// requiresHardwareEncoder may be missing on the wire and is false then; the
// reference server does the same.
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

// orderForTarget orders items for a snapshot target, target nil for none.
// Those at least as large as the target, in the sides it states, come first,
// from small to large, and the smaller ones after them, from large to small;
// without a target it is large to small throughout. Too large is no fault, as
// the camera can scale the frame down (§11.2.8.13.3), but it is more work for
// it.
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

// requestedResolution is what CaptureSnapshot is asked for
// (RequestedResolution, §11.2.8.13.2), given a source of size available. That
// is available without a target. With one it is the largest size of the
// source's aspect ratio that goes into the target, up to available; with a
// target that states only a width, the height is the one that goes with it.
// Each side is at least 1, so a source that states a side of 0 is asked for 1
// there, which the camera refuses (review II, R2-P6-doc-2252).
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

// usesHardwareEncoder: RequiresHardwareEncoder counts only beside
// RequiresEncodedPixels (Application Cluster §11.2.6.9.5). Mirrors matterjs-server
// packages/ws-controller/src/camera/snapshotPolicy.ts:73-76 at 0bd06f2.
func usesHardwareEncoder(c snapshotCapability) bool {
	return c.requiresEncodedPixels && c.requiresHardwareEncoder
}

// encodersExhausted reports whether the camera's encoders are all taken,
// maxConcurrentEncoders unset when the camera states none. A video stream
// counts if it is referenced; the reference server's
// IsResourceAvailableForStreamAllocation counts the others as well. The caller
// adds streams the camera has not reported yet. A count that is too low costs
// a refusal and no more, as the result decides only what is tried first.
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

// snapshotSelection is selectSnapshotCapabilities's answer: the capabilities
// to try in order and the best within the caller's bounds, taken before the
// encoder reordering (nil only for a camera without a snapshot capability); or
// unsatisfiable, ReasonCodec or ReasonBounds.
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:96-102
// at 0bd06f2.
type snapshotSelection struct {
	capabilities           []snapshotCapability
	bestWithinCallerBounds *snapshotCapability
	unsatisfiable          IncompatibleReason
}

// isDegradedFrom reports whether a frame is worse than best could have given.
// chosen is the size of the frame itself, since the stream's range says only
// what the camera may pick from. With a target, all sides it states have to be
// too small, by the target's measure and by best's. The other side does not
// count: another stream than best can have another aspect ratio.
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

// chooseSnapshotStreamToFree is the snapshot stream to deallocate for room,
// maxEncodedPixelRate unset when the camera states no budget. Whose streams it
// may choose from is up to the caller: a reference count of 0 does not mean
// unused, since a CaptureSnapshot leaves the count as it is (§11.2.8.10.2) and
// another controller may be sending some. What a stream takes of the pixel
// rate is measured as the reference server does it, frameRate × maxResolution.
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

// guaranteedFrame is the least a capture for target can yield on stream. The
// request is requestedResolution, and the camera should scale down to it, yet
// any native size within the stream's range is a valid answer as well
// (§11.2.8.13.3).
// Mirrors matterjs-server packages/ws-controller/src/camera/snapshotPolicy.ts:148-158
// at 0bd06f2.
func guaranteedFrame(s *allocatedSnapshotStream, target *resolutionTarget) resolution {
	requested := requestedResolution(s.maxResolution, target)
	return resolution{width: min(requested.width, s.minResolution.width), height: min(requested.height, s.minResolution.height)}
}

// snapshotBounds are the caller's snapshot bounds: a zero maxResolution and a
// nil codec or target state none; overlays are what resolveOverlays made of
// the caller's.
type snapshotBounds struct {
	maxResolution resolution
	codec         *csdef.ImageCodecEnum
	overlays      overlayBounds
	target        *resolutionTarget
}

// findAdoptableSnapshotStream is the stream a snapshot can use instead of
// allocating one with the capability best. The stream must be as good: its
// guaranteedFrame is at least as large as what best would yield, in the sides
// the target states or, without a target, in both. isDegradedFrom is then
// false for the frame, whatever it turns out to be. Among several, one that
// exceeds the target by little is preferred.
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

// selectSnapshotCapabilities orders the capabilities a snapshot may allocate
// from. If all encoders seem taken, the capabilities that need one go to the
// end, and the target orders the entries on either side of that split only.
// They are not dropped: encodersExhausted can be behind, and the camera knows
// better.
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
