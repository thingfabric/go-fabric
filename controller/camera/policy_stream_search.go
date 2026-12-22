// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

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
// at 0bd06f2.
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

// maxVideoAsks bounds a search and so the time the endpoint is locked. It
// leaves room for a camera that refuses everything from 8 Mbit/s down to 1: 1
// ask, 22 for the bit rate, 2 for the frame rate, and for 2 smaller sizes 3
// each, 31 in all.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:24-31
// at 0bd06f2.
const maxVideoAsks = 32

// boundedLimits are the step counts of frame rate and size; with bitRateSteps
// they make every search finite.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:33-40
// at 0bd06f2.
type boundedLimits struct {
	frameRate, resolution int
}

var defaultBoundedLimits = boundedLimits{frameRate: 2, resolution: 2}

// of is the limit of a bounded dimension.
func (l boundedLimits) of(d videoRetryDimension) int {
	if d == dimFrameRate {
		return l.frameRate
	}
	return l.resolution
}

// bitRateSteps is how often the bit rate can be halved before it is at the
// floor for the size (planBitRateFloor). A constant would end the search too
// early on a camera with a low limit it does not state; one tested has 2
// Mbit/s.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:42-54
// at 0bd06f2.
func bitRateSteps(plan *videoPlan, resolutionSteps int) int {
	// A floor below 0 would hold the halving at 0 forever; the camera's
	// rates are saturated, never negative, so 0 is only the guard (review
	// II, R2-P6-bound-2250).
	floor := max(planBitRateFloor(plan, retryResolution(plan, resolutionSteps)), 0)
	steps := 0
	for rate := plan.envelope.maxBitRate; rate > floor; rate = max(floor, rate/2) {
		steps++
	}
	return steps
}

// retryDimension is what the search knows of a value it lowers.
// unpublishedFloor: it can go too low unnoticed, unlike the resolution, which
// has MinViewport, and the bit rate, which has the trade-off points.
// chargesEncoder: lowering it helps against a capacity refusal
// (MaxEncodedPixelRate, §11.2.7.2).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:56-68
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:70-80
// at 0bd06f2.
var retryDimensions = []retryDimension{
	{name: dimBitRate, unpublishedFloor: false, chargesEncoder: false},
	{name: dimFrameRate, unpublishedFloor: true, chargesEncoder: true},
	{name: dimResolution, unpublishedFloor: false, chargesEncoder: true},
}

// videoRetryWindow makes the window out of steps, each ceiling stopping at its
// floor.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:82-96
// at 0bd06f2.
func videoRetryWindow(plan *videoPlan, steps videoRetrySteps) videoEnvelope {
	env := plan.envelope
	maxResolution := retryResolution(plan, steps.resolution)
	frameRate := env.maxFrameRate
	if steps.hasTarget {
		frameRate = steps.frameRateTarget
	}
	for range steps.frameRate {
		frameRate = max(plan.frameRateFloor, frameRate/2)
	}
	minBitRate := planBitRateFloor(plan, maxResolution)
	maxBitRate := env.maxBitRate
	for range steps.bitRate {
		maxBitRate = max(minBitRate, maxBitRate/2)
	}
	w := withFrameRate(env, frameRate)
	w.maxResolution, w.minBitRate, w.maxBitRate = maxResolution, minBitRate, maxBitRate
	return w
}

// retryResolution is the plan's frame size after steps halvings. Mirrors
// matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:98-102
// at 0bd06f2.
func retryResolution(plan *videoPlan, steps int) resolution {
	r := plan.envelope.maxResolution
	for range steps {
		r = halveResolution(r, plan.envelope.minResolution)
	}
	return r
}

// videoRefusal is the camera's refusal as the search sees it:
// DynamicConstraintError is unservable, ResourceExhausted capacity. The latter
// is good news in a way, as the reference camera app looks at its profiles
// before its resources: there is one for the window.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:104-109
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:116-120
// at 0bd06f2.
type videoSearchMove struct {
	kind   moveKind
	window videoEnvelope
}

