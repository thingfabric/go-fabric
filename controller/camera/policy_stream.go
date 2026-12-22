// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
)

// defaultMaxBitRate is the bit rate a window starts from when the caller
// states no max_bit_rate. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:27 at 0bd06f2.
const defaultMaxBitRate = 8000000

// rateDistortionPoint is one RateDistortionTradeOffPoints entry. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:34-38 at
// 0bd06f2.
type rateDistortionPoint struct {
	codec      csdef.VideoCodecEnum
	resolution resolution
	minBitRate int
}

// videoCapabilities are what the camera states about its video. minViewport
// is the zero resolution when the camera states none. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:40-46 at
// 0bd06f2.
type videoCapabilities struct {
	sensor               resolution
	maxFrameRate         int
	minViewport          resolution
	rateDistortionPoints []rateDistortionPoint
	maxNetworkBandwidth  ceiling
}

// videoRangeBounds are a caller's video bounds. The controller keeps to every
// field that is stated and chooses the zero ones itself (the command boundary
// admits no 0).
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:48-56
// at 0bd06f2.
type videoRangeBounds struct {
	minResolution resolution
	maxResolution resolution
	minFrameRate  int
	maxFrameRate  int
	minBitRate    int
	maxBitRate    int
}

// videoHints are a caller's video request; matterjs-server's hints also
// carry the codec names the caller accepts, which the stream manager
// (phase 37 wave C) reads. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:58-60 at 0bd06f2.
type videoHints struct {
	videoRangeBounds
	overlays overlayBounds
}

// videoCallerBounds are the bounds that hold on all rungs of the ladder: those
// of the caller and, as limits, what the offer can decode of the resolved
// codec.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:62-66
// at 0bd06f2.
type videoCallerBounds struct {
	videoRangeBounds
	limits   selectedVideoCodecLimits
	overlays overlayBounds
}

// newVideoCallerBounds is the caller bounds of hints, nil for none. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:68-79 at
// 0bd06f2.
func newVideoCallerBounds(limits selectedVideoCodecLimits, hints *videoHints) videoCallerBounds {
	b := videoCallerBounds{limits: limits}
	if hints != nil {
		b.videoRangeBounds = hints.videoRangeBounds
		b.overlays = hints.overlays
	}
	return b
}

// videoEnvelopeArgs are computeVideoEnvelope's inputs; overlays come out of
// resolveOverlays, not from the caller directly.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:96-102
// at 0bd06f2.
type videoEnvelopeArgs struct {
	capabilities videoCapabilities
	limits       selectedVideoCodecLimits
	hints        *videoHints
	overlays     overlayBounds
}

// floorInt is v rounded down to an int, saturating: the policies' numbers
// are JavaScript numbers in matterjs-server, which a Go int carries once
// they are whole. NaN — a 0x0 resolution under a max-mbps of 0 is 0/0 —
// is 0 on every platform, where Go's conversion of it is
// implementation-defined (review II, R2-P1-cam-a-03).
func floorInt(v float64) int {
	switch {
	case math.IsNaN(v):
		return 0
	case v >= math.MaxInt:
		return math.MaxInt
	case v <= math.MinInt:
		return math.MinInt
	default:
		return int(math.Floor(v))
	}
}

// scaleToPixels makes a size smaller until it has no more than the given
// pixels. The aspect ratio stays, and both sides are even, as encoders need
// it.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:108-114
// at 0bd06f2.
func scaleToPixels(r resolution, maxPixels float64) resolution {
	if float64(r.pixels()) <= maxPixels {
		return r
	}
	factor := math.Sqrt(maxPixels / float64(r.pixels()))
	even := func(v int) int { return max(2, floorInt(float64(v)*factor/2)*2) }
	return resolution{width: even(r.width), height: even(r.height)}
}

// clampDown keeps r under ceiling on each side; VideoStreamAllocate checks
// width and height separately. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:116-122 at 0bd06f2.
func clampDown(r, ceiling resolution) resolution {
	return resolution{width: min(r.width, ceiling.width), height: min(r.height, ceiling.height)}
}

// clampUp keeps r above floor on each side. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:124-129 at 0bd06f2.
func clampUp(r, floor resolution) resolution {
	return resolution{width: max(r.width, floor.width), height: max(r.height, floor.height)}
}

