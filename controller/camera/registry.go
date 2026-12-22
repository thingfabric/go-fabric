// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/ordered"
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
// at 0bd06f2.
func deviceForgotSession(err error) bool {
	var se *interaction.StatusError
	return errors.As(err, &se) && se.Status == contract.StatusNotFound
}

// endedOnDevice is true when the device ended the session, false when it
// answered NotFound; any other failure is returned. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionTracking.ts:43-52 at
// 0bd06f2.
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

// invokeEndSession sends an EndSession and drops the local records on
// success (deviceHeldSession true) and on deviceForgotSession (false); any
// other failure keeps them, so a later stop, disconnect or shutdown still
// ends the session. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionTracking.ts:54-72 at
// 0bd06f2.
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

// sessionKey names a session on the wire: WebRTCSessionID is unique per
// node (§11.4.5.1), and every route names a session by the endpoint too.
// The camera hands the id of a lost session out again.
type sessionKey struct {
	target
	id uint16
}

// sessionOwner is who receives a session's signalling, and the name that
// connection gave the session ("" for none). Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:18-22, :499-504 at
// 0bd06f2.
type sessionOwner struct {
	connectionID     string
	clientSessionKey string
}

// sessionScope names a session's node, endpoint, owner connection and the
// owner's key for it. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:11-16 at 0bd06f2.
type sessionScope struct {
	target
	sessionOwner
}

// claimState is who took a start: a release path (closing connection,
// shutdown) or its owner's stop.
type claimState uint8

// The claims of a start.
const (
	unclaimed claimState = iota
	claimReleased
	claimStopped
)

// lifecycle is one session, from the start of the call that establishes it
// until it ended, and its identity: a callback delivered late acts on the
// session it names, not on the id, which may name a newer one by then
// (review II, R2-P1-cam-b-02). A session is starting until finish, also
// after it was tracked and after it ended, so what was learned while
// establishing still counts. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:33-73 at 0bd06f2.
//
// The scope never changes, and the id not once it is known; the other
// fields are the registry's, guarded by its lock.
type lifecycle struct {
	scope sessionScope
	// id is the camera's, once hasID.
	id    uint16
	hasID bool

	// starting: the establishing call runs; settled closes when it ends.
	starting bool
	settled  chan struct{}
	claimed  claimState
	// superseded: the camera gave the id to another session, so this start
	// neither receives its signalling nor ends it.
	superseded bool
	// ending is the EndSession the establishing call sent for the session
	// it gave up.
	ending *outcome[bool]

	// tracked: the start was accepted; its end is announced to its owner.
	tracked bool
	// listed: a report listed the id; only then can a report without it
	// end the session.
	listed bool
	// cameraEnded is an end the camera told of — a report no longer listing
	// the session, or the peer's End —, acted on once no EndSession for the
	// session is in flight; the first evidence wins.
	cameraEnded  *sessionEnd
	endsInFlight int
	// stopping is the one EndSession that stops and releases of this
	// session share.
	stopping *outcome[bool]
	over     bool
}

// key is the session's name on the wire, once the camera gave the id.
func (s *lifecycle) key() sessionKey { return sessionKey{s.scope.target, s.id} }

// has reports whether the camera gave the session the id of k.
func (s *lifecycle) has(k sessionKey) bool { return s.hasID && s.key() == k }

// trackRefusal is why track refused a start. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:75-79 at 0bd06f2.
type trackRefusal uint8

// The refusals: claimed (a release path is waiting for it), stopped (its
// owner cancelled it), alreadyEnded (it ended between the offer response and
// track) — the caller must end the session — and superseded: the id names
// another session now, so the caller must not end it or drop its local
// tracking.
const (
	trackAccepted trackRefusal = iota
	refusalClaimed
	refusalStopped
	refusalAlreadyEnded
	refusalSuperseded
)

// claimedSessions is what claim took over: tracked sessions, each to be
// stopped with stop, and the starts in flight, whose channels close once
// the establishing call, which ends the session itself, has finished.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:81-87
// at 0bd06f2.
type claimedSessions struct {
	tracked  []*lifecycle
	starting []<-chan struct{}
}

