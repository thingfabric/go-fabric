// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/videoWindowSearch.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"cmp"
	"slices"
)

// videoRetryDimension is one ceiling a search lowers.
type videoRetryDimension uint8

// The three dimensions, in the order an unservable window gives them up.
const (
	dimBitRate videoRetryDimension = iota
	dimFrameRate
	dimResolution
)

// videoRetrySteps counts the halvings of each ceiling. frameRateTarget, if
// hasTarget, is where halving the frame rate starts, for a smaller size that
// allows a higher rate than the plan's first window.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:11-22
// at 9df552b.
type videoRetrySteps struct {
	bitRate, frameRate, resolution int
	frameRateTarget                int
	hasTarget                      bool
}

// of is the steps taken in d.
func (s videoRetrySteps) of(d videoRetryDimension) int {
	switch d {
	case dimBitRate:
		return s.bitRate
	case dimFrameRate:
		return s.frameRate
	default:
		return s.resolution
	}
}

// with is s with count steps in d.
func (s videoRetrySteps) with(d videoRetryDimension, count int) videoRetrySteps {
	switch d {
	case dimBitRate:
		s.bitRate = count
	case dimFrameRate:
		s.frameRate = count
	default:
		s.resolution = count
	}
	return s
}

// maxVideoAsks bounds a search and so the time the endpoint is locked. A
// camera without trade-off points that refuses everything from 8 Mbit/s down to
// 1 is through after 31 asks. Every point size on the way (frameSizeSteps) costs
// three more, so with many of them the smallest sizes are not reached.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:24-32
// at 9df552b.
const maxVideoAsks = 32

// frameRateSteps is how often a search halves the frame rate at one size.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:37-38
// at 9df552b, FRAME_RATE_STEPS.
const frameRateSteps = 2

// boundedLimits are the step counts of frame rate and size; with bitRateSteps
// they make every search finite.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:34-46
// at 9df552b.
type boundedLimits struct {
	frameRate, resolution int
}

// boundedLimitsOf are the limits of a search over plan.
func boundedLimitsOf(plan *videoPlan) boundedLimits {
	return boundedLimits{frameRate: frameRateSteps, resolution: len(frameSizeSteps(plan)) - 1}
}

// of is the limit of a bounded dimension.
func (l boundedLimits) of(d videoRetryDimension) int {
	if d == dimFrameRate {
		return l.frameRate
	}
	return l.resolution
}

// frameSizeSteps are the sizes of a search, from the plan's own down: its
// halves and quarters by side, and what the camera has as trade-off points in
// between. matterjs-server saw a camera that takes no range unless it ends at
// one of its points; from 2560x1440 it is asked for a point of 1920x1080 before
// 1280x720.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:48-70
// at 9df552b, frameSizeSteps. It is worked out once for a plan, and from no
// more point sizes than a search can ask for, the largest ones: a camera's
// list has no bound in the model.
func frameSizeSteps(plan *videoPlan) []resolution {
	if plan.sizeSteps != nil {
		return plan.sizeSteps
	}
	ceiling, floor := plan.envelope.maxResolution, plan.envelope.minResolution
	once := halveResolution(ceiling, floor)
	twice := halveResolution(once, floor)
	steps := []resolution{ceiling}
	for _, r := range []resolution{once, twice} {
		if !slices.Contains(steps, r) {
			steps = append(steps, r)
		}
	}
	seen := make(map[resolution]bool, len(plan.frameSizes))
	var between []resolution
	for _, r := range plan.frameSizes {
		if !seen[r] && !slices.Contains(steps, r) && r.fitsUnder(ceiling) && floor.fitsUnder(r) && r.pixels() < ceiling.pixels() && r.pixels() > twice.pixels() {
			seen[r] = true
			between = append(between, r)
		}
	}
	largestFirst := func(a, b resolution) int { return cmp.Compare(b.pixels(), a.pixels()) }
	slices.SortStableFunc(between, largestFirst)
	steps = append(steps, between[:min(len(between), maxVideoAsks)]...)
	slices.SortStableFunc(steps, largestFirst)
	plan.sizeSteps = steps
	return steps
}