// offerFrameRateCeiling is the offer's frame rate ceiling at r, ok false when
// the offer states none. A window asks for whole frames per second, so H.265's
// fractional max-fps is rounded, and always down, to 0 if need be: more than
// the ceiling the peer cannot decode.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:135-143
// at 0bd06f2.
func offerFrameRateCeiling(limits videoCodecLimits, r resolution) (int, bool) {
	var ceilings []float64
	if limits.maxPixelsPerSecond.set {
		ceilings = append(ceilings, math.Floor(limits.maxPixelsPerSecond.value/float64(r.pixels())))
	}
	if limits.maxFrameRate.set {
		ceilings = append(ceilings, limits.maxFrameRate.value)
	}
	if len(ceilings) == 0 {
		return 0, false
	}
	return floorInt(slices.Min(ceilings)), true
}

// videoPlan is the window to ask first, with what it takes to make the next
// ones. In each window the minimum and maximum frame rate are the same; which
// rate goes with which frame size is planFrameRate's to say.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:145-174
// at 0bd06f2.
type videoPlan struct {
	envelope videoEnvelope
	// frameRateFloor is where lowering the frame rate ends: at the caller's
	// min_frame_rate, without one at 1.
	frameRateFloor int
	// frameRateCeiling is the lower of maxFps and the caller's max_frame_rate;
	// defaultMaxFrameRate takes the place of a missing one.
	frameRateCeiling int
	// allowedFrameRate is the upper limit at the envelope's size, by the
	// camera, the offer and the caller. defaultMaxFrameRate is not in it: that
	// is for new streams, and one already running faster can be reused.
	allowedFrameRate int
	// limits are the offer's; they lower the frame rate further, depending on
	// the frame size.
	limits videoCodecLimits
	// bitRatePoints are the codec's trade-off points, from which
	// planBitRateFloor takes the least bit rate for a window. There are none
	// if the caller has a min_bit_rate, as that applies to all windows.
	bitRatePoints []rateDistortionPoint
	// certificationWindow is the last rung, nil without one
	// (certificationWindowOf).
	certificationWindow *videoEnvelope
}

// certificationMinFrameRate is the least frame rate in a request of the CSA's
// camera certification scripts.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:176-177
// at 0bd06f2.
const certificationMinFrameRate = 30

// certificationWindowOf is a window like that of the CSA's certification
// scripts (TC_AVSM, reference camera-controller): all resolutions, 30 frames
// per second and more, and one bit rate, that of the codec's first trade-off
// point. A camera that passed them has accepted it, which makes it a good last
// attempt. It is cut to fit into envelope; for the bit rate only minBitRate
// and maxBitRate apply, the bounds of the caller and the offer.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:179-198
// at 0bd06f2.
func certificationWindowOf(envelope videoEnvelope, frameRateFloor int, point *rateDistortionPoint, minBitRate, maxBitRate float64) *videoEnvelope {
	if point == nil {
		return nil
	}
	if float64(point.minBitRate) < minBitRate || float64(point.minBitRate) > maxBitRate {
		return nil
	}
	minFrameRate := max(certificationMinFrameRate, frameRateFloor)
	if minFrameRate > envelope.maxFrameRate {
		return nil
	}
	w := envelope
	w.minFrameRate, w.minBitRate, w.maxBitRate = minFrameRate, point.minBitRate, point.minBitRate
	return &w
}

// planFrameRate is the upper limit of the frame rate for size r; it can rise
// as r falls, because the offer then decodes more frames in the same time.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:200-204
// at 0bd06f2.
func planFrameRate(plan *videoPlan, r resolution) int {
	if offer, ok := offerFrameRateCeiling(plan.limits, r); ok {
		return min(plan.frameRateCeiling, offer)
	}
	return plan.frameRateCeiling
}