// sessionRegistry ends and announces every session at most once, whatever
// order reports, stops, releases, peer Ends, reissued ids and node removal
// arrive in. Ends the camera tells of are recorded and applied by settle
// once no EndSession is in flight, so a finished EndSession names who asked
// for it, and a failed one leaves the recorded end to apply. Mirrors
// matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:89-497
// at 0bd06f2.
//
// It is safe for concurrent use. announce and vanished run outside the
// registry's lock, in the order the registry decided them, on the
// goroutine of the call that decided them or of a call delivering at the
// same time; they may call into the registry.
type sessionRegistry struct {
	announce func(cameraSessionEnded)
	// vanished is called for a tracked session a report no longer lists,
	// after it was announced: the local requestor still holds it, since no
	// EndSession or End went through it.
	vanished func(*lifecycle, sessionEndCause)

	mu sync.Mutex
	// tracked are the sessions not ended yet, in the order they were
	// tracked; starts are the ones an establishing call runs for, in the
	// order they began. A session can be in both.
	tracked    ordered.Map[sessionKey, *lifecycle]
	starts     []*lifecycle
	queue      []func()
	delivering bool
	// closed: the Service's Close claimed every session; a start that
	// registers later is refused (review II, R2-P1-cam-b-04).
	closed bool
}

// newSessionRegistry is a registry calling announce for every end and
// vanished for a tracked session a report dropped.
func newSessionRegistry(announce func(cameraSessionEnded), vanished func(*lifecycle, sessionEndCause)) *sessionRegistry {
	return &sessionRegistry{announce: announce, vanished: vanished}
}

// unlock releases the lock and delivers the queued callbacks, unless a
// call already delivers, which then delivers these too.
func (r *sessionRegistry) unlock() {
	if r.delivering {
		r.mu.Unlock()
		return
	}
	r.delivering = true
	for len(r.queue) > 0 {
		calls := r.queue
		r.queue = nil
		r.mu.Unlock()
		for _, call := range calls {
			call()
		}
		r.mu.Lock()
	}
	r.delivering = false
	r.mu.Unlock()
}

