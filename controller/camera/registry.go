// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/sessionRegistry.ts (matterjs-server) — pin lifts are followed function by function.

// Structure: parallel to packages/ws-controller/src/controller/webRtcSessionTracking.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"context"
	"errors"
	"iter"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/internal/outbox"
)

// outcome is a result that arrives once: the Go form of the promises
// matterjs-server's registry hands around. Waiters block until it is
// resolved or their context ends.
type outcome[T any] struct {
	done  chan struct{}
	value T
	err   error
}

func newOutcome[T any]() *outcome[T] { return &outcome[T]{done: make(chan struct{})} }

// resolvedOutcome is an outcome that has already arrived.
func resolvedOutcome[T any](value T, err error) *outcome[T] {
	o := newOutcome[T]()
	o.resolve(value, err)
	return o
}

// resolve settles the outcome; it is called once.
func (o *outcome[T]) resolve(value T, err error) {
	o.value, o.err = value, err
	close(o.done)
}

// wait blocks until the outcome arrives or ctx ends.
func (o *outcome[T]) wait(ctx context.Context) (T, error) {
	select {
	case <-o.done:
		return o.value, o.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// deviceForgotSession reports whether an EndSession failed because the
// camera knows no such session: NotFound for any unknown id. Mirrors
// matterjs-server packages/ws-controller/src/controller/webRtcSessionTracking.ts:35-41
// at 9df552b.
func deviceForgotSession(err error) bool {
	var se *interaction.StatusError
	return errors.As(err, &se) && se.Status == contract.StatusNotFound
}

// endedOnDevice reads the answer to an EndSession as stop returns it.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionTracking.ts:43-52
// at 9df552b.
func endedOnDevice(err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case deviceForgotSession(err):
		return false, nil
	default:
		return false, err
	}
}

// invokeEndSession sends an EndSession and clears the local records if the
// camera has no session afterwards. The bool given to dropRecords is false
// when it had none before either. Records survive any other error, for a later
// attempt.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionTracking.ts:54-72
// at 9df552b.
func invokeEndSession(ctx context.Context, send func(context.Context) error, dropRecords func(deviceHeldSession bool)) error {
	err := send(ctx)
	switch {
	case err == nil:
		dropRecords(true)
	case deviceForgotSession(err):
		dropRecords(false)
	}
	return err
}

// sessionKey is how the wire addresses a session: the id is the node's
// (§11.4.5.1), a route has the endpoint too. It is not unique over time.
type sessionKey struct {
	target
	id uint16
}

// sessionOwner is where signals and events of a session go; clientSessionKey,
// if not empty, is what that client calls it.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:18-22,
// :499-504 at 9df552b.
type sessionOwner struct {
	connectionID     string
	clientSessionKey string
}

// sessionScope names a session's node, endpoint, owner connection and the
// owner's key for it. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:11-16 at 9df552b.
type sessionScope struct {
	target
	sessionOwner
}

// phase is where a session stands.
type phase uint8

const (
	// phaseStarting: the call that establishes it has not had it accepted.
	phaseStarting phase = iota
	// phaseOpen: the start was accepted; the end is announced to its owner.
	phaseOpen
	// phaseOver: it ended, and nothing more is told of it.
	phaseOver
)

// lifecycle is one session, from the start of the call that establishes it
// until it ended, and its identity: a callback delivered late acts on the
// session it names, not on the id, which may name a newer one by then.
//
// The scope never changes, and the id not once it is known; the other
// fields are the registry's, guarded by its lock.
type lifecycle struct {
	scope sessionScope
	// id is the camera's, once hasID.
	id    uint16
	hasID bool

	phase phase
	// refusal is why a start may not have its session, trackAccepted while
	// nothing speaks against it ([lifecycle.refuse]).
	refusal trackRefusal
	// settled closes when the establishing call ended, which may be after the
	// session was opened, or is over.
	settled chan struct{}
	// ending is the outcome of the EndSession of a start that gave its
	// session up.
	ending *outcome[bool]

	// listed: a report had the id, so a later one without it means something.
	listed bool
	// cameraEnded is what the camera said of the end, its first word;
	// endsInFlight counts the EndSessions whose answer it waits for.
	cameraEnded  *sessionEnd
	endsInFlight int
	// stopping is the EndSession a stop or a release sent; whoever comes
	// second waits for it as well.
	stopping *outcome[bool]
	// unreleased: the EndSession of its owner's release failed, so nobody
	// holds it any more and the leftover sweep may end it.
	unreleased bool
}

// key is the session's name on the wire, once the camera gave the id.
func (s *lifecycle) key() sessionKey { return sessionKey{s.scope.target, s.id} }

// has reports whether the camera gave the session the id of k.
func (s *lifecycle) has(k sessionKey) bool { return s.hasID && s.key() == k }

// trackRefusal is why track refused a start, the stronger reason the greater
// value. The caller then ends the session on the camera. Not so for
// superseded, where the id stands for somebody else's session.
type trackRefusal uint8

const (
	trackAccepted trackRefusal = iota
	// refusalStopped: its owner stopped it.
	refusalStopped
	// refusalClaimed: a release took it over, or its call is finished.
	refusalClaimed
	// refusalSuperseded: the camera gave its id to a newer session.
	refusalSuperseded
	// refusalAlreadyEnded is track's answer for one that is over, and no
	// reason a start has beforehand.
	refusalAlreadyEnded
)

// refuse gives the start a reason not to have its session; a weaker one than
// it has changes nothing.
func (s *lifecycle) refuse(why trackRefusal) { s.refusal = max(s.refusal, why) }

// happening is what a session is told by [lifecycle.next].
type happening uint8

const (
	// ends: the controller ends the session here, whatever the camera has.
	ends happening = iota
	// cameraEnds: the camera's End, or its report without the session.
	cameraEnds
	// endSent: an EndSession goes out. One of the next three follows it.
	endSent
	// endDone: the camera ended the session.
	endDone
	// endUnknown: the camera had no such session.
	endUnknown
	// endFailed: no answer to rely on.
	endFailed
)

// next takes in what happened, with the end it means, and returns the end to
// announce, nil for none. It is the one place a session becomes over.
//
// The camera's own word waits while an EndSession is under way, whose answer
// says who ended the session: the one who asked, unless the camera had no such
// session any more, which makes its word the truer one. Of a session that was
// never open the end is told only when the camera had it and the controller did
// not release it itself; its start fails and tells its owner.
func (s *lifecycle) next(h happening, end sessionEnd) *sessionEnd {
	switch h {
	case endSent:
		s.endsInFlight++
	case endDone, endUnknown, endFailed:
		s.endsInFlight--
	case cameraEnds:
		if s.cameraEnded == nil {
			s.cameraEnded = &end
		}
	case ends:
	}
	open := s.phase == phaseOpen
	switch {
	case s.phase == phaseOver:
		return nil
	case h == ends, h == endDone, h == endUnknown:
		s.phase = phaseOver
		switch {
		case !open && (h != endDone || end.cause == endReleased):
			return nil
		case open && h == endUnknown && s.cameraEnded != nil:
			return s.cameraEnded
		}
		return &end
	case open && s.cameraEnded != nil && s.endsInFlight == 0:
		s.phase = phaseOver
		return s.cameraEnded
	}
	return nil
}

// claimedSessions is claim's result: what to stop, and what to wait for.
type claimedSessions struct {
	tracked  []*lifecycle
	starting []<-chan struct{}
}

// sessionRegistry is the controller's one account of its camera sessions.
// Several sources tell of an end, in any order: hosts, the camera's reports
// and End commands, a reboot that reuses ids, a removed node. Each session
// makes one event of them ([lifecycle.next]), with the cause a user would give:
// who asked, when somebody asked and the camera obeyed, else what the camera
// reported. The registry finds the sessions and delivers the events.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:89-497
// at 9df552b in its outcomes and their order.
//
// It is safe for concurrent use. announce and vanished run outside the
// registry's lock, in the order the registry decided them, on the
// goroutine of the call that decided them or of a call delivering at the
// same time; they may call into the registry.
type sessionRegistry struct {
	announce func(cameraSessionEnded)
	// vanished lets the local requestor drop a session that ended by a report.
	// In all other cases it saw an EndSession or an End.
	vanished func(*lifecycle, sessionEndCause)

	mu sync.Mutex
	// tracked are the open sessions, in the order they opened; starts are the
	// ones an establishing call runs for, in the order they began. A session
	// can be in both.
	tracked ordered.Map[sessionKey, *lifecycle]
	starts  []*lifecycle
	outbox  outbox.Queue
	// closed: the Service's Close claimed every session; a start that
	// registers later is refused.
	closed bool
}

// newSessionRegistry is a registry calling announce for every end and
// vanished for an open session a report dropped.
func newSessionRegistry(announce func(cameraSessionEnded), vanished func(*lifecycle, sessionEndCause)) *sessionRegistry {
	return &sessionRegistry{announce: announce, vanished: vanished}
}

// unlock releases the lock and delivers the queued callbacks, unless a
// call already delivers, which then delivers these too.
func (r *sessionRegistry) unlock() {
	r.mu.Unlock()
	r.outbox.Deliver(false)
}

// The functions from here to begin run with mu held.

// tell passes on what happened to s and queues the end it makes. A session
// that was not open is announced without an owner, for the other listeners.
func (r *sessionRegistry) tell(s *lifecycle, h happening, end sessionEnd) {
	open := s.phase == phaseOpen
	told := s.next(h, end)
	if told == nil {
		return
	}
	e := cameraSessionEnded{sessionEnd: *told, sessionKey: s.key(), life: s}
	if open {
		e.sessionOwner = s.scope.sessionOwner
		if held, _ := r.tracked.Get(s.key()); held == s {
			r.tracked.Delete(s.key())
		}
	}
	r.announceEnd(e)
	// The local requestor saw an End and an EndSession, not a report.
	if (h == cameraEnds || h == endFailed) && told.cause != endPeer {
		r.outbox.Add(func() { r.vanished(s, e.cause) })
	}
}

// announceEnd queues the announcement of an end; one without an owner is
// for every connection that follows cameras.
func (r *sessionRegistry) announceEnd(e cameraSessionEnded) {
	r.outbox.Add(func() { r.announce(e) })
}

// sessions are the open sessions, then the starts, each with the table it
// comes from; one that is both comes twice.
func (r *sessionRegistry) sessions() iter.Seq2[*lifecycle, phase] {
	return func(yield func(*lifecycle, phase) bool) {
		for s := range r.tracked.Values() {
			if !yield(s, phaseOpen) {
				return
			}
		}
		for _, s := range r.starts {
			if !yield(s, phaseStarting) {
				return
			}
		}
	}
}

// starting reports whether the call that establishes s runs.
func (r *sessionRegistry) starting(s *lifecycle) bool { return slices.Contains(r.starts, s) }

// named is the session the id names now, an open one or a start.
func (r *sessionRegistry) named(k sessionKey) *lifecycle {
	if s, ok := r.tracked.Get(k); ok {
		return s
	}
	for _, s := range r.starts {
		if s.has(k) && s.refusal != refusalSuperseded {
			return s
		}
	}
	return nil
}

// keyInUse reports whether a session of the owner has its key.
func (r *sessionRegistry) keyInUse(owner sessionOwner) bool {
	for s := range r.sessions() {
		if s.scope.sessionOwner == owner {
			return true
		}
	}
	return false
}

// free takes the id k from the sessions that have it, but from to: the camera
// gave it out anew. An open one ends as camera_restarted, a start is
// superseded.
func (r *sessionRegistry) free(k sessionKey, to *lifecycle) {
	if lost, ok := r.tracked.Get(k); ok {
		r.tell(lost, ends, sessionEnd{cause: endCameraRestarted})
	}
	for _, s := range r.starts {
		if s != to && s.has(k) {
			s.refuse(refusalSuperseded)
		}
	}
}

// begin registers a session being established; the caller finishes it, however
// its call ends. The key check and the registration are one step under the
// lock, so two concurrent starts of a connection cannot both register one key.
// It refuses a key (non-empty) that already names a session of the connection,
// whatever node that is on — commands and events carry the key without the
// node —, and every start once the registry is closed.
func (r *sessionRegistry) begin(scope sessionScope) (*lifecycle, error) {
	r.mu.Lock()
	defer r.unlock()
	if r.closed {
		return nil, ErrClosed
	}
	if scope.clientSessionKey != "" && r.keyInUse(scope.sessionOwner) {
		return nil, invalidArguments("Key %q is taken: the owner has a session of that name, starting or open", scope.clientSessionKey)
	}
	s := &lifecycle{scope: scope, settled: make(chan struct{})}
	r.starts = append(r.starts, s)
	return s, nil
}

// closeStarts refuses every start from now on; the claim that follows sees
// every start registered before.
func (r *sessionRegistry) closeStarts() {
	r.mu.Lock()
	r.closed = true
	r.unlock()
}

// claimRefusal lets a start find out early, before the camera has work with
// it, that somebody claimed it and track would refuse.
func (r *sessionRegistry) claimRefusal(s *lifecycle) trackRefusal {
	r.mu.Lock()
	defer r.unlock()
	if !r.starting(s) {
		return refusalClaimed
	}
	return s.refusal
}

// established records the camera's id for the start, and must run before the
// requestor accepts signals for it. As with issued, older holders of the id
// are cleared: a rebooted camera counts from 0 again.
func (r *sessionRegistry) established(s *lifecycle, id uint16) {
	r.mu.Lock()
	defer r.unlock()
	r.free(sessionKey{s.scope.target, id}, s)
	if r.starting(s) {
		s.id, s.hasID = id, true
	}
}

// issued is called for a session of the raw provider route. That its id is
// free on the camera proves the registry wrong about any session it still has
// under it.
func (r *sessionRegistry) issued(k sessionKey) {
	r.mu.Lock()
	defer r.unlock()
	r.free(k, nil)
}

// track is the end of a successful start: the session is open. On a refusal
// the caller has to clean up as [trackRefusal] says.
func (r *sessionRegistry) track(s *lifecycle) trackRefusal {
	r.mu.Lock()
	defer r.unlock()
	switch {
	case !r.starting(s):
		return refusalClaimed
	case s.refusal != trackAccepted:
		return s.refusal
	case s.phase == phaseOver || s.cameraEnded != nil:
		return refusalAlreadyEnded
	}
	s.phase = phaseOpen
	r.tracked.Set(s.key(), s)
	return trackAccepted
}

// finish ends the start's call and wakes who waits for it, a release or
// givenUp. Call it last: they take the session for dealt with.
func (r *sessionRegistry) finish(s *lifecycle) {
	r.mu.Lock()
	defer r.unlock()
	if r.starting(s) {
		r.starts = slices.DeleteFunc(r.starts, func(o *lifecycle) bool { return o == s })
		close(s.settled)
	}
}

// find looks a session up by the caller's own key, not by id. While a session
// is both starting and open it is found as open, as it can be stopped
// directly; the bool tells which it is.
func (r *sessionRegistry) find(scope sessionScope) (s *lifecycle, tracked bool) {
	r.mu.Lock()
	defer r.unlock()
	for s, as := range r.sessions() {
		if s.scope == scope {
			return s, as == phaseOpen
		}
	}
	return nil, false
}

// releaseFailed leaves s to the leftover sweep, unless it ended meanwhile; it
// reports which. s is nil for a session the registry never had.
func (r *sessionRegistry) releaseFailed(s *lifecycle) bool {
	r.mu.Lock()
	defer r.unlock()
	if s == nil || r.named(s.key()) != s {
		return false
	}
	s.unreleased = true
	return true
}

// unreleased is the session k names when its release failed, else nil.
func (r *sessionRegistry) unreleased(k sessionKey) *lifecycle {
	r.mu.Lock()
	defer r.unlock()
	if s := r.named(k); s != nil && s.unreleased {
		return s
	}
	return nil
}

// knows reports whether the id names a session of the registry (named).
func (r *sessionRegistry) knows(k sessionKey) bool {
	return r.holder(k) != nil
}

// holder is the session the id names, nil for none.
func (r *sessionRegistry) holder(k sessionKey) *lifecycle {
	r.mu.Lock()
	defer r.unlock()
	return r.named(k)
}

// ended reports whether s has ended on the camera, as far as the registry
// heard, or lost its id to a newer session. An end is announced later than the
// camera's own word while an EndSession is under way (next); here that word
// counts at once.
func (r *sessionRegistry) ended(s *lifecycle) bool {
	r.mu.Lock()
	defer r.unlock()
	return s.phase == phaseOver || s.cameraEnded != nil || s.refusal == refusalSuperseded
}

// names reports whether the session's id still names it.
func (r *sessionRegistry) names(s *lifecycle) bool {
	r.mu.Lock()
	defer r.unlock()
	return s != nil && r.named(s.key()) == s
}

// signallingOwner routes the camera's signals to a connection, from the moment
// established was called; before that, for an id used through the raw provider
// route, and after the end there is nobody.
func (r *sessionRegistry) signallingOwner(k sessionKey) (sessionOwner, bool) {
	r.mu.Lock()
	defer r.unlock()
	if s := r.named(k); s != nil {
		return s.scope.sessionOwner, true
	}
	return sessionOwner{}, false
}

// cancel is the owner stopping a session it is still establishing: track
// refuses it with refusalStopped, so the establishing call ends it, and
// givenUp waits for that. false when the call already finished.
func (r *sessionRegistry) cancel(s *lifecycle) bool {
	r.mu.Lock()
	defer r.unlock()
	if !r.starting(s) {
		return false
	}
	s.refuse(refusalStopped)
	return true
}

// gaveUp records how the EndSession of a refused start went; givenUp
// answers with it.
func (r *sessionRegistry) gaveUp(s *lifecycle, ending *outcome[bool]) {
	r.mu.Lock()
	defer r.unlock()
	if r.starting(s) {
		s.ending = ending
	}
}

// givenUp is for the stop of a session still starting: it waits for finish and
// hands on the answer of the EndSession the start sent. No EndSession (gaveUp
// was not called) is false.
func (s *lifecycle) givenUp(ctx context.Context) (bool, error) {
	select {
	case <-s.settled:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	// ending is written under the lock before finish closes settled, and
	// never after.
	if s.ending == nil {
		return false, nil
	}
	return s.ending.wait(ctx)
}

// stop is every way to end a session on purpose, a host's as well as a
// release. Callers that come while one is under way wait for its answer. The
// session stays in the registry when the camera's answer is neither success
// nor NotFound, so the caller can repeat. An id the registry does not know is
// sent too, since the camera may know it.
func (r *sessionRegistry) stop(ctx context.Context, k sessionKey, end sessionEnd, send func(context.Context) error) (bool, error) {
	if join := r.joinStop(func() *lifecycle { return r.named(k) }); join != nil {
		return join(ctx, end, send)
	}
	return endedOnDevice(r.sendEnd(ctx, nil, k, end, send))
}

// stopOf is stop for this session: when its id no longer names it — the
// camera ended it and handed the id to a newer session — it sends nothing
// and reports named false, so the newer session is not ended in its
// place.
func (r *sessionRegistry) stopOf(ctx context.Context, s *lifecycle, end sessionEnd, send func(context.Context) error) (named bool, err error) {
	if s == nil {
		return false, nil
	}
	join := r.joinStop(func() *lifecycle {
		if r.named(s.key()) != s {
			return nil
		}
		return s
	})
	if join == nil {
		return false, nil
	}
	_, err = join(ctx, end, send)
	return true, err
}

// stopFunc stops a session with its first caller's EndSession, or waits for
// the one under way.
type stopFunc func(ctx context.Context, end sessionEnd, send func(context.Context) error) (bool, error)

// joinStop is the stop of the session find returns, nil for none. find runs with
// the lock held. The caller has to run the stop.
func (r *sessionRegistry) joinStop(find func() *lifecycle) stopFunc {
	r.mu.Lock()
	defer r.unlock()
	s := find()
	if s == nil {
		return nil
	}
	if shared := s.stopping; shared != nil {
		return func(ctx context.Context, _ sessionEnd, _ func(context.Context) error) (bool, error) {
			return shared.wait(ctx)
		}
	}
	stopping := newOutcome[bool]()
	s.stopping = stopping
	return func(ctx context.Context, end sessionEnd, send func(context.Context) error) (bool, error) {
		ended, err := endedOnDevice(r.sendEnd(ctx, s, s.key(), end, send))
		r.mu.Lock()
		s.stopping = nil
		r.unlock()
		stopping.resolve(ended, err)
		return ended, err
	}
}

// endSession is a host's own EndSession, a raw provider command: it is sent
// also while a stop is in flight, and its error is the caller's. What it
// does to the session is what stop does.
func (r *sessionRegistry) endSession(ctx context.Context, k sessionKey, end sessionEnd, send func(context.Context) error) error {
	r.mu.Lock()
	s := r.named(k)
	r.unlock()
	return r.sendEnd(ctx, s, k, end, send)
}

// sendEnd is the one place an EndSession is sent from; end is what its success
// means. s is nil for an id the registry does not know, whose end is announced
// when the camera had it.
func (r *sessionRegistry) sendEnd(ctx context.Context, s *lifecycle, k sessionKey, end sessionEnd, send func(context.Context) error) error {
	if s != nil {
		r.mu.Lock()
		r.tell(s, endSent, end)
		r.unlock()
	}
	err := send(ctx)
	answer := endFailed
	if held, failed := endedOnDevice(err); held {
		answer = endDone
	} else if failed == nil {
		answer = endUnknown
	}
	r.mu.Lock()
	defer r.unlock()
	switch {
	case s != nil:
		r.tell(s, answer, end)
	case answer == endDone:
		r.announceEnd(cameraSessionEnded{sessionEnd: end, sessionKey: k})
	}
	return err
}

// peerEnded takes in the camera's End command and tells the caller whether it
// hit an open session. The end is announced here or, with an EndSession in
// flight, by its answer.
func (r *sessionRegistry) peerEnded(k sessionKey, reason uint8, hasReason bool) bool {
	r.mu.Lock()
	defer r.unlock()
	s := r.named(k)
	if s == nil {
		return false
	}
	open := s.phase == phaseOpen
	r.tell(s, cameraEnds, sessionEnd{cause: endPeer, reason: reason, hasReason: hasReason})
	return open
}

// reconcile takes in a report of CurrentSessions. present has the ids of this
// controller only. A session missing from it counts as ended only when listed,
// for the first reports after a start may predate it.
func (r *sessionRegistry) reconcile(t target, present map[uint16]bool, cause sessionEndCause) {
	r.mu.Lock()
	defer r.unlock()
	for s := range r.sessions() {
		switch {
		case s.scope.target != t || !s.hasID:
		case present[s.id]:
			s.listed = true
		case s.listed:
			r.tell(s, cameraEnds, sessionEnd{cause: cause})
		}
	}
}

// forgetNode ends every session with a node that left the fabric, with the
// cause node_removed; its starts will be refused.
func (r *sessionRegistry) forgetNode(nodeID datatype.NodeID) {
	r.mu.Lock()
	defer r.unlock()
	for s := range r.sessions() {
		if s.scope.nodeID == nodeID {
			r.tell(s, ends, sessionEnd{cause: endNodeRemoved})
		}
	}
}

// abandon ends a session here whose EndSession failed: an open one is
// announced with end, one still being established is over, so its start gives
// it up. A session that already ended stays as it is.
func (r *sessionRegistry) abandon(s *lifecycle, end sessionEnd) {
	r.mu.Lock()
	defer r.unlock()
	r.tell(s, ends, end)
}

// claim hands every session of scope to a release. The open ones it has to
// stop itself; a start cannot be stopped from outside, so it gets the mark
// that makes track refuse it.
func (r *sessionRegistry) claim(matches func(sessionScope) bool) claimedSessions {
	r.mu.Lock()
	defer r.unlock()
	var out claimedSessions
	for s, as := range r.sessions() {
		switch {
		case !matches(s.scope):
		case as == phaseOpen:
			out.tracked = append(out.tracked, s)
		default:
			s.refuse(refusalClaimed)
			out.starting = append(out.starting, s.settled)
		}
	}
	return out
}
