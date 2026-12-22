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

// endedOnDevice turns the answer to an EndSession into a bool: true for
// success, false for NotFound. An error other than NotFound is returned.
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionTracking.ts:43-52
// at 0bd06f2.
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

// invokeEndSession sends an EndSession. When the camera no longer has the
// session afterwards, on success (deviceHeldSession true) or on
// deviceForgotSession (false), the local records go. On another failure they
// stay: a stop, a disconnect or the shutdown has to try again.
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionTracking.ts:54-72
// at 0bd06f2.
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

// sessionKey names a session on the wire. A WebRTCSessionID is unique within
// its node (§11.4.5.1); the endpoint is part of the key as it is part of each
// route's address. The camera hands the id of a lost session out again.
type sessionKey struct {
	target
	id uint16
}

// sessionOwner is the connection that gets a session's signalling, with its
// own name for the session ("" for none).
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:18-22,
// :499-504 at 0bd06f2.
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
// after it was tracked and after it ended: what the registry heard of it
// before the start returned is not lost. Mirrors matterjs-server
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
	// superseded: the id names a newer session. Its signalling is not this
	// start's, and an EndSession would end the newer one.
	superseded bool
	// ending is the outcome of the EndSession of a start that gave its
	// session up.
	ending *outcome[bool]

	// tracked: the start was accepted; its end is announced to its owner.
	tracked bool
	// listed is set by the first report with the id. Until then a report
	// without it says nothing about the session.
	listed bool
	// cameraEnded is the first sign from the camera that the session is over:
	// a report that lacks it, or the peer's End. It waits while an EndSession
	// for the session is under way.
	cameraEnded  *sessionEnd
	endsInFlight int
	// stopping is the EndSession a stop or a release sent; whoever comes
	// second waits for it as well.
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

// The refusals. claimed: a release waits for the start. stopped: the owner
// stopped it. alreadyEnded: the session ended before track. With these three
// the caller must end the session. superseded: the id belongs to another
// session by now, so there the caller leaves both the session and its local
// tracking alone.
const (
	trackAccepted trackRefusal = iota
	refusalClaimed
	refusalStopped
	refusalAlreadyEnded
	refusalSuperseded
)

// claimedSessions is what claim took over: tracked sessions, each to be
// stopped with stop, and the starts in flight. A start ends its session
// itself; its channel closes when it is through.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:81-87
// at 0bd06f2.
type claimedSessions struct {
	tracked  []*lifecycle
	starting []<-chan struct{}
}