// bitRateFloor is the least bit rate for size r, by the trade-off points
// (§11.2.6.8): that of the largest point not above r. If r is smaller than all
// points, it is the lowest of their rates, because the rate of a larger size
// could be more than the camera has for r. If the result is above maxBitRate,
// there is no floor (ok false); otherwise the window would have a single bit
// rate.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:206-227
// at 0bd06f2.
func bitRateFloor(points []rateDistortionPoint, r resolution, maxBitRate int) (int, bool) {
	var applicable *rateDistortionPoint
	for i := range points {
		p := &points[i]
		// The first of the largest points that fit, as a stable sort by
		// size, largest first, then [0] picks it.
		if p.resolution.fitsUnder(r) && (applicable == nil || p.resolution.pixels() > applicable.resolution.pixels()) {
			applicable = p
		}
	}
	floor, found := 0, false
	if applicable != nil {
		floor, found = applicable.minBitRate, true
	} else {
		for _, p := range points {
			if !found || p.minBitRate < floor {
				floor, found = p.minBitRate, true
			}
		}
	}
	if !found || floor > maxBitRate {
		return 0, false
	}
	return floor, true
}

// planBitRateFloor is the least bit rate of a window up to maxResolution. It
// comes from the trade-off points, and from the plan where they have no
// answer: with a min_bit_rate of the caller, for a camera without points, or
// when the point's rate is higher than the one the plan starts at.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:229-236
// at 0bd06f2.
func planBitRateFloor(plan *videoPlan, r resolution) int {
	if floor, ok := bitRateFloor(plan.bitRatePoints, r, plan.envelope.maxBitRate); ok {
		return floor
	}
	return plan.envelope.minBitRate
}

// videoSelection is computeVideoEnvelope's answer: a plan, or the caller bound
// no window can meet, whose limit is what was left after the sensor, the offer
// and the caller each lowered it.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:238-246
// at 0bd06f2.
type videoSelection struct {
	plan *videoPlan
	// unsatisfiable is set when plan is nil.
	unsatisfiable *IncompatibleBound
}

// computeVideoEnvelope is the largest window within what the camera produces
// and the offer decodes. For the resolution and the bit rate it has a range,
// in which the camera can move (§11.2.1.2.2). For the frame rate it has a
// single value, since a camera may have a floor that it does not state, and
// refuses ranges that go below it: the highest within the caller's bounds, or
// up to defaultMaxFrameRate if the caller has no ceiling. A floor of the
// caller that cannot be met is an error; one the controller derived, from the
// camera's minimum viewport or a trade-off point, is lowered.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:252-371
// at 0bd06f2.
func computeVideoEnvelope(args videoEnvelopeArgs) videoSelection {
	caps, limits := args.capabilities, args.limits
	var hints videoHints
	if args.hints != nil {
		hints = *args.hints
	}
	allowedFrameRate, frameRateCeiling := callerFrameRates(caps.maxFrameRate, &hints)

	// The caller's ceiling comes first: it can cut one side, and a size scaled
	// to the offer's pixels before that would end up smaller than it has to
	// be.
	maxResolution := caps.sensor
	if hints.maxResolution != (resolution{}) {
		maxResolution = clampDown(maxResolution, hints.maxResolution)
	}
	if limits.maxPixels.set {
		maxResolution = scaleToPixels(maxResolution, limits.maxPixels.value)
	}
	if limits.maxPixelsPerSecond.set {
		// No rate is below 1 fps, so a frame can have no more pixels than the
		// camera encodes in a second.
		maxResolution = scaleToPixels(maxResolution, limits.maxPixelsPerSecond.value)
	}
	underOffer := func(rate int) int {
		if offer, ok := offerFrameRateCeiling(limits.videoCodecLimits, maxResolution); ok {
			return min(rate, offer)
		}
		return rate
	}
	maxFrameRate := underOffer(frameRateCeiling)
	allowedFrameRateAtSize := underOffer(allowedFrameRate)

	if hints.minResolution != (resolution{}) && !hints.minResolution.fitsUnder(maxResolution) {
		return videoSelection{unsatisfiable: &IncompatibleBound{Field: BoundMinResolution, Requested: hints.minResolution.String(), Limit: maxResolution.String()}}
	}
	if hints.minFrameRate != 0 && hints.minFrameRate > maxFrameRate {
		return videoSelection{unsatisfiable: &IncompatibleBound{Field: BoundMinFrameRate, Requested: strconv.Itoa(hints.minFrameRate), Limit: strconv.Itoa(maxFrameRate)}}
	}

	var codecPoints []rateDistortionPoint
	for _, p := range caps.rateDistortionPoints {
		if p.codec == limits.codec {
			codecPoints = append(codecPoints, p)
		}
	}
	minResolution := minResolutionOf(caps, codecPoints, maxResolution, hints.minResolution)
	minBitRate, maxBitRate, bound := bitRatesOf(caps, limits, &hints, codecPoints, maxResolution)
	if bound != nil {
		return videoSelection{unsatisfiable: bound}
	}

	envelope := videoEnvelope{
		overlays:         args.overlays,
		codec:            limits.codec,
		minResolution:    minResolution,
		maxResolution:    maxResolution,
		minFrameRate:     maxFrameRate,
		maxFrameRate:     maxFrameRate,
		minBitRate:       minBitRate,
		maxBitRate:       maxBitRate,
		keyFrameInterval: keyFrameIntervalMS,
	}
	frameRateFloor := hints.minFrameRate
	if frameRateFloor == 0 {
		frameRateFloor = min(1, maxFrameRate)
	}
	plan := &videoPlan{
		envelope:         envelope,
		frameRateFloor:   frameRateFloor,
		frameRateCeiling: frameRateCeiling,
		allowedFrameRate: allowedFrameRateAtSize,
		limits:           limits.videoCodecLimits,
	}
	if hints.minBitRate == 0 {
		plan.bitRatePoints = codecPoints
	}
	plan.certificationWindow = planCertificationWindow(envelope, allowedFrameRateAtSize, frameRateFloor, codecPoints, limits, &hints)
	return videoSelection{plan: plan}
}

