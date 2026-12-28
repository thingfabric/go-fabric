// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/streamPolicy.ts (matterjs-server) — pin lifts are followed function by function.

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
// packages/ws-controller/src/camera/streamPolicy.ts:28 at 9df552b.
const defaultMaxBitRate = 8000000

// rateDistortionPoint is one RateDistortionTradeOffPoints entry. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:35-39 at
// 9df552b.
type rateDistortionPoint struct {
	codec      csdef.VideoCodecEnum
	resolution resolution
	minBitRate int
}

// videoCapabilities are what the camera states about its video. minViewport
// is the zero resolution when the camera states none. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:41-47 at
// 9df552b.
type videoCapabilities struct {
	sensor               resolution
	maxFrameRate         int
	minViewport          resolution
	rateDistortionPoints []rateDistortionPoint
	maxNetworkBandwidth  ceiling
}

// videoRangeBounds are what the caller insists on; 0 leaves a value to the
// controller (the command boundary admits no 0).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:49-57
// at 9df552b.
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
// reads. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:59-61 at 9df552b.
type videoHints struct {
	videoRangeBounds
	overlays overlayBounds
}

// videoCallerBounds are what no rung may give up: what the caller bounds and
// what the offer decodes of the codec chosen.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:63-67
// at 9df552b.
type videoCallerBounds struct {
	videoRangeBounds
	limits   selectedVideoCodecLimits
	overlays overlayBounds
}

// newVideoCallerBounds is the caller bounds of hints, nil for none. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:69-80 at
// 9df552b.
func newVideoCallerBounds(limits selectedVideoCodecLimits, hints *videoHints) videoCallerBounds {
	b := videoCallerBounds{limits: limits}
	if hints != nil {
		b.videoRangeBounds = hints.videoRangeBounds
		b.overlays = hints.overlays
	}
	return b
}

// videoEnvelopeArgs are computeVideoEnvelope's inputs. overlays must have been
// through resolveOverlays.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:97-103
// at 9df552b.
type videoEnvelopeArgs struct {
	capabilities videoCapabilities
	limits       selectedVideoCodecLimits
	hints        *videoHints
	overlays     overlayBounds
	defaults     videoDefaults
}

// floorInt is v rounded down to an int, saturating: the policies' numbers
// are JavaScript numbers in matterjs-server, which a Go int carries once
// they are whole. NaN — a 0x0 resolution under a max-mbps of 0 is 0/0 —
// is 0 on every platform, where Go's conversion of it is
// implementation-defined.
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

// scaleToPixels cuts a frame down to a pixel count, keeping its shape and
// giving the encoder even sides.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:109-115
// at 9df552b.
func scaleToPixels(r resolution, maxPixels float64) resolution {
	if float64(r.pixels()) <= maxPixels {
		return r
	}
	factor := math.Sqrt(maxPixels / float64(r.pixels()))
	even := func(v int) int { return max(2, floorInt(float64(v)*factor/2)*2) }
	return resolution{width: even(r.width), height: even(r.height)}
}

// codedBlockSize is the side of the blocks a codec's frame is made of. What an
// offer's level allows is counted in whole blocks: macroblocks of 16 by 16 for
// H.264 (ITU-T H.264 Table A-1), for H.265 units of at least 8 (ITU-T
// H.265 §7.4.3.2.1), as its levels count the picture as coded (§A.4.1). An H.265 encoder may use larger
// units, which nothing states here. For another codec nothing is rounded.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:117-132
// at 9df552b, codedBlockSize.
func codedBlockSize(codec csdef.VideoCodecEnum) int {
	switch codec {
	case csdef.VideoCodecH264:
		return 16
	case csdef.VideoCodecHevc:
		return 8
	default:
		return 1
	}
}

// codedPixels is what a frame counts against the offer's limits: its pixels
// with both sides filled up to whole blocks.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:134-139
// at 9df552b, codedPixels.
func codedPixels(r resolution, codec csdef.VideoCodecEnum) int64 {
	block := codedBlockSize(codec)
	coded := func(v int) int { return (v + block - 1) / block * block }
	return resolution{width: coded(r.width), height: coded(r.height)}.pixels()
}