// bitRateSteps is how often the bit rate can be halved before it is at the
// floor for the size (planBitRateFloor). A constant would end the search too
// early on a camera with a low limit it does not state; one tested has 2
// Mbit/s.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:72-84
// at 9df552b.
func bitRateSteps(plan *videoPlan, resolutionSteps int) int {
	// A floor below 0 would hold the halving at 0 forever; the camera's
	// rates are saturated, never negative, so 0 is only the guard.
	floor := max(planBitRateFloor(plan, retryResolution(plan, resolutionSteps)), 0)
	steps := 0
	for rate := plan.envelope.maxBitRate; rate > floor; rate = max(floor, rate/2) {
		steps++
	}
	return steps
}

// retryDimension is what the search knows of a value it lowers.
// unpublishedFloor: nothing the camera publishes tells when it is too low.
// chargesEncoder: lowering it helps against a capacity refusal
// (MaxEncodedPixelRate, §11.2.7.2).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:86-98
// at 9df552b.
type retryDimension struct {
	name             videoRetryDimension
	unpublishedFloor bool
	chargesEncoder   bool
}

// retryDimensions is the order values are given up in for an unservable
// window, by what the viewer notices least: bit rate, frame rate, size. The
// bit rate also is the likeliest cause, as no attribute states a profile's
// limit.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:100-110
// at 9df552b.
var retryDimensions = []retryDimension{
	{name: dimBitRate, unpublishedFloor: false, chargesEncoder: false},
	{name: dimFrameRate, unpublishedFloor: true, chargesEncoder: true},
	{name: dimResolution, unpublishedFloor: false, chargesEncoder: true},
}

// videoRetryWindow makes the window out of steps, each ceiling stopping at its
// floor. The offer's limit for the size reached is applied last, so a rate
// that fits after halving stays: a point size can have fewer pixels than the
// step before it and still take more blocks.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:112-132
// at 9df552b.
func videoRetryWindow(plan *videoPlan, steps videoRetrySteps) videoEnvelope {
	env := plan.envelope
	maxResolution := retryResolution(plan, steps.resolution)
	frameRate := env.maxFrameRate
	if steps.hasTarget {
		frameRate = steps.frameRateTarget
	}
	frameRate = max(plan.frameRateFloor, frameRate)
	for range steps.frameRate {
		frameRate = max(plan.frameRateFloor, frameRate/2)
	}
	frameRate = max(plan.frameRateFloor, min(frameRate, planFrameRate(plan, maxResolution)))
	minBitRate := planBitRateFloor(plan, maxResolution)
	maxBitRate := env.maxBitRate
	for range steps.bitRate {
		maxBitRate = max(minBitRate, maxBitRate/2)
	}
	w := withFrameRate(env, frameRate)
	w.maxResolution, w.minBitRate, w.maxBitRate = maxResolution, minBitRate, maxBitRate
	return w
}

// retryResolution is the plan's frame size after so many steps, the smallest
// after more than there are. Mirrors matterjs-server
// packages/ws-controller/src/camera/videoWindowSearch.ts:134-137 at 9df552b.
func retryResolution(plan *videoPlan, steps int) resolution {
	sizes := frameSizeSteps(plan)
	return sizes[min(steps, len(sizes)-1)]
}

// videoRefusal sorts the camera's status by what the search does next. After
// ResourceExhausted a smaller load can help, and the reference camera app
// answers it only for a window one of its profiles has. After
// DynamicConstraintError another window is needed.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:139-144
// at 9df552b.
type videoRefusal uint8

// The two refusals.
const (
	refusedUnservable videoRefusal = iota + 1
	refusedCapacity
)