// callerFrameRates are the highest rate the camera and the caller allow and
// the plan's frame rate ceiling: the caller's max_frame_rate, or without
// one at most defaultMaxFrameRate (raised to the caller's min_frame_rate).
// Part of computeVideoEnvelope (matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:263-271 at 0bd06f2).
func callerFrameRates(cameraMax int, hints *videoHints) (allowed, ceiling int) {
	if hints.maxFrameRate != 0 {
		allowed = min(cameraMax, hints.maxFrameRate)
		return allowed, allowed
	}
	return cameraMax, min(cameraMax, max(defaultMaxFrameRate, hints.minFrameRate))
}

// minResolutionOf is the window's floor: the viewport minimum, else the
// smallest trade-off point, else the ceiling, clamped under the ceiling and
// raised to the caller's floor: a part of the envelope computation, as
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:307-316
// at 0bd06f2 has it.
func minResolutionOf(caps videoCapabilities, codecPoints []rateDistortionPoint, maxResolution, callerFloor resolution) resolution {
	derivedFloor := maxResolution
	switch {
	case caps.minViewport != (resolution{}):
		derivedFloor = caps.minViewport
	case len(codecPoints) > 0:
		derivedFloor = smallestPointResolution(codecPoints)
	}
	derivedFloor = clampDown(derivedFloor, maxResolution)
	if callerFloor != (resolution{}) {
		return clampUp(derivedFloor, callerFloor)
	}
	return derivedFloor
}

// bitRatesOf is the window's bit rate range, or the caller floor above every
// stated ceiling. MaxNetworkBandwidth can make the start lower than the
// default, never higher: it is about the network and says nothing of the
// encoder. To start higher takes a floor or a ceiling of the caller's. It is a
// part of the envelope computation, as
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:318-334 at
// 0bd06f2 has it.
func bitRatesOf(caps videoCapabilities, limits selectedVideoCodecLimits, hints *videoHints, codecPoints []rateDistortionPoint, maxResolution resolution) (minBitRate, maxBitRate int, bound *IncompatibleBound) {
	bitRateCeiling := ceiling{}
	if hints.maxBitRate != 0 {
		bitRateCeiling = stated(float64(hints.maxBitRate))
	}
	bitRateCeiling = bitRateCeiling.tighter(limits.maxBitRate).tighter(caps.maxNetworkBandwidth)
	if hints.minBitRate != 0 && bitRateCeiling.set && float64(hints.minBitRate) > bitRateCeiling.value {
		return 0, 0, &IncompatibleBound{Field: BoundMinBitRate, Requested: strconv.Itoa(hints.minBitRate), Limit: formatNumber(bitRateCeiling.value)}
	}
	start := float64(defaultMaxBitRate)
	if bitRateCeiling.set {
		start = bitRateCeiling.value
	}
	if hints.maxBitRate == 0 {
		start = math.Min(start, defaultMaxBitRate)
	}
	maxBitRate = max(floorInt(start), hints.minBitRate)
	minBitRate = hints.minBitRate
	if minBitRate == 0 {
		minBitRate = 1
		if floor, ok := bitRateFloor(codecPoints, maxResolution, maxBitRate); ok {
			minBitRate = floor
		}
	}
	return minBitRate, maxBitRate, nil
}