// fitted is fitToBudget's answer. steps is to be asked; fits tells whether the
// budget carries it. If the rate had to go down, beforeRate is where the
// search picks up again when the camera shows the budget was wrong.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:122-129
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:131-157
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:159-418
// at 0bd06f2. A search is used by one goroutine at a time.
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
// packages/ws-controller/src/camera/videoWindowSearch.ts:210-216 at 0bd06f2.
func newVideoWindowSearch(plan *videoPlan, fits func(videoEnvelope) bool, askLimit int) *videoWindowSearch {
	if askLimit == 0 {
		askLimit = maxVideoAsks
	}
	s := &videoWindowSearch{plan: plan, fits: fits, askLimit: askLimit, limits: defaultBoundedLimits, askedWindow: plan.envelope}
	s.move = s.settle(s.propose(videoRetrySteps{}, nil))
	return s
}

// asksLeft is asked before a stream is freed: with none left the room could
// not be used.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:222-225
// at 0bd06f2.
func (s *videoWindowSearch) asksLeft() int { return s.askLimit - s.asks }

// outcome sums the refusals of a failed search up in one. Capacity wins,
// because it can pass.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:227-233
// at 0bd06f2.
func (s *videoWindowSearch) outcome() videoRefusal {
	if s.capacitySeen {
		return refusedCapacity
	}
	return refusedUnservable
}

// budgetNarrowing is for the client: how much better its stream could be if
// the camera had the budget. ok is false when nothing was lost.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:235-248
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:250-253
// at 0bd06f2.
func (s *videoWindowSearch) refuse(refusal videoRefusal) {
	s.move = s.settle(s.answered(refusal))
}

// roomMade continues after a stream was freed. Mirrors matterjs-server
// packages/ws-controller/src/camera/videoWindowSearch.ts:255-258 at 0bd06f2.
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
// packages/ws-controller/src/camera/videoWindowSearch.ts:260-269 at 0bd06f2.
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

// settle has the last word on a move: it stops the search at askLimit and
// saves the last ask for the certification window, which is pointless once a
// refusal was for capacity.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:271-297
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:299-313
// at 0bd06f2.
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
// packages/ws-controller/src/camera/videoWindowSearch.ts:315-338 at 0bd06f2.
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
// packages/ws-controller/src/camera/videoWindowSearch.ts:340-346 at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:348-380
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:382-391
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:393-400
// at 0bd06f2.
func (s *videoWindowSearch) askAsIs(steps videoRetrySteps) videoSearchMove {
	s.wanted, s.asked, s.lastStep, s.budgetBefore = steps, steps, nil, nil
	return videoSearchMove{kind: moveAsk, window: videoRetryWindow(s.plan, steps)}
}

// fitted is fitToBudget with this search's plan and budget.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:402-405
// at 0bd06f2.
func (s *videoWindowSearch) fitted(steps videoRetrySteps) videoRetrySteps {
	return fitToBudget(s.plan, steps, s.limits, s.fits).steps
}

// isRefused tells whether proposing steps would come out at a refused window.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:407-411
// at 0bd06f2.
func (s *videoWindowSearch) isRefused(steps videoRetrySteps) bool {
	return s.wasRefused(videoRetryWindow(s.plan, s.fitted(steps)))
}

// refusalOf looks the window of these steps up among the refused ones; 0 is
// not refused.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:413-417
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:429-437
// at 0bd06f2.
func firstVideoWindow(plan *videoPlan, fits func(videoEnvelope) bool) (videoEnvelope, bool) {
	f := fitToBudget(plan, videoRetrySteps{}, defaultBoundedLimits, fits)
	if !f.fits {
		return videoEnvelope{}, false
	}
	return videoRetryWindow(plan, f.steps), true
}