// searchStep is how the search got to a window: from which steps, along
// which dimension.
type searchStep struct {
	from      videoRetrySteps
	dimension retryDimension
}

// moveKind is what a search asks of its caller.
type moveKind uint8

// moveMakeRoom is to be answered with roomMade or noRoom, moveAsk with a
// refusal; after a stream the search is dropped.
const (
	moveAsk moveKind = iota
	moveMakeRoom
	moveGiveUp
)

// videoSearchMove is the search's next move; window is set for moveAsk.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:151-155
// at 9df552b.
type videoSearchMove struct {
	kind   moveKind
	window videoEnvelope
}

// fitted is fitToBudget's answer. steps is to be asked; fits tells whether the
// budget carries it. If the rate had to go down, beforeRate is where the
// search picks up again when the camera shows the budget was wrong.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:157-164
// at 9df552b.
type fitted struct {
	steps             videoRetrySteps
	fits              bool
	budgetLoweredRate bool
	beforeRate        videoRetrySteps
}

// fitToBudget lowers wanted until the free encoder budget should carry it:
// first the size, at the smallest size the rate. If even that is not enough,
// the budget is taken to be wrong and the smallest size is asked at the full
// rate.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:166-192
// at 9df552b.
func fitToBudget(plan *videoPlan, wanted videoRetrySteps, limits boundedLimits, fits func(videoEnvelope) bool) fitted {
	steps := wanted
	if fits(videoRetryWindow(plan, steps)) {
		return fitted{steps: steps, fits: true, beforeRate: steps}
	}
	for count := steps.resolution + 1; count <= limits.resolution; count++ {
		steps.resolution = count
		if fits(videoRetryWindow(plan, steps)) {
			return fitted{steps: steps, fits: true, beforeRate: steps}
		}
	}
	beforeRate := steps
	for count := steps.frameRate + 1; count <= limits.frameRate; count++ {
		slower := beforeRate
		slower.frameRate = count
		if fits(videoRetryWindow(plan, slower)) {
			return fitted{steps: slower, fits: true, budgetLoweredRate: true, beforeRate: beforeRate}
		}
	}
	return fitted{steps: beforeRate, beforeRate: beforeRate}
}

// refusedWindow is a window the camera refused, and how.
type refusedWindow struct {
	window  videoEnvelope
	refusal videoRefusal
}

// videoWindowSearch is the ladder's search for a window the camera accepts, a
// state machine: the caller carries out its move and reports back. The windows
// are the videoPlan's, from the best down, so whichever is accepted respects
// the caller's bounds and what the offer decodes.
//
// What makes it more than a loop is that a camera refuses for two reasons and
// publishes little about either:
//
//   - Unservable (no profile fits) calls for another shape of window. The
//     search gives up values in the order of retryDimensions, and with a
//     smaller size the frame rate starts at the top again.
//   - Capacity (no room) calls for a cheaper window or for an eviction. The
//     size goes down first; the frame rate only after an eviction failed,
//     since a rate below the camera's unpublished floor turns the refusal into
//     unservable. Then the rate before it is the floor.
//
// The encoder budget (fits) is only an estimate of the second kind. It saves
// asks, by fitToBudget, but it never costs anybody a stream: for that the
// camera has to say so itself.
//
// No refused window is asked again, but for one refused for capacity after an
// eviction. askLimit bounds the whole; the last ask is the certification
// window's if every refusal was unservable.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:194-454
// at 9df552b. A search is used by one goroutine at a time.
type videoWindowSearch struct {
	plan *videoPlan
	fits func(videoEnvelope) bool
	// asked went to the camera last; wanted is the same before the budget cut
	// it.
	asked, wanted videoRetrySteps
	budgetBefore  *videoRetrySteps
	limits        boundedLimits
	lastStep      *searchStep
	refused       []refusedWindow
	bestServable  *videoRetrySteps
	// capacityRefused is where afterRoom can go back to, nil when no refusal
	// since the last eviction was for capacity.
	capacityRefused *videoRetrySteps
	capacitySeen    bool
	budgetMoved     bool
	askLimit        int
	asks            int
	askedWindow     videoEnvelope
	lastRungAsked   bool
	move            videoSearchMove
}