// planCertificationWindow is the plan's last rung. Its frame rate is a range,
// whose upper end is allowedFrameRate and not the default, as the camera picks
// the rate itself; its bit rate is held against the caller's and the offer's
// bounds. It is a part of the envelope computation, as
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:356-368 at
// 0bd06f2 has it.
func planCertificationWindow(envelope videoEnvelope, allowedFrameRate, frameRateFloor int, codecPoints []rateDistortionPoint, limits selectedVideoCodecLimits, hints *videoHints) *videoEnvelope {
	certificationRange := envelope
	certificationRange.maxFrameRate = allowedFrameRate
	var firstPoint *rateDistortionPoint
	if len(codecPoints) > 0 {
		firstPoint = &codecPoints[0]
	}
	maxBitRate := math.Inf(1)
	if hints.maxBitRate != 0 {
		maxBitRate = float64(hints.maxBitRate)
	}
	if limits.maxBitRate.set {
		maxBitRate = math.Min(maxBitRate, limits.maxBitRate.value)
	}
	return certificationWindowOf(certificationRange, frameRateFloor, firstPoint, float64(hints.minBitRate), maxBitRate)
}

// smallestPointResolution is the smallest trade-off point's resolution, the
// first of equals.
func smallestPointResolution(points []rateDistortionPoint) resolution {
	smallest := points[0].resolution
	for _, p := range points[1:] {
		if p.resolution.pixels() < smallest.pixels() {
			smallest = p.resolution
		}
	}
	return smallest
}

