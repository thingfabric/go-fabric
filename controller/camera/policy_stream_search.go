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

// videoRetrySteps are the halvings of a videoPlan's ceilings, one number each.
// The frame rate is halved from the plan's first rate, or from frameRateTarget
// when hasTarget: a smaller frame size, taken because the camera could not
// serve a window, begins with the highest rate possible at that size.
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

// maxVideoAsks limits the requests of one search, repeats after an eviction
// included, and with them the time the endpoint is locked. It is not reached
// by a camera that refuses every window, if the search starts at 8 Mbit/s or
// less. That takes 31 requests at most: the first, 22 for the bit rate (halved
// from 8 Mbit/s down to 1), 2 for the frame rate, and 3 for each of 2 smaller
// sizes, the size itself and its 2 frame rates.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:24-31
// at 0bd06f2.
const maxVideoAsks = 32

// boundedLimits is the number of steps for the frame rate and the frame size,
// which makes the search end when every window is refused. The bit rate has no
// fixed number (bitRateSteps).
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

// bitRateSteps is the number of halvings from the plan's bit rate to the least
// one for the frame size after resolutionSteps steps, which its trade-off
// point gives. It is computed because no constant would do: a camera does not
// state the upper limit of a profile, and in a test one had 2 Mbit/s.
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

// retryDimension is a dimension with two traits. unpublishedFloor: the camera
// does not say what its lowest value is, so a step down can end at a window it
// cannot serve; for the resolution it does say it (MinViewport), and for the
// bit rate (the trade-off point). chargesEncoder: a lower value takes less of
// the encoder budget, MaxEncodedPixelRate (§11.2.7.2).
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:56-68
// at 0bd06f2.
type retryDimension struct {
	name             videoRetryDimension
	unpublishedFloor bool
	chargesEncoder   bool
}

// retryDimensions is what to lower, in this order, when the camera cannot
// serve a window. The bit rate is the first, because a profile's upper limit
// for it is in no attribute; the frame rate follows. The frame size is the
// last, so a stream loses it only when nothing else helps.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:70-80
// at 0bd06f2.
var retryDimensions = []retryDimension{
	{name: dimBitRate, unpublishedFloor: false, chargesEncoder: false},
	{name: dimFrameRate, unpublishedFloor: true, chargesEncoder: true},
	{name: dimResolution, unpublishedFloor: false, chargesEncoder: true},
}

// videoRetryWindow applies steps to the plan's window; a ceiling that has
// reached its floor stays there.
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

// videoRefusal is why the camera refused a window. DynamicConstraintError is
// unservable: no profile covers it. ResourceExhausted is capacity: a profile
// does, since the reference camera app looks at those before its resources,
// and only room is missing. What the encoder budget says of a window is a
// forecast and never a refusal.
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

// The three moves: ask the camera for a window; make room, and report back
// with roomMade if a stream could be freed and with noRoom if not; give up.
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

// fitted is the result of fitToBudget: the steps to ask; whether their window
// is within the budget; whether the frame rate is lower than wanted because of
// the budget, not of the camera; and the steps as they were when only the size
// had been lowered for the budget (steps itself when the rate was not).
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:122-129
// at 0bd06f2.
type fitted struct {
	steps             videoRetrySteps
	fits              bool
	budgetLoweredRate bool
	beforeRate        videoRetrySteps
}

// fitToBudget finds the window to ask when wanted is above the free encoder
// budget. It lowers the frame size and keeps the rate; if the smallest size is
// still too much, it lowers the rate too. If that does not help either, it
// returns the smallest size with the rate of wanted and leaves the decision to
// the camera.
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