// begin registers a session being established. Every exit of the
// establishing call must finish it. The key check and the registration are
// one step under the lock, so two concurrent starts of a connection cannot
// both register one key (review II, R2-P1-cam-a-01, R2-P1-cam-b-03). It
// refuses a key (non-empty) that already names a session of the connection,
// on any node — a key names one session of its connection, so events and
// commands are unambiguous —, and every start once the registry is closed.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:124-155 at 0bd06f2.
func (r *sessionRegistry) begin(scope sessionScope) (*lifecycle, error) {
	r.mu.Lock()
	defer r.unlock()
	if r.closed {
		return nil, ErrClosed
	}
	if scope.clientSessionKey != "" && r.keyInUse(scope.sessionOwner) {
		return nil, invalidArguments("Key %q already names a session of this owner that is starting or open", scope.clientSessionKey)
	}
	s := &lifecycle{scope: scope, starting: true, settled: make(chan struct{})}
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

// keyInUse reports whether a session of the owner has its key; the caller
// holds mu.
func (r *sessionRegistry) keyInUse(owner sessionOwner) bool {
	for s := range r.tracked.Values() {
		if s.scope.sessionOwner == owner {
			return true
		}
	}
	return slices.ContainsFunc(r.starts, func(s *lifecycle) bool { return s.scope.sessionOwner == owner })
}

// find is the session of the scope, nil for none, and whether it is
// tracked. A tracked session wins over its own start, which stays until
// finish; never another connection's session: keys are scoped to the
// connection. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:157-175 at 0bd06f2.
func (r *sessionRegistry) find(scope sessionScope) (s *lifecycle, tracked bool) {
	r.mu.Lock()
	defer r.unlock()
	for s := range r.tracked.Values() {
		if s.scope == scope {
			return s, true
		}
	}
	for _, s := range r.starts {
		if s.scope == scope {
			return s, false
		}
	}
	return nil, false
}

// cancel is the owner stopping a session it is still establishing: track
// refuses it with refusalStopped, so the establishing call ends it, and
// givenUp waits for that. false when the call already finished. Mirrors
// matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:177-188
// at 0bd06f2.
func (r *sessionRegistry) cancel(s *lifecycle) bool {
	r.mu.Lock()
	defer r.unlock()
	if s.starting && s.claimed == unclaimed {
		s.claimed = claimStopped
	}
	return s.starting
}

// givenUp waits until the establishing call of a cancelled session
// finished and answers with the outcome of its EndSession (gaveUp), or
// false when it ended nothing: it gave up before the camera opened a
// session, or the session's id names another session now.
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

// gaveUp records the EndSession the establishing call sent for the session
// track refused; givenUp answers with it. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:190-194 at 0bd06f2.
func (r *sessionRegistry) gaveUp(s *lifecycle, ending *outcome[bool]) {
	r.mu.Lock()
	defer r.unlock()
	if s.starting {
		s.ending = ending
	}
}

// claimRefusal is what track would refuse for a claim, asked before the
// offer so a claimed start sends none; trackAccepted for none. Mirrors
// matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:196-201
// at 0bd06f2.
func (r *sessionRegistry) claimRefusal(s *lifecycle) trackRefusal {
	r.mu.Lock()
	defer r.unlock()
	return s.claimRefusal()
}

func (s *lifecycle) claimRefusal() trackRefusal {
	switch {
	case !s.starting || s.claimed == claimReleased:
		return refusalClaimed
	case s.claimed == claimStopped:
		return refusalStopped
	default:
		return trackAccepted
	}
}

// established gives a start the camera's id; it must be called before the
// local requestor is given the session, so a later End can be attributed.
// Any other session still holding the id is one the camera lost (it numbers
// sessions from 0 again after a reboot), handled as issued does. Mirrors
// matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:203-212 at 0bd06f2.
func (r *sessionRegistry) established(s *lifecycle, id uint16) {
	r.mu.Lock()
	defer r.unlock()
	r.issuedTo(sessionKey{s.scope.target, id}, s)
	if s.starting {
		s.id, s.hasID = id, true
	}
}

// issued records that the camera handed the id to a session another route
// established: a session still recorded under it is one the camera lost,
// so a tracked one is dropped and announced as camera_restarted, and a
// start waiting for it is marked superseded. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:214-229 at 0bd06f2.
func (r *sessionRegistry) issued(k sessionKey) {
	r.mu.Lock()
	defer r.unlock()
	r.issuedTo(k, nil)
}

func (r *sessionRegistry) issuedTo(k sessionKey, to *lifecycle) {
	if lost, ok := r.tracked.Get(k); ok {
		r.close(lost, sessionEnd{cause: endCameraRestarted})
	}
	for _, s := range r.starts {
		if s != to && s.has(k) {
			s.superseded = true
		}
	}
}

// named is the live session known under the id: tracked, or still being
// established. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:231-255 at 0bd06f2.
func (r *sessionRegistry) named(k sessionKey) *lifecycle {
	if s, ok := r.tracked.Get(k); ok {
		return s
	}
	for _, s := range r.starts {
		if s.has(k) && !s.superseded {
			return s
		}
	}
	return nil
}

// knows reports whether the id names a session of the registry: tracked,
// or still being established.
func (r *sessionRegistry) knows(k sessionKey) bool {
	r.mu.Lock()
	defer r.unlock()
	return r.named(k) != nil
}

// names reports whether the session's id still names it.
func (r *sessionRegistry) names(s *lifecycle) bool {
	r.mu.Lock()
	defer r.unlock()
	return s != nil && r.named(s.key()) == s
}

// track turns a start into a tracked session, or says why not: superseded
// wins over a claim, because ending the id would end another session.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:257-275 at 0bd06f2.
func (r *sessionRegistry) track(s *lifecycle) trackRefusal {
	r.mu.Lock()
	defer r.unlock()
	if s.starting && s.superseded {
		return refusalSuperseded
	}
	if refusal := s.claimRefusal(); refusal != trackAccepted {
		return refusal
	}
	if s.over || s.cameraEnded != nil {
		return refusalAlreadyEnded
	}
	s.tracked = true
	r.tracked.Set(s.key(), s)
	return trackAccepted
}

// finish ends a start once the establishing call has dealt with the
// session, even by ending it: a claiming release waits for this. Mirrors
// matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:277-282
// at 0bd06f2.
func (r *sessionRegistry) finish(s *lifecycle) {
	r.mu.Lock()
	defer r.unlock()
	if !s.starting {
		return
	}
	s.starting = false
	r.starts = slices.DeleteFunc(r.starts, func(o *lifecycle) bool { return o == s })
	close(s.settled)
}

// signallingOwner is who receives the session's signalling, ok false when
// no session has the id (raw provider route, or already dropped). A start
// counts once established gave it the id: the local requestor accepts the
// camera's signalling from then on, before track runs. A superseded start
// does not. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:284-296 at 0bd06f2.
func (r *sessionRegistry) signallingOwner(k sessionKey) (sessionOwner, bool) {
	r.mu.Lock()
	defer r.unlock()
	if s := r.named(k); s != nil {
		return s.scope.sessionOwner, true
	}
	return sessionOwner{}, false
}

// stop sends EndSession for a stop or a release (stopping a stream, a
// closing owner, shutdown). Concurrent calls for one session share one
// EndSession and its answer: true when the camera ended the session, false
// on NotFound; any other failure is returned and leaves the session to a
// later attempt. An id nothing names is sent all the same: the camera's
// CurrentSessions is the record of what exists. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:302-324 at 0bd06f2.
func (r *sessionRegistry) stop(ctx context.Context, k sessionKey, end sessionEnd, send func(context.Context) error) (bool, error) {
	r.mu.Lock()
	s := r.named(k)
	if s == nil {
		r.unlock()
		return endedOnDevice(r.end(ctx, nil, k, end, send))
	}
	return r.stopLocked(ctx, s, end, send)
}

// stopOf is stop for this session: when its id no longer names it — the
// camera ended it and handed the id to a newer session — it sends nothing
// and reports named false, so the newer session is not ended in its place
// (review II, R2-P1-dr-rest-05).
func (r *sessionRegistry) stopOf(ctx context.Context, s *lifecycle, end sessionEnd, send func(context.Context) error) (named, ended bool, err error) {
	r.mu.Lock()
	if s == nil || r.named(s.key()) != s {
		r.unlock()
		return false, false, nil
	}
	ended, err = r.stopLocked(ctx, s, end, send)
	return true, ended, err
}

// stopLocked is stop's shared EndSession; it is called with r.mu held and
// releases it.
func (r *sessionRegistry) stopLocked(ctx context.Context, s *lifecycle, end sessionEnd, send func(context.Context) error) (bool, error) {
	if shared := s.stopping; shared != nil {
		r.unlock()
		return shared.wait(ctx)
	}
	stopping := newOutcome[bool]()
	s.stopping = stopping
	r.unlock()

	ended, err := endedOnDevice(r.end(ctx, s, s.key(), end, send))
	r.mu.Lock()
	if s.stopping == stopping {
		s.stopping = nil
	}
	r.unlock()
	stopping.resolve(ended, err)
	return ended, err
}

// endSession is a client's own EndSession (a raw provider command): its own
// invoke, whose error is passed on, ending the session as stop does.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:326-345
// at 0bd06f2.
func (r *sessionRegistry) endSession(ctx context.Context, k sessionKey, end sessionEnd, send func(context.Context) error) error {
	r.mu.Lock()
	s := r.named(k)
	r.unlock()
	return r.end(ctx, s, k, end, send)
}

// end sends the EndSession, counted on the session from before send runs
// until it settled, so settle waits for it; s is nil for an id nothing
// names. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:347-370 at 0bd06f2.
func (r *sessionRegistry) end(ctx context.Context, s *lifecycle, k sessionKey, end sessionEnd, send func(context.Context) error) error {
	if s == nil {
		return invokeEndSession(ctx, send, func(deviceHeldSession bool) {
			if deviceHeldSession {
				r.mu.Lock()
				r.announceEnd(cameraSessionEnded{sessionEnd: end, sessionKey: k})
				r.unlock()
			}
		})
	}
	r.mu.Lock()
	s.endsInFlight++
	r.unlock()
	err := invokeEndSession(ctx, send, func(deviceHeldSession bool) {
		r.mu.Lock()
		r.endSessionAnswered(s, end, deviceHeldSession)
		r.unlock()
	})
	r.mu.Lock()
	s.endsInFlight--
	r.settle(s)
	r.unlock()
	return err
}

// endSessionAnswered applies an answered EndSession: a tracked session is
// announced with the EndSession's requester, on NotFound with the end the
// camera reported, if any. A session still being established is not
// announced to its owner (its start fails instead); everyone else is told,
// as for an id nothing names, unless the controller gave the session up.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:372-394
// at 0bd06f2.
func (r *sessionRegistry) endSessionAnswered(s *lifecycle, end sessionEnd, deviceHeldSession bool) {
	if s.over {
		return
	}
	if s.tracked {
		if !deviceHeldSession && s.cameraEnded != nil {
			end = *s.cameraEnded
		}
		r.close(s, end)
		return
	}
	s.over = true
	if deviceHeldSession && end.cause != endReleased {
		r.announceEnd(cameraSessionEnded{sessionEnd: end, sessionKey: s.key(), life: s})
	}
}

// peerEnded records that the peer ended the session and reports whether a
// tracked session had the id. With an EndSession in flight the end is
// announced once that finished, with the EndSession's requester if it
// succeeded. hasReason says whether the camera stated reason. Mirrors
// matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:396-407
// at 0bd06f2.
func (r *sessionRegistry) peerEnded(k sessionKey, reason uint8, hasReason bool) bool {
	r.mu.Lock()
	defer r.unlock()
	s := r.named(k)
	if s == nil {
		return false
	}
	if s.cameraEnded == nil {
		s.cameraEnded = &sessionEnd{cause: endPeer, reason: reason, hasReason: hasReason}
	}
	r.settle(s)
	return s.tracked
}

// reconcile applies one CurrentSessions report of an endpoint (present: the
// ids it lists for this controller), to tracked sessions and to starts the
// camera gave an id. A session ends by a report only after an earlier
// report listed it: a report built before a new session's offer does not
// list it. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:409-432 at 0bd06f2.
func (r *sessionRegistry) reconcile(t target, present map[uint16]bool, cause sessionEndCause) {
	r.mu.Lock()
	defer r.unlock()
	// A session that is tracked and starting comes twice; the second time
	// changes nothing.
	reported := slices.DeleteFunc(slices.AppendSeq(slices.Collect(r.tracked.Values()), slices.Values(r.starts)), func(s *lifecycle) bool {
		return s.scope.target != t || !s.hasID
	})
	for _, s := range reported {
		switch {
		case present[s.id]:
			s.listed = true
		case s.listed && s.cameraEnded == nil:
			s.cameraEnded = &sessionEnd{cause: cause}
		}
	}
	for _, s := range reported {
		r.settle(s)
	}
}

// forgetNode drops every session of a removed node, announced as
// node_removed; its starts are marked ended. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:434-442 at 0bd06f2.
func (r *sessionRegistry) forgetNode(nodeID datatype.NodeID) {
	r.mu.Lock()
	defer r.unlock()
	for s := range r.tracked.Values() {
		if s.scope.nodeID == nodeID {
			r.close(s, sessionEnd{cause: endNodeRemoved})
		}
	}
	for _, s := range r.starts {
		if s.scope.nodeID == nodeID {
			s.over = true
		}
	}
}

// abandon ends a session here whose EndSession failed: a tracked one is
// closed and announced with end, one still being established is marked
// ended, so its start gives it up. A session that already ended stays as
// it is (review II, R2-P1-cam-b-06).
func (r *sessionRegistry) abandon(s *lifecycle, end sessionEnd) {
	r.mu.Lock()
	defer r.unlock()
	r.close(s, end)
	s.over = true
}

// claim takes responsibility for every session in scope, established or
// being established; a claimed start ends itself instead of being tracked.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:444-460 at 0bd06f2.
func (r *sessionRegistry) claim(matches func(sessionScope) bool) claimedSessions {
	r.mu.Lock()
	defer r.unlock()
	var out claimedSessions
	for s := range r.tracked.Values() {
		if matches(s.scope) {
			out.tracked = append(out.tracked, s)
		}
	}
	for _, s := range r.starts {
		if matches(s.scope) {
			s.claimed = claimReleased
			out.starting = append(out.starting, s.settled)
		}
	}
	return out
}

// settle is the one decision point for an end the camera reported, applied
// once no EndSession is in flight. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:462-468 at 0bd06f2.
func (r *sessionRegistry) settle(s *lifecycle) {
	if s.over || s.endsInFlight > 0 || !s.tracked || s.cameraEnded == nil {
		return
	}
	end := *s.cameraEnded
	r.close(s, end)
	if end.cause != endPeer {
		r.queue = append(r.queue, func() { r.vanished(s, end.cause) })
	}
}

// close is the one place a tracked session ends and is announced. Mirrors
// matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:470-478
// at 0bd06f2.
func (r *sessionRegistry) close(s *lifecycle, end sessionEnd) {
	if s.over || !s.tracked {
		return
	}
	s.over = true
	if held, _ := r.tracked.Get(s.key()); held == s {
		r.tracked.Delete(s.key())
	}
	r.announceEnd(cameraSessionEnded{sessionEnd: end, sessionKey: s.key(), sessionOwner: s.scope.sessionOwner, life: s})
}

// announceEnd queues the announcement of an end; without an owner the
// route tells every camera-aware connection. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:480-496 at 0bd06f2.
func (r *sessionRegistry) announceEnd(e cameraSessionEnded) {
	r.queue = append(r.queue, func() { r.announce(e) })
}