// formatNumber spells a number as JavaScript's String does for the values
// a bound can carry: whole numbers without a fraction.
func formatNumber(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e21 {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// withFrameRate is env with rate as minimum and maximum, for the cameras with
// an unstated frame rate floor.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:373-376
// at 0bd06f2.
func withFrameRate(env videoEnvelope, frameRate int) videoEnvelope {
	env.minFrameRate, env.maxFrameRate = frameRate, frameRate
	return env
}

// halveResolution divides width and height by 2, the step encoders make from
// one size to the next; a side that would fall below floor stays at it.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:378-384
// at 0bd06f2.
func halveResolution(r, floor resolution) resolution {
	return clampUp(scaleToPixels(r, float64(r.pixels())/4), floor)
}

// sameVideoEnvelope compares two windows of a search. It looks at the fields
// in which these differ, and at the ranges only the certification window has.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:386-396
// at 0bd06f2.
func sameVideoEnvelope(a, b videoEnvelope) bool {
	return a.minBitRate == b.minBitRate &&
		a.maxBitRate == b.maxBitRate &&
		a.minFrameRate == b.minFrameRate &&
		a.maxFrameRate == b.maxFrameRate &&
		a.maxResolution == b.maxResolution
}

// videoPixelRateBudget is the camera's encoded-pixel budget and the streams
// that spend it; maxEncodedPixelRate unset when the camera states none.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:402-406
// at 0bd06f2.
type videoPixelRateBudget struct {
	maxEncodedPixelRate ceiling
	videoStreams        []allocatedVideoStream
	snapshotStreams     []allocatedSnapshotStream
}

// encodedPixelRate is the share of MaxEncodedPixelRate (§11.2.7.2) a stream of
// this window takes.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:398-411
// at 0bd06f2.
func encodedPixelRate(window videoEnvelope) int64 {
	return window.maxResolution.pixels() * int64(window.maxFrameRate)
}

// freeEncodedPixelRate is the part of MaxEncodedPixelRate the camera's streams
// leave; ok is false if the camera states none. How much a stream takes is not
// in the specification. This is the formula of the reference server's
// IsResourceAvailableForStreamAllocation
// (CameraAVStreamManagementCluster.cpp).
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:413-427
// at 0bd06f2.
func freeEncodedPixelRate(budget videoPixelRateBudget) (float64, bool) {
	if !budget.maxEncodedPixelRate.set {
		return 0, false
	}
	// int64: the products and their sum pass 2^31 with a few 4K streams
	// (review II, R2-P6-bound-2251).
	var committed int64
	for _, s := range budget.videoStreams {
		committed += s.maxResolution.pixels() * int64(s.maxFrameRate)
	}
	for _, s := range budget.snapshotStreams {
		if s.encodedPixels {
			committed += s.maxResolution.pixels() * int64(s.frameRate)
		}
	}
	return budget.maxEncodedPixelRate.value - float64(committed), true
}

// contains reports whether inner lies inside outer. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:429-431 at 0bd06f2.
func contains(outerMin, outerMax, innerMin, innerMax int) bool {
	return innerMin >= outerMin && innerMax <= outerMax
}

// resolutionContains compares widths and heights, not areas, which can be
// equal for frames of different shape.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:433-444
// at 0bd06f2.
func resolutionContains(outerMin, outerMax, innerMin, innerMax resolution) bool {
	return innerMin.width >= outerMin.width &&
		innerMin.height >= outerMin.height &&
		innerMax.width <= outerMax.width &&
		innerMax.height <= outerMax.height
}

// satisfiesVideoCallerBounds holds an existing stream against the caller's
// bounds, on the first rung (reuse) and the last (degraded). A new stream
// needs no such check, as its envelope is within them.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:446-462
// at 0bd06f2.
func satisfiesVideoCallerBounds(c *allocatedVideoStream, b *videoCallerBounds) bool {
	limits := b.limits
	switch {
	case c.videoCodec != limits.codec,
		!overlaysMatch(c.overlays, b.overlays),
		limits.maxPixels.set && float64(c.maxResolution.pixels()) > limits.maxPixels.value:
		return false
	}
	if offer, ok := offerFrameRateCeiling(limits.videoCodecLimits, c.maxResolution); ok && c.maxFrameRate > offer {
		return false
	}
	switch {
	case limits.maxBitRate.set && float64(c.maxBitRate) > limits.maxBitRate.value,
		b.minResolution != (resolution{}) && !b.minResolution.fitsUnder(c.minResolution),
		b.maxResolution != (resolution{}) && !c.maxResolution.fitsUnder(b.maxResolution),
		b.minFrameRate != 0 && c.minFrameRate < b.minFrameRate,
		b.maxFrameRate != 0 && c.maxFrameRate > b.maxFrameRate,
		b.minBitRate != 0 && c.minBitRate < b.minBitRate,
		b.maxBitRate != 0 && c.maxBitRate > b.maxBitRate:
		return false
	}
	return true
}

// fitsPlan reports whether a stream can stand in for the plan. It must go up
// to frameRate, which a new stream would get first, or the request would have
// a slower stream than it could; its lower end may be anything from the plan's
// floor on. If no rate is given (hasRate false), a new stream is unlikely, as
// one has to go for it or the camera has to take more than its budget says,
// and every rate of the plan is good enough.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:464-485
// at 0bd06f2.
func fitsPlan(c *allocatedVideoStream, plan *videoPlan, frameRate int, hasRate bool) bool {
	env := plan.envelope
	return (!hasRate || c.maxFrameRate >= frameRate) &&
		overlaysMatch(c.overlays, env.overlays) &&
		resolutionContains(env.minResolution, env.maxResolution, c.minResolution, c.maxResolution) &&
		contains(plan.frameRateFloor, plan.allowedFrameRate, c.minFrameRate, c.maxFrameRate) &&
		fitsPlanBitRate(c, plan)
}

// fitsPlanBitRate reports whether the stream's bit rates are within those of
// the plan's window for its size, or within the certification window's.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:487-496
// at 0bd06f2.
func fitsPlanBitRate(c *allocatedVideoStream, plan *videoPlan) bool {
	if contains(planBitRateFloor(plan, c.maxResolution), plan.envelope.maxBitRate, c.minBitRate, c.maxBitRate) {
		return true
	}
	cert := plan.certificationWindow
	return cert != nil && contains(cert.minBitRate, cert.maxBitRate, c.minBitRate, c.maxBitRate)
}

// usageRank sorts streams of the session's usage, 0, before the others, 1, as
// §11.2.1.2.1 has it; hasPreferred false prefers none.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:538-541
// at 0bd06f2.
func usageRank(usage, preferred csdef.StreamUsageEnum, hasPreferred bool) int {
	if hasPreferred && usage == preferred {
		return 0
	}
	return 1
}

// preferredUsage is an optional stream usage.
type preferredUsage struct {
	usage csdef.StreamUsageEnum
	set   bool
}

// findReusableVideoStream is the stream a request can have without an
// allocation. The stream's range has to be within the plan's; an overlap is
// not enough. firstFrameRate is what an allocation would start with in the
// free encoder budget, ok false if no window fits. It is computed as if the
// stream in question were not there, since its share of the budget is spent
// either way and would only make the new stream look worse. Among several, one
// that runs already is preferred: that saves the camera the start of an
// encoder.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:498-520
// at 0bd06f2.
func findReusableVideoStream(
	streams []allocatedVideoStream,
	plan *videoPlan,
	bounds *videoCallerBounds,
	firstFrameRate func(*allocatedVideoStream) (int, bool),
	preferred preferredUsage,
) *allocatedVideoStream {
	var candidates []*allocatedVideoStream
	for i := range streams {
		c := &streams[i]
		if !satisfiesVideoCallerBounds(c, bounds) {
			continue
		}
		if rate, ok := firstFrameRate(c); fitsPlan(c, plan, rate, ok) {
			candidates = append(candidates, c)
		}
	}
	slices.SortStableFunc(candidates, func(a, b *allocatedVideoStream) int {
		if d := usageRank(a.streamUsage, preferred.usage, preferred.set) - usageRank(b.streamUsage, preferred.usage, preferred.set); d != 0 {
			return d
		}
		return b.referenceCount - a.referenceCount
	})
	if len(candidates) == 0 {
		return nil
	}
	return candidates[0]
}

// findDegradedVideoStream is the stream for a request that gets no new one. It
// must be within the caller's bounds, though not in the envelope; of several,
// the one that can do most is taken, as the result falls short of the request
// anyway.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:522-536
// at 0bd06f2.
func findDegradedVideoStream(streams []allocatedVideoStream, bounds *videoCallerBounds, preferred preferredUsage) *allocatedVideoStream {
	var candidates []*allocatedVideoStream
	for i := range streams {
		if satisfiesVideoCallerBounds(&streams[i], bounds) {
			candidates = append(candidates, &streams[i])
		}
	}
	slices.SortStableFunc(candidates, func(a, b *allocatedVideoStream) int {
		if d := usageRank(a.streamUsage, preferred.usage, preferred.set) - usageRank(b.streamUsage, preferred.usage, preferred.set); d != 0 {
			return d
		}
		return cmp.Compare(b.maxResolution.pixels(), a.maxResolution.pixels())
	})
	if len(candidates) == 0 {
		return nil
	}
	return candidates[0]
}

// defaultAudioBitRate is the audio bit rate when the caller states none.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:543
// at 0bd06f2.
const defaultAudioBitRate = 64000

// audioCapabilities are what the camera states about its audio. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:545-550
// at 0bd06f2.
type audioCapabilities struct {
	supportedCodecs      []csdef.AudioCodecEnum
	maxNumberOfChannels  int
	supportedSampleRates []int
	supportedBitDepths   []int
}

// audioHints are exact values, each a hard bound; 0 (and nil codecs) is
// unstated. The codecs have their names from SDP's a=rtpmap, "OPUS" for one.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:552-559
// at 0bd06f2.
type audioHints struct {
	codecs       []string
	channelCount int
	sampleRate   int
	bitRate      int
}

// satisfiesAudioCallerBounds holds an audio stream against the caller's
// exact values. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:561-567 at 0bd06f2.
func satisfiesAudioCallerBounds(c *allocatedAudioStream, b *audioHints) bool {
	switch {
	case b.codecs != nil && !slices.Contains(b.codecs, AudioCodecName(c.audioCodec)),
		b.channelCount != 0 && c.channelCount != b.channelCount,
		b.sampleRate != 0 && c.sampleRate != b.sampleRate,
		b.bitRate != 0 && c.bitRate != b.bitRate:
		return false
	}
	return true
}

// audioSelection is computeAudioEnvelope's answer: an envelope, or the caller
// bound the camera cannot meet, with the camera's ceiling or its list of
// values as the limit. A nil envelope says that all codecs are excluded, which
// may or may not be an error to the caller.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:575-584
// at 0bd06f2.
type audioSelection struct {
	envelope      *audioEnvelope
	unsatisfiable *IncompatibleBound
}

// computeAudioEnvelope is the audio window to allocate. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:586-628
// at 0bd06f2.
func computeAudioEnvelope(caps audioCapabilities, sdp *sdpVideoConstraints, hints *audioHints) audioSelection {
	var h audioHints
	if hints != nil {
		h = *hints
	}
	// Before the codecs are narrowed: a value out of range is something the
	// caller can correct, and should be told of.
	if h.sampleRate != 0 && !slices.Contains(caps.supportedSampleRates, h.sampleRate) {
		rates := make([]string, len(caps.supportedSampleRates))
		for i, r := range caps.supportedSampleRates {
			rates[i] = strconv.Itoa(r)
		}
		return audioSelection{unsatisfiable: &IncompatibleBound{Field: BoundSampleRate, Requested: strconv.Itoa(h.sampleRate), Limit: strings.Join(rates, ", ")}}
	}
	if h.channelCount != 0 && h.channelCount > caps.maxNumberOfChannels {
		return audioSelection{unsatisfiable: &IncompatibleBound{Field: BoundChannelCount, Requested: strconv.Itoa(h.channelCount), Limit: strconv.Itoa(caps.maxNumberOfChannels)}}
	}

	codecs := caps.supportedCodecs
	if sdp != nil {
		if offered := receivableCodecs(sdp.audio); offered != nil {
			codecs = slices.DeleteFunc(slices.Clone(codecs), func(c csdef.AudioCodecEnum) bool {
				return !slices.Contains(offered, AudioCodecName(c))
			})
		}
	}
	if h.codecs != nil {
		codecs = slices.DeleteFunc(slices.Clone(codecs), func(c csdef.AudioCodecEnum) bool {
			return !slices.Contains(h.codecs, AudioCodecName(c))
		})
	}
	if len(codecs) == 0 {
		return audioSelection{}
	}
	env := audioEnvelope{
		codec:        codecs[0],
		channelCount: h.channelCount,
		sampleRate:   h.sampleRate,
		bitRate:      h.bitRate,
		bitDepth:     jsMax(caps.supportedBitDepths),
	}
	if env.channelCount == 0 {
		env.channelCount = caps.maxNumberOfChannels
	}
	if env.sampleRate == 0 {
		env.sampleRate = jsMax(caps.supportedSampleRates)
	}
	if env.bitRate == 0 {
		env.bitRate = defaultAudioBitRate
	}
	return audioSelection{envelope: &env}
}

// jsMax is Math.max over values; an empty list, which matterjs-server's
// Math.max reads as -Infinity, is 0 here, a value no allocation accepts
// either.
func jsMax(values []int) int {
	if len(values) == 0 {
		return 0
	}
	return slices.Max(values)
}

// chooseEvictionVictim is the stream to deallocate to make room. The camera
// allows that for a stream without references whose usage is not Internal
// (§11.2.8.7.2), also for one of another controller. This controller's own
// streams come first; within a group, the usage with the lowest rank in
// StreamUsagePriorities (§11.2.7.19) does, and a usage without a rank comes
// last.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:630-645
// at 0bd06f2.
func chooseEvictionVictim(streams []allocatedVideoStream, priorities []csdef.StreamUsageEnum, ours func(*allocatedVideoStream) bool) *allocatedVideoStream {
	var candidates []*allocatedVideoStream
	for i := range streams {
		s := &streams[i]
		if s.referenceCount == 0 && s.streamUsage != csdef.StreamUsageInternal {
			candidates = append(candidates, s)
		}
	}
	ownRank := func(s *allocatedVideoStream) int {
		if ours(s) {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(candidates, func(a, b *allocatedVideoStream) int {
		if d := ownRank(b) - ownRank(a); d != 0 {
			return d
		}
		return slices.Index(priorities, b.streamUsage) - slices.Index(priorities, a.streamUsage)
	})
	if len(candidates) == 0 {
		return nil
	}
	return candidates[0]
}