// newVideoWindowSearch starts a search over plan; askLimit 0 is
// maxVideoAsks. Mirrors matterjs-server
// packages/ws-controller/src/camera/videoWindowSearch.ts:245-252 at 9df552b.
func newVideoWindowSearch(plan *videoPlan, fits func(videoEnvelope) bool, askLimit int) *videoWindowSearch {
	if askLimit == 0 {
		askLimit = maxVideoAsks
	}
	s := &videoWindowSearch{plan: plan, fits: fits, askLimit: askLimit, limits: boundedLimitsOf(plan), askedWindow: plan.envelope}
	s.move = s.settle(s.propose(videoRetrySteps{}, nil))
	return s
}

// asksLeft is asked before a stream is freed: with none left the room could
// not be used.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:258-261
// at 9df552b.
func (s *videoWindowSearch) asksLeft() int { return s.askLimit - s.asks }

// outcome sums the refusals of a failed search up in one. Capacity wins,
// because it can pass.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:263-269
// at 9df552b.
func (s *videoWindowSearch) outcome() videoRefusal {
	if s.capacitySeen {
		return refusedCapacity
	}
	return refusedUnservable
}

// budgetNarrowing is for the client: how much better its stream could be if
// the camera had the budget. ok is false when nothing was lost.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:271-284
// at 9df552b.
func (s *videoWindowSearch) budgetNarrowing(accepted videoEnvelope) (videoBudgetNarrowing, bool) {
	if !s.budgetMoved {
		return videoBudgetNarrowing{}, false
	}
	first := s.plan.envelope
	rateLowered := accepted.maxFrameRate < first.maxFrameRate
	sizeLowered := accepted.maxResolution.width < first.maxResolution.width ||
		accepted.maxResolution.height < first.maxResolution.height
	if !rateLowered && !sizeLowered {
		return videoBudgetNarrowing{}, false
	}
	var n videoBudgetNarrowing
	if rateLowered {
		n.maxFrameRate = first.maxFrameRate
	}
	if sizeLowered {
		n.maxResolution = first.maxResolution
	}
	return n, true
}

// refuse takes in the camera's refusal of the window asked last.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:286-289
// at 9df552b.
func (s *videoWindowSearch) refuse(refusal videoRefusal) {
	s.move = s.settle(s.answered(refusal))
}

// roomMade continues after a stream was freed. Mirrors matterjs-server
// packages/ws-controller/src/camera/videoWindowSearch.ts:291-294 at 9df552b.
func (s *videoWindowSearch) roomMade() {
	kept := s.refused[:0:0]
	for _, r := range s.refused {
		if r.refusal == refusedUnservable {
			kept = append(kept, r)
		}
	}
	s.refused = kept
	s.move = s.settle(s.afterRoom())
}

// noRoom continues after nothing could be freed. Mirrors matterjs-server
// packages/ws-controller/src/camera/videoWindowSearch.ts:296-305 at 9df552b.
func (s *videoWindowSearch) noRoom() {
	if s.lastRungAsked {
		s.move = s.settle(videoSearchMove{kind: moveGiveUp})
		return
	}
	var dims []retryDimension
	for _, d := range retryDimensions {
		if d.unpublishedFloor && d.chargesEncoder {
			dims = append(dims, d)
		}
	}
	s.move = s.settle(s.step(dims, refusedCapacity))
}