// videoWindowSearch decides which window of a videoPlan to ask next; no other
// code changes a window. It begins with the best. As all of them are part of
// the plan, none is outside of the caller's bounds or of what the offer
// decodes.
//
//   - fits, the encoder budget, is a forecast. If it is against a window,
//     fitToBudget's is asked in its place, but no stream is freed for it: that
//     takes a ResourceExhausted from the camera.
//   - The search does not repeat a refused window; what counts is the window
//     after fitToBudget. One refused as unservable is out for good, one
//     refused for capacity can come again after room was made.
//   - The bit rate floor belongs to the frame size: it is that of the size's
//     trade-off point. The halvings of the bit rate are kept when the size
//     changes.
//   - After unservable, the first of retryDimensions with a step left is
//     lowered. If that is the frame size, the frame rate goes back up to what
//     the smaller size allows.
//   - After capacity, the frame rate is kept, as its floor is unknown, and a
//     dimension with a known floor and a share in the encoder budget is
//     lowered. If there is none, room is asked for, and only when that fails
//     is a dimension with an unknown floor lowered.
//   - If the camera then answers unservable to the lower frame rate, that was
//     below its floor: the rate goes back to the one before, which is the
//     limit from there on.
//   - The certification window is the last to be asked, once, provided that
//     all refusals were unservable: either no step is left, or one ask is, by
//     askLimit.
//   - There are askLimit asks at most.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:159-418
// at 0bd06f2. A search is used by one goroutine at a time.
type videoWindowSearch struct {
	plan *videoPlan
	fits func(videoEnvelope) bool
	// asked are the steps of the last ask; wanted are those it would have had
	// without the budget.
	asked, wanted videoRetrySteps
	budgetBefore  *videoRetrySteps
	limits        boundedLimits
	lastStep      *searchStep
	refused       []refusedWindow
	bestServable  *videoRetrySteps
	// capacityRefused are the best steps refused for capacity since a stream
	// was last freed; the camera could serve them.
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

// asksLeft is how many windows may still be asked; without any left, a freed
// stream would be of no use.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:222-225
// at 0bd06f2.
func (s *videoWindowSearch) asksLeft() int { return s.askLimit - s.asks }

// outcome is the refusal to report after a search without a stream. One
// refusal for capacity is enough to make it capacity: that window would do if
// the camera had room.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:227-233
// at 0bd06f2.
func (s *videoWindowSearch) outcome() videoRefusal {
	if s.capacitySeen {
		return refusedCapacity
	}
	return refusedUnservable
}

// budgetNarrowing is what the budget took from the first window, by its
// ceilings before; ok is false when it took nothing.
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

// refuse records that the camera refused the window asked last.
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

// settle is applied to each move before it is returned. It holds the ask
// limit, and it puts the certification window in at the end, if no refusal was
// for capacity.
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

// afterRoom asks again, now that there is room, for capacityRefused, fitted to
// the new budget.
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
		// One ask at least must follow, or the stream was freed for nothing.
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

// step lowers a dimension until the window is one the camera has not refused;
// the next step goes on from there. After an unservable refusal it starts at
// what the search wanted, and the budget is applied anew. After one for
// capacity it starts at what was asked: the next window has to take less of
// the encoder than that one, so a smaller size does not bring a higher frame
// rate.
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

// propose is an ask for wanted as fitToBudget changes it.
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

// askAsIs is an ask for exactly these steps, without the budget's say.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:393-400
// at 0bd06f2.
func (s *videoWindowSearch) askAsIs(steps videoRetrySteps) videoSearchMove {
	s.wanted, s.asked, s.lastStep, s.budgetBefore = steps, steps, nil, nil
	return videoSearchMove{kind: moveAsk, window: videoRetryWindow(s.plan, steps)}
}

// fitted is fitToBudget for steps with the search's plan and budget.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:402-405
// at 0bd06f2.
func (s *videoWindowSearch) fitted(steps videoRetrySteps) videoRetrySteps {
	return fitToBudget(s.plan, steps, s.limits, s.fits).steps
}

// isRefused reports whether an ask for steps would repeat a refused window,
// the budget considered.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:407-411
// at 0bd06f2.
func (s *videoWindowSearch) isRefused(steps videoRetrySteps) bool {
	return s.wasRefused(videoRetryWindow(s.plan, s.fitted(steps)))
}

// refusalOf is how the camera last refused the window of these steps, 0 when
// it did not.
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

// firstVideoWindow is the window a search would ask first, by the free encoder
// budget. ok is false when the budget is too small for each of them; a stream
// is then to be had only in another's place, or from a camera that can do more
// than the budget says.
// Mirrors matterjs-server packages/ws-controller/src/camera/videoWindowSearch.ts:429-437
// at 0bd06f2.
func firstVideoWindow(plan *videoPlan, fits func(videoEnvelope) bool) (videoEnvelope, bool) {
	f := fitToBudget(plan, videoRetrySteps{}, defaultBoundedLimits, fits)
	if !f.fits {
		return videoEnvelope{}, false
	}
	return videoRetryWindow(plan, f.steps), true
}