// sessionRegistry ends and announces a session once and no more, in whatever
// order a camera's reports and Ends, its reuse of ids, the stops of hosts and
// the removal of nodes come. What the camera tells of an end is only noted;
// settle applies it when no EndSession is under way. If that EndSession
// succeeds, its requester is named as the one who ended the session; if it
// fails, the camera's end still counts.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:89-497
// at 0bd06f2.
//
// It is safe for concurrent use. announce and vanished run outside the
// registry's lock, in the order the registry decided them, on the
// goroutine of the call that decided them or of a call delivering at the
// same time; they may call into the registry.
type sessionRegistry struct {
	announce func(cameraSessionEnded)
	// vanished is called after the announcement when a report ended a tracked
	// session. The local requestor learns of such an end here only, as there
	// was neither an EndSession nor an End.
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

// begin registers a session being established; the caller finishes it, however
// its call ends. The key check and the registration are one step under the
// lock, so two concurrent starts of a connection cannot both register one key
// (review II, R2-P1-cam-a-01, R2-P1-cam-b-03). It refuses a key (non-empty)
// that already names a session of the connection, whatever node that is on —
// commands and events carry the key without the node —, and every start once
// the registry is closed.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:124-155
// at 0bd06f2.
func (r *sessionRegistry) begin(scope sessionScope) (*lifecycle, error) {
	r.mu.Lock()
	defer r.unlock()
	if r.closed {
		return nil, ErrClosed
	}
	if scope.clientSessionKey != "" && r.keyInUse(scope.sessionOwner) {
		return nil, invalidArguments("Key %q is taken: the owner has a session of that name, starting or open", scope.clientSessionKey)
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

// find is the session of the scope, nil for none, and whether it is tracked.
// Between track and finish a session has its start and its tracked entry; find
// answers with the entry. A key is looked up among the sessions of its own
// connection only.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:157-175
// at 0bd06f2.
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

// givenUp waits for the establishing call of a cancelled session to finish. It
// answers as that call's EndSession was answered (gaveUp), and with false when
// none was sent: the camera had not opened a session yet, or has given its id
// to another one.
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

// gaveUp records how the EndSession of a refused start went; givenUp
// answers with it. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:190-194 at 0bd06f2.
func (r *sessionRegistry) gaveUp(s *lifecycle, ending *outcome[bool]) {
	r.mu.Lock()
	defer r.unlock()
	if s.starting {
		s.ending = ending
	}
}

// claimRefusal is the refusal a claim has in store for the start,
// trackAccepted for none. A start asks before it sends its offer, and saves
// the offer if there is one.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:196-201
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

// established gives a start the camera's id. It comes before the local
// requestor learns of the session, or an End could arrive for an id nobody
// has. What was recorded under the id before was lost on the camera, whose ids
// begin at 0 again with a reboot; issued says what becomes of it.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:203-212
// at 0bd06f2.
func (r *sessionRegistry) established(s *lifecycle, id uint16) {
	r.mu.Lock()
	defer r.unlock()
	r.issuedTo(sessionKey{s.scope.target, id}, s)
	if s.starting {
		s.id, s.hasID = id, true
	}
}

// issued tells the registry of a session that was started past it and has the
// id. The camera reuses an id only when it has lost the session that had it,
// so a tracked session with the id ends with the cause camera_restarted, and a
// start that had the id is superseded.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:214-229
// at 0bd06f2.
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

// named is the session the id names now, a tracked one or a start. Mirrors matterjs-server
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

// knows reports whether the id names a session of the registry (named).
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

// track turns a start into a tracked session, or says why not. superseded is
// checked before a claim: a claimed start ends its session, and here the id is
// another's.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:257-275
// at 0bd06f2.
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

// finish ends a start; its caller must be done with the session then, whether
// it runs or was ended, since a release that claimed the start goes on from
// here.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:277-282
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

// signallingOwner is who receives the session's signalling, ok false when no
// session has the id (raw provider route, or already dropped). A start has an
// owner as soon as established gave it its id, without waiting for track: the
// camera's first signals come in that time. A superseded start does not.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:284-296
// at 0bd06f2.
func (r *sessionRegistry) signallingOwner(k sessionKey) (sessionOwner, bool) {
	r.mu.Lock()
	defer r.unlock()
	if s := r.named(k); s != nil {
		return s.scope.sessionOwner, true
	}
	return sessionOwner{}, false
}

// stop ends a session a host stopped, or one of an owner that went away or of
// a service that closes. A session gets one EndSession at a time, whose result
// all callers have: true for an ended session, false for NotFound. After any
// other failure the session is still there, to be stopped again. The registry
// can lack a session the camera has in CurrentSessions, so an unknown id is
// sent as well.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:302-324
// at 0bd06f2.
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

// endSession is a host's own EndSession, a raw provider command: it is sent
// also while a stop is in flight, and its error is the caller's. What it
// does to the session is what stop does.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:326-345
// at 0bd06f2.
func (r *sessionRegistry) endSession(ctx context.Context, k sessionKey, end sessionEnd, send func(context.Context) error) error {
	r.mu.Lock()
	s := r.named(k)
	r.unlock()
	return r.end(ctx, s, k, end, send)
}

// end sends the EndSession; s is nil for an id nothing names. The session
// counts it from the start of send to its result, and settle does nothing as
// long as the count is above zero.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:347-370
// at 0bd06f2.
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

// endSessionAnswered applies an answered EndSession. The end of a tracked
// session is put down to who sent the EndSession or, after a NotFound, to what
// the camera reported before, if anything. The owner of a session still being
// established hears of it from the failing start, so only the others are told;
// an id nothing names is announced to all, except one the controller gave up.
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

// peerEnded records the peer's End and reports whether the id was that of a
// tracked session. An EndSession under way is waited for before the
// announcement, which names its requester if it succeeds. hasReason says
// whether the camera stated reason.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:396-407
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

// reconcile compares the sessions of an endpoint, tracked or started and with
// an id, with a report of its CurrentSessions; present is this controller's
// part of the list. A missing id ends the session only if an earlier report
// had it: the report may be older than the session.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:409-432
// at 0bd06f2.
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

// forgetNode ends every session with a node that left the fabric, with the
// cause node_removed; its starts will be refused. Mirrors matterjs-server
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

// claim takes over all sessions of scope for a caller that will end them. A
// start among them is only marked, and then ends itself instead of being
// tracked.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:444-460
// at 0bd06f2.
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

// settle ends a session the camera has reported as ended, unless an EndSession
// is under way; no other place does.
// Mirrors matterjs-server packages/ws-controller/src/camera/sessionRegistry.ts:462-468
// at 0bd06f2.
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

// close ends a tracked session and announces it; nothing else does. Mirrors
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

// announceEnd queues the announcement of an end; one without an owner is
// for every connection that follows cameras. Mirrors matterjs-server
// packages/ws-controller/src/camera/sessionRegistry.ts:480-496 at 0bd06f2.
func (r *sessionRegistry) announceEnd(e cameraSessionEnded) {
	r.queue = append(r.queue, func() { r.announce(e) })
}