// settle runs after each move and may end the search: at askLimit, where the
// last ask goes to the certification window if no refusal was for capacity.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:307-333
// at 9df552b.
func (s *videoWindowSearch) settle(move videoSearchMove) videoSearchMove {
	cert := s.plan.certificationWindow
	lastRungOpen := cert != nil && !s.lastRungAsked && !s.capacitySeen && !s.wasRefused(*cert)
	if lastRungOpen && (move.kind == moveGiveUp || (move.kind == moveAsk && s.asksLeft() == 1)) {
		s.lastRungAsked = true
		return s.count(videoSearchMove{kind: moveAsk, window: *cert})
	}
	if move.kind == moveAsk {
		if s.asksLeft() == 0 {
			return videoSearchMove{kind: moveGiveUp}
		}
		return s.count(move)
	}
	return move
}

// count records an ask.
func (s *videoWindowSearch) count(move videoSearchMove) videoSearchMove {
	s.asks++
	s.askedWindow = move.window
	return move
}

// wasRefused reports whether the camera refused w in any way.
func (s *videoWindowSearch) wasRefused(w videoEnvelope) bool {
	for _, r := range s.refused {
		if sameVideoEnvelope(r.window, w) {
			return true
		}
	}
	return false
}

// afterRoom goes back to the best window the camera could serve, now that a
// stream was freed.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:335-349
// at 9df552b.
func (s *videoWindowSearch) afterRoom() videoSearchMove {
	if s.lastRungAsked {
		return videoSearchMove{kind: moveAsk, window: s.askedWindow}
	}
	best := s.wanted
	if s.bestServable != nil {
		best = *s.bestServable
	}
	capacityRefused := s.capacityRefused
	s.bestServable, s.capacityRefused = nil, nil
	move := s.propose(best, nil)
	if move.kind == moveAsk && s.wasRefused(move.window) {
		stepped := s.after(refusedUnservable)
		// Somebody lost a stream for this search, so it must use the room.
		if stepped.kind == moveGiveUp && capacityRefused != nil {
			return s.askAsIs(*capacityRefused)
		}
		return stepped
	}
	return move
}

// answered handles a refusal. Mirrors matterjs-server
// packages/ws-controller/src/camera/videoWindowSearch.ts:351-374 at 9df552b.
func (s *videoWindowSearch) answered(refusal videoRefusal) videoSearchMove {
	if refusal == refusedCapacity {
		s.capacitySeen = true
		if s.capacityRefused == nil {
			asked := s.asked
			s.capacityRefused = &asked
		}
	}
	s.refused = append(s.refused, refusedWindow{window: s.askedWindow, refusal: refusal})
	if s.lastRungAsked {
		if refusal == refusedCapacity {
			return videoSearchMove{kind: moveMakeRoom}
		}
		return videoSearchMove{kind: moveGiveUp}
	}
	if refusal == refusedUnservable && s.budgetBefore != nil {
		return s.askAsIs(*s.budgetBefore)
	}
	if last := s.lastStep; refusal == refusedUnservable && last != nil && last.dimension.unpublishedFloor &&
		s.refusalOf(last.from) == refusedCapacity {
		name := last.dimension.name
		if name == dimFrameRate {
			s.limits.frameRate = last.from.frameRate
		} else {
			s.limits.resolution = last.from.resolution
		}
		s.asked, s.wanted = last.from, last.from
		return s.after(refusedCapacity)
	}
	return s.after(refusal)
}

// after steps on from a refusal. Mirrors matterjs-server
// packages/ws-controller/src/camera/videoWindowSearch.ts:376-382 at 9df552b.
func (s *videoWindowSearch) after(refusal videoRefusal) videoSearchMove {
	if refusal == refusedUnservable {
		return s.step(retryDimensions, refusal)
	}
	if s.bestServable == nil {
		wanted := s.wanted
		s.bestServable = &wanted
	}
	var safe []retryDimension
	for _, d := range retryDimensions {
		if d.chargesEncoder && !d.unpublishedFloor {
			safe = append(safe, d)
		}
	}
	move := s.step(safe, refusedCapacity)
	if move.kind == moveGiveUp {
		return videoSearchMove{kind: moveMakeRoom}
	}
	return move
}