// scaleToCodedPixels is scaleToPixels for the coded frame: what rounding puts
// over maxPixels is taken off again, a block of one side at a time. Of the two
// sides it takes the one that leaves the caller's floor (the zero resolution
// for none) alone, then the one that is enough, then the one that costs fewer
// pixels. A frame of a single block stays, too large or not.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:141-172
// at 9df552b, scaleToCodedPixels.
func scaleToCodedPixels(r resolution, maxPixels float64, codec csdef.VideoCodecEnum, floor resolution) resolution {
	block := codedBlockSize(codec)
	blockLess := func(v int) int { return ((v+block-1)/block - 1) * block }
	fits := func(step resolution) bool { return float64(codedPixels(step, codec)) <= maxPixels }
	better := func(a, b resolution) bool {
		if ka, kb := floor.fitsUnder(a), floor.fitsUnder(b); ka != kb {
			return ka
		}
		if fa, fb := fits(a), fits(b); fa != fb {
			return fa
		}
		return a.pixels() >= b.pixels()
	}
	r = scaleToPixels(r, maxPixels)
	frame := func(step resolution) bool { return step.width > 0 && step.height > 0 }
	for !fits(r) {
		narrower := resolution{width: blockLess(r.width), height: r.height}
		lower := resolution{width: r.width, height: blockLess(r.height)}
		switch {
		case !frame(narrower) && !frame(lower):
			return r
		case !frame(lower), frame(narrower) && better(narrower, lower):
			r = narrower
		default:
			r = lower
		}
	}
	return r
}

// clampDown cuts width and height to the ceiling's, each on its own.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:174-180
// at 9df552b.
func clampDown(r, ceiling resolution) resolution {
	return resolution{width: min(r.width, ceiling.width), height: min(r.height, ceiling.height)}
}

// clampUp keeps r above floor on each side. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:182-187 at 9df552b.
func clampUp(r, floor resolution) resolution {
	return resolution{width: max(r.width, floor.width), height: max(r.height, floor.height)}
}

// offerFrameRateCeiling is the most frames per second the offer decodes at r,
// counted by the coded frame and rounded down, down to 0 too, for a fractional
// max-fps.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:193-201
// at 9df552b, offerFrameRateCeiling.
func offerFrameRateCeiling(limits videoCodecLimits, codec csdef.VideoCodecEnum, r resolution) (int, bool) {
	var ceilings []float64
	if limits.maxPixelsPerSecond.set {
		ceilings = append(ceilings, math.Floor(limits.maxPixelsPerSecond.value/float64(codedPixels(r, codec))))
	}
	if limits.maxFrameRate.set {
		ceilings = append(ceilings, limits.maxFrameRate.value)
	}
	if len(ceilings) == 0 {
		return 0, false
	}
	return floorInt(slices.Min(ceilings)), true
}

// requestVideoLimits are the offer's limits for a request with these hints. A
// maximum size the caller states is taken at its word where the offer's level
// is below it: a browser offers H.264 at level 3.1, which ends at 1280x720, and
// decodes more. The limit on the size then is the stated one, and the pixel
// rate grows by the same factor, for as many frames per second as before.
// Without that the limits come back as they are.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:203-227
// at 9df552b, requestVideoLimits.
func requestVideoLimits(limits selectedVideoCodecLimits, hints *videoHints) selectedVideoCodecLimits {
	if hints == nil || hints.maxResolution == (resolution{}) || !limits.maxPixels.set || limits.maxPixels.value <= 0 {
		return limits
	}
	wanted := float64(codedPixels(hints.maxResolution, limits.codec))
	if wanted <= limits.maxPixels.value {
		return limits
	}
	raised := limits
	raised.maxPixels = stated(wanted)
	if limits.maxPixelsPerSecond.set {
		raised.maxPixelsPerSecond = stated(math.Floor(limits.maxPixelsPerSecond.value * wanted / limits.maxPixels.value))
	}
	return raised
}