// step finds the next window worth asking, skipping refused ones. Where it
// starts depends on the refusal: from the wanted steps after unservable, for
// the budget to be applied afresh; from the asked ones after capacity, because
// then the next window must be cheaper than the last, and a smaller size must
// not be spent on a higher rate.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:384-416
// at 9df552b.
func (s *videoWindowSearch) step(dimensions []retryDimension, refusal videoRefusal) videoSearchMove {
	position := s.asked
	if refusal == refusedUnservable {
		position = s.wanted
	}
	for _, d := range dimensions {
		var limit int
		if d.name == dimBitRate {
			limit = bitRateSteps(s.plan, s.fitted(position).resolution)
		} else {
			limit = s.limits.of(d.name)
		}
		for count := position.of(d.name) + 1; count <= limit; count++ {
			next := position.with(d.name, count)
			if d.name == dimResolution && refusal == refusedUnservable {
				next = position
				next.resolution, next.frameRate = count, 0
				next.frameRateTarget, next.hasTarget = planFrameRate(s.plan, retryResolution(s.plan, count)), true
			}
			if s.isRefused(next) {
				position = next
				continue
			}
			return s.propose(next, &searchStep{from: position, dimension: d})
		}
	}
	s.asked = position
	return videoSearchMove{kind: moveGiveUp}
}

// propose asks within the budget.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:418-427
// at 9df552b.
func (s *videoWindowSearch) propose(wanted videoRetrySteps, last *searchStep) videoSearchMove {
	f := fitToBudget(s.plan, wanted, s.limits, s.fits)
	if f.steps != wanted {
		s.budgetMoved = true
	}
	s.wanted, s.asked, s.lastStep = wanted, f.steps, last
	s.budgetBefore = nil
	if f.budgetLoweredRate {
		before := f.beforeRate
		s.budgetBefore = &before
	}
	return videoSearchMove{kind: moveAsk, window: videoRetryWindow(s.plan, f.steps)}
}

// askAsIs asks past the budget.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:429-436
// at 9df552b.
func (s *videoWindowSearch) askAsIs(steps videoRetrySteps) videoSearchMove {
	s.wanted, s.asked, s.lastStep, s.budgetBefore = steps, steps, nil, nil
	return videoSearchMove{kind: moveAsk, window: videoRetryWindow(s.plan, steps)}
}

// fitted is fitToBudget with this search's plan and budget.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:438-441
// at 9df552b.
func (s *videoWindowSearch) fitted(steps videoRetrySteps) videoRetrySteps {
	return fitToBudget(s.plan, steps, s.limits, s.fits).steps
}

// isRefused tells whether proposing steps would come out at a refused window.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:443-447
// at 9df552b.
func (s *videoWindowSearch) isRefused(steps videoRetrySteps) bool {
	return s.wasRefused(videoRetryWindow(s.plan, s.fitted(steps)))
}

// refusalOf looks the window of these steps up among the refused ones; 0 is
// not refused.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:449-453
// at 9df552b.
func (s *videoWindowSearch) refusalOf(steps videoRetrySteps) videoRefusal {
	w := videoRetryWindow(s.plan, steps)
	var latest videoRefusal
	for _, r := range s.refused {
		if sameVideoEnvelope(r.window, w) {
			latest = r.refusal
		}
	}
	return latest
}

// firstVideoWindow is the start of a search, computed without one:
// findReusableVideoStream needs to know how good a new stream would be. ok
// false says that the free encoder budget carries no window.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:465-473
// at 9df552b.
func firstVideoWindow(plan *videoPlan, fits func(videoEnvelope) bool) (videoEnvelope, bool) {
	f := fitToBudget(plan, videoRetrySteps{}, boundedLimitsOf(plan), fits)
	if !f.fits {
		return videoEnvelope{}, false
	}
	return videoRetryWindow(plan, f.steps), true
}