// videoPlan holds the window a search starts from and the limits below which
// it does not go.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:229-260
// at 9df552b.
type videoPlan struct {
	envelope videoEnvelope
	// frameRateFloor is where lowering the frame rate ends: at the caller's
	// min_frame_rate, without one at 1.
	frameRateFloor int
	// frameRateCeiling is never missing: without the caller's max_frame_rate
	// it is at most videoDefaults.maxFrameRate.
	frameRateCeiling int
	// allowedFrameRate is the upper limit at the envelope's size, by the
	// camera, the offer and the caller. videoDefaults.maxFrameRate is not in it: that
	// is for new streams, and one already running faster can be reused.
	allowedFrameRate int
	// limits are for planFrameRate: what the offer decodes depends on the
	// size.
	limits videoCodecLimits
	// bitRatePoints are for planBitRateFloor; the caller's min_bit_rate, being
	// a floor for all sizes, leaves them empty.
	bitRatePoints []rateDistortionPoint
	// frameSizes are the resolutions of the published points, which a search
	// may step to (frameSizeSteps).
	frameSizes []resolution
	// sizeSteps is frameSizeSteps' answer once it was asked for.
	sizeSteps []resolution
	// certificationWindow is the last rung, nil without one
	// (certificationWindowOf).
	certificationWindow *videoEnvelope
}

// certificationMinFrameRate is certificationWindowOf's 30 fps.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:262-263
// at 9df552b.
const certificationMinFrameRate = 30

// certificationWindowOf is the last thing a search tries: a window like the
// one in the CSA's scripts (TC_AVSM), which any certified camera had to grant
// once. Nil if the caller or the offer rules it out.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:265-284
// at 9df552b.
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

// planFrameRate is the highest rate to ask for at size r. The offer's decoder
// may manage more frames when they are smaller.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:286-290
// at 9df552b.
func planFrameRate(plan *videoPlan, r resolution) int {
	if offer, ok := offerFrameRateCeiling(plan.limits, plan.envelope.codec, r); ok {
		return min(plan.frameRateCeiling, offer)
	}
	return plan.frameRateCeiling
}

// bitRateFloor reads out of the trade-off points (§11.2.6.8) how little bit
// rate a size can do with. The next smaller point answers for a size between
// two. Below them all none does, and the lowest rate is taken lest the camera
// be asked for more than it needs. ok is false when the answer is above
// maxBitRate, where it would leave no range.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:292-313
// at 9df552b.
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

// planBitRateFloor is where the search stops halving the bit rate at a size:
// bitRateFloor's answer, else the plan's own minimum.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:315-322
// at 9df552b.
func planBitRateFloor(plan *videoPlan, r resolution) int {
	if floor, ok := bitRateFloor(plan.bitRatePoints, r, plan.envelope.maxBitRate); ok {
		return floor
	}
	return plan.envelope.minBitRate
}

// videoCeiling is how large and how fast a video window can be. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:324-328 at
// 9df552b, VideoCeiling.
type videoCeiling struct {
	maxResolution resolution
	maxFrameRate  int
}

// videoSelection is computeVideoEnvelope's answer: a plan, or the caller's
// bound that rules every window out, with the ceiling it met.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:330-341
// at 9df552b.
type videoSelection struct {
	plan *videoPlan
	// beforeOffer is what the camera and the caller would have allowed, nil
	// unless the offer's limits took something of it.
	beforeOffer *videoCeiling
	// unsatisfiable is set when plan is nil.
	unsatisfiable *IncompatibleBound
}

// computeVideoEnvelope is where every search starts: the best the camera and
// the peer have in common, within the caller's bounds. Minimum and maximum
// frame rate are the same number, because a range that dips below a camera's
// unstated floor is refused as a whole. Of the minimums only the caller's are
// binding, and make the call fail; those taken from the camera's minimum
// viewport or a trade-off point give way.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:347-475
// at 9df552b.
func computeVideoEnvelope(args videoEnvelopeArgs) videoSelection {
	caps, limits := args.capabilities, args.limits
	var hints videoHints
	if args.hints != nil {
		hints = *args.hints
	}
	defaults := args.defaults.orOwn()
	allowedFrameRate, frameRateCeiling := callerFrameRates(caps.maxFrameRate, defaults.maxFrameRate, &hints)
	certificationFrameRate := allowedFrameRate
	if args.defaults.maxFrameRate != 0 {
		// The host chose the ceiling, so the last ask stays under it as well.
		certificationFrameRate = frameRateCeiling
	}

	// The caller's maximum before the offer's pixels: the other way round a
	// frame could be cut twice.
	maxResolution := caps.sensor
	if hints.maxResolution != (resolution{}) {
		maxResolution = clampDown(maxResolution, hints.maxResolution)
	}
	beforeOffer := videoCeiling{maxResolution: maxResolution, maxFrameRate: frameRateCeiling}
	// One frame per second has to fit the pixel rate, so it bounds the size
	// as well.
	if limit := limits.maxPixels.tighter(limits.maxPixelsPerSecond); limit.set {
		maxResolution = scaleToCodedPixels(maxResolution, limit.value, limits.codec, hints.minResolution)
	}
	underOffer := func(rate int) int {
		if offer, ok := offerFrameRateCeiling(limits.videoCodecLimits, limits.codec, maxResolution); ok {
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
		keyFrameInterval: defaults.keyFrameInterval,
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
	for _, p := range codecPoints {
		plan.frameSizes = append(plan.frameSizes, p.resolution)
	}
	plan.certificationWindow = planCertificationWindow(envelope, underOffer(certificationFrameRate), frameRateFloor, codecPoints, limits, &hints)
	selection := videoSelection{plan: plan}
	if !beforeOffer.maxResolution.fitsUnder(maxResolution) || beforeOffer.maxFrameRate > maxFrameRate {
		selection.beforeOffer = &beforeOffer
	}
	return selection
}

// callerFrameRates are the highest rate the camera and the caller allow and
// the plan's frame rate ceiling: the caller's max_frame_rate, or without
// one at most fallback (raised to the caller's min_frame_rate).
// Part of computeVideoEnvelope (matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:358-366 at 9df552b).
func callerFrameRates(cameraMax, fallback int, hints *videoHints) (allowed, ceiling int) {
	if hints.maxFrameRate != 0 {
		allowed = min(cameraMax, hints.maxFrameRate)
		return allowed, allowed
	}
	return cameraMax, min(cameraMax, max(fallback, hints.minFrameRate))
}

// minResolutionOf is the window's floor: the viewport minimum, else the
// smallest trade-off point, else the ceiling, clamped under the ceiling and
// raised to the caller's floor: a part of the envelope computation, as
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:400-409
// at 9df552b has it.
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

// bitRatesOf chooses a window's bit rates, or reports a floor of the caller's
// that no ceiling allows. A slow network (MaxNetworkBandwidth) starts it below
// the default; a fast one is no reason to go above, only the caller is.
// matterjs-server has it inside the envelope computation
// (packages/ws-controller/src/camera/streamPolicy.ts:411-427 at 9df552b).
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

// planCertificationWindow computes the plan's last rung. It offers the camera
// the whole allowed range of rates, without the package's default cap; a cap
// the host set is in allowedFrameRate. matterjs-server
// has it inside the envelope computation
// (packages/ws-controller/src/camera/streamPolicy.ts:460-472 at 9df552b).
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

// withFrameRate asks for one rate. A range could reach below what the camera
// can do, which it does not state, and be refused for it.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:477-480
// at 9df552b.
func withFrameRate(env videoEnvelope, frameRate int) videoEnvelope {
	env.minFrameRate, env.maxFrameRate = frameRate, frameRate
	return env
}

// halveResolution is the search's step in size, a side stopping at floor's.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:482-488
// at 9df552b.
func halveResolution(r, floor resolution) resolution {
	return clampUp(scaleToPixels(r, float64(r.pixels())/4), floor)
}

// sameVideoEnvelope tells whether the search has asked for a window before.
// Fields no two windows of a search differ in are left out.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:490-500
// at 9df552b.
func sameVideoEnvelope(a, b videoEnvelope) bool {
	return a.minBitRate == b.minBitRate &&
		a.maxBitRate == b.maxBitRate &&
		a.minFrameRate == b.minFrameRate &&
		a.maxFrameRate == b.maxFrameRate &&
		a.maxResolution == b.maxResolution
}

// videoPixelRateBudget is the camera's encoded-pixel budget and the streams
// that spend it; maxEncodedPixelRate unset when the camera states none.
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:506-510
// at 9df552b.
type videoPixelRateBudget struct {
	maxEncodedPixelRate ceiling
	videoStreams        []allocatedVideoStream
	snapshotStreams     []allocatedSnapshotStream
}

// encodedPixelRate is a window's share of MaxEncodedPixelRate (§11.2.7.2):
// pixels times frames.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:502-515
// at 9df552b.
func encodedPixelRate(window videoEnvelope) int64 {
	return window.maxResolution.pixels() * int64(window.maxFrameRate)
}

// freeEncodedPixelRate is the MaxEncodedPixelRate minus what the allocated
// streams take, by the rule by which the reference server grants an allocation
// (IsResourceAvailableForStreamAllocation,
// CameraAVStreamManagementCluster.cpp). Without the attribute there is nothing
// to subtract from: ok is false.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:517-531
// at 9df552b.
func freeEncodedPixelRate(budget videoPixelRateBudget) (float64, bool) {
	if !budget.maxEncodedPixelRate.set {
		return 0, false
	}
	// int64: the products and their sum pass 2^31 with a few 4K streams.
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
// packages/ws-controller/src/camera/streamPolicy.ts:533-535 at 9df552b.
func contains(outerMin, outerMax, innerMin, innerMax int) bool {
	return innerMin >= outerMin && innerMax <= outerMax
}

// resolutionContains goes by width and height; an area says nothing of the
// shape.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:537-548
// at 9df552b.
func resolutionContains(outerMin, outerMax, innerMin, innerMax resolution) bool {
	return innerMin.width >= outerMin.width &&
		innerMin.height >= outerMin.height &&
		innerMax.width <= outerMax.width &&
		innerMax.height <= outerMax.height
}

// satisfiesVideoCallerBounds is the caller's veto on a stream that is
// allocated already.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:550-568
// at 9df552b.
func satisfiesVideoCallerBounds(c *allocatedVideoStream, b *videoCallerBounds) bool {
	limits := b.limits
	switch {
	case c.videoCodec != limits.codec,
		!overlaysMatch(c.overlays, b.overlays),
		limits.maxPixels.set && float64(codedPixels(c.maxResolution, limits.codec)) > limits.maxPixels.value:
		return false
	}
	if offer, ok := offerFrameRateCeiling(limits.videoCodecLimits, limits.codec, c.maxResolution); ok && c.maxFrameRate > offer {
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

// fitsPlan tells whether c lies within the plan and is not slower than first,
// the window a new stream would get; nor smaller, if the caller stated a maximum
// size and so said how large it wants the picture. first is nil if there would
// be no new stream, short of an eviction or a camera more generous than its
// budget; then neither matters.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:570-598
// at 9df552b, fitsPlan.
func fitsPlan(c *allocatedVideoStream, plan *videoPlan, first *videoEnvelope, sizeStated bool) bool {
	env := plan.envelope
	if first != nil && (c.maxFrameRate < first.maxFrameRate || (sizeStated && !first.maxResolution.fitsUnder(c.maxResolution))) {
		return false
	}
	return overlaysMatch(c.overlays, env.overlays) &&
		resolutionContains(env.minResolution, env.maxResolution, c.minResolution, c.maxResolution) &&
		contains(plan.frameRateFloor, plan.allowedFrameRate, c.minFrameRate, c.maxFrameRate) &&
		fitsPlanBitRate(c, plan)
}

// fitsPlanBitRate accepts a stream's bit rates if a search could have come to
// them, by the plan or by the certification window.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:600-609
// at 9df552b.
func fitsPlanBitRate(c *allocatedVideoStream, plan *videoPlan) bool {
	if contains(planBitRateFloor(plan, c.maxResolution), plan.envelope.maxBitRate, c.minBitRate, c.maxBitRate) {
		return true
	}
	cert := plan.certificationWindow
	return cert != nil && contains(cert.minBitRate, cert.maxBitRate, c.minBitRate, c.maxBitRate)
}

// usageRank sorts by stream usage, the session's own before any other
// (§11.2.1.2.1).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:654-657
// at 9df552b.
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

// findReusableVideoStream finds a stream that serves the request as well as a
// new one would, by satisfiesVideoCallerBounds and fitsPlan. For the
// comparison firstWindow gives the window a new stream would get if the
// candidate's part of the encoder budget were free, nil for none: the candidate
// has it already, so it must not lose by it. A stream in use is taken before an
// idle one, whose encoder would have to start.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:611-636
// at 9df552b.
func findReusableVideoStream(
	streams []allocatedVideoStream,
	plan *videoPlan,
	bounds *videoCallerBounds,
	firstWindow func(*allocatedVideoStream) *videoEnvelope,
	preferred preferredUsage,
) *allocatedVideoStream {
	sizeStated := bounds.maxResolution != (resolution{})
	var candidates []*allocatedVideoStream
	for i := range streams {
		c := &streams[i]
		if satisfiesVideoCallerBounds(c, bounds) && fitsPlan(c, plan, firstWindow(c), sizeStated) {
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

// findDegradedVideoStream looks for something to show when the ladder ends
// without a new stream: any stream the caller's bounds allow, the most capable
// first.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:638-652
// at 9df552b.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:659
// at 9df552b.
const defaultAudioBitRate = 64000

// audioCapabilities are what the camera states about its audio. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:661-666
// at 9df552b.
type audioCapabilities struct {
	supportedCodecs      []csdef.AudioCodecEnum
	maxNumberOfChannels  int
	supportedSampleRates []int
	supportedBitDepths   []int
}

// audioHints are what the caller insists on; 0 and nil leave the choice to the
// controller. Codec names are those of SDP, as in "OPUS".
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:668-675
// at 9df552b.
type audioHints struct {
	codecs       []string
	channelCount int
	sampleRate   int
	bitRate      int
}

// satisfiesAudioCallerBounds holds an audio stream against the caller's
// exact values. Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:677-683 at 9df552b.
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

// audioSelection is computeAudioEnvelope's answer. Without a bound set, a nil
// envelope means that no codec is left; resolveTrack decides whether that
// matters.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:691-700
// at 9df552b.
type audioSelection struct {
	envelope      *audioEnvelope
	unsatisfiable *IncompatibleBound
}

// computeAudioEnvelope is the audio window to allocate. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:702-744
// at 9df552b.
func computeAudioEnvelope(caps audioCapabilities, sdp *sdpVideoConstraints, hints *audioHints) audioSelection {
	var h audioHints
	if hints != nil {
		h = *hints
	}
	// First, so the caller learns of a value it can change, not of codecs.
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

// isDeallocatableVideoStream reports whether the camera would let a stream go:
// no reference, not Internal (§11.2.8.7.2). Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:746-749 at 9df552b, isDeallocatableVideoStream.
func isDeallocatableVideoStream(s *allocatedVideoStream) bool {
	return s.referenceCount == 0 && s.streamUsage != csdef.StreamUsageInternal
}

// encodersPinned tells whether a new stream is out of the question, because
// streams the request cannot free have all of the camera's encoders
// (MaxConcurrentEncoders, §11.2.7.1). It counts what the reference server counts
// when it grants an allocation (IsResourceAvailableForStreamAllocation,
// CameraAVStreamManagementCluster.cpp:2829-2868 at 043d5633): every video
// stream, and of the snapshot streams those with both EncodedPixels and
// HardwareEncoder. A camera that states no number has none pinned.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:751-772
// at 9df552b, encodersPinned.
func encodersPinned(
	maxConcurrentEncoders ceiling,
	videoStreams []allocatedVideoStream,
	snapshotStreams []allocatedSnapshotStream,
	canFreeVideo func(*allocatedVideoStream) bool,
	canFreeSnapshot func(*allocatedSnapshotStream) bool,
) bool {
	if !maxConcurrentEncoders.set {
		return false
	}
	pinned := 0
	for i := range videoStreams {
		if !canFreeVideo(&videoStreams[i]) {
			pinned++
		}
	}
	for i := range snapshotStreams {
		if s := &snapshotStreams[i]; s.encodedPixels && s.hardwareEncoder && !canFreeSnapshot(s) {
			pinned++
		}
	}
	return float64(pinned) >= maxConcurrentEncoders.value
}

// chooseEvictionVictim picks among the streams the camera would let go
// (isDeallocatableVideoStream). It hurts ourselves before another controller,
// and then the usage the camera's StreamUsagePriorities value least
// (§11.2.7.19); one they do not list goes last.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:774-787
// at 9df552b.
func chooseEvictionVictim(streams []allocatedVideoStream, priorities []csdef.StreamUsageEnum, ours func(*allocatedVideoStream) bool) *allocatedVideoStream {
	var candidates []*allocatedVideoStream
	for i := range streams {
		s := &streams[i]
		if isDeallocatableVideoStream(s) {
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
