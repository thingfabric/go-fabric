// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/controller/webRtcSessionStreams.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// streamListMinRevision is the WebRtcTransportProvider ClusterRevision from
// which VideoStreams and AudioStreams replace the singular ids. Mirrors
// matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:48-49
// at 9df552b.
const streamListMinRevision = 2

// selectWebRTCStreamFields lets a host write lists for every camera. For one
// of revision 1, or of a revision not known, a list of one id becomes the
// single field; what cannot be put that way is an error, and so is a request
// that uses both forms, an INVALID_COMMAND at the camera (§11.5.6.1,
// §11.5.6.3). f is changed only on success.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:52-104
// at 9df552b.
func selectWebRTCStreamFields(o offer, revision uint16, known bool) (offer, error) {
	kinds := []struct {
		name    string
		streams *offeredStreams
	}{{"video", &o.video}, {"audio", &o.audio}}
	var listed, singular []string
	for _, k := range kinds {
		if k.streams.list != nil {
			listed = append(listed, k.name+"Streams")
		}
		if k.streams.id != nil {
			singular = append(singular, k.name+"StreamId")
		}
	}
	if len(listed) > 0 && len(singular) > 0 {
		return offer{}, invalidArguments("%s and %s in one request: a camera takes either stream lists or single stream ids, for video and audio alike.",
			strings.Join(listed, " and "), strings.Join(singular, " and "))
	}
	for _, k := range kinds {
		if k.streams.list != nil && len(*k.streams.list) == 0 {
			return offer{}, invalidArguments("%sStreams is empty; a request without a %s stream has no such list.", k.name, k.name)
		}
	}
	if known && revision >= streamListMinRevision {
		return o, nil
	}
	why := "the camera's WebRTC Provider has an unknown ClusterRevision"
	if known {
		why = "the camera's WebRTC Provider has ClusterRevision " + strconv.Itoa(int(revision))
	}
	for _, k := range kinds {
		list := k.streams.list
		switch {
		case list == nil:
		case len(*list) > 1:
			return offer{}, invalidArguments("%sStreams has %d entries, but %s. Without lists there is one %s stream per request; name a single %s stream.", k.name, len(*list), why, k.name, k.name)
		default:
			*k.streams = offeredStreams{id: &spec.Nullable[uint16]{Value: (*list)[0]}}
		}
	}
	return o, nil
}

// resolve is the session's streams of the kind: a non-empty list verbatim;
// a stated id; for a null id the one the camera answered; nil when the
// request left the kind out. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:20-46 at
// 9df552b.
func (s offeredStreams) resolve(answered *spec.Nullable[uint16]) []uint16 {
	switch {
	case s.list != nil && len(*s.list) > 0:
		return slices.Clone(*s.list)
	case s.id == nil:
		return nil
	case !s.id.Null:
		return []uint16{s.id.Value}
	case answered != nil && !answered.Null:
		return []uint16{answered.Value}
	default:
		return nil
	}
}

// tlsICEScheme is an ICE URL that needs a valid clock for its certificate
// check. Mirrors matterjs-server
// packages/ws-controller/src/controller/iceServerClock.ts:13 at 9df552b.
var tlsICEScheme = regexp.MustCompile(`(?i)^(turns|stuns):`)

// checksClock tells whether a camera without the time would refuse o: it
// checks the certificate of a turns: or stuns: server, when it opens the
// session (§11.5.6.1.10, §11.5.6.3.12).
//
// Mirrors matterjs-server packages/ws-controller/src/controller/iceServerClock.ts:16-40
// at 9df552b.
func (o offer) checksClock() bool {
	if o.live != nil || o.iceServers == nil {
		return false
	}
	return slices.ContainsFunc(*o.iceServers, func(s wpdef.ICEServerStruct) bool { return slices.ContainsFunc(s.Urls, tlsICEScheme.MatchString) })
}

// providerNodes is what the session layer needs from the camera nodes.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:32-53
// at 9df552b.
type providerNodes interface {
	// providerRevision is the provider's ClusterRevision, known false
	// before it was read; an error when the endpoint has no provider.
	providerRevision(t target) (revision uint16, known bool, err error)
	// sendOffer sends the offer and returns the camera's answer, nil when
	// it named no session. arrived, when not nil, is called with the
	// answer at its arrival, on the receive path — before the handler of a
	// message the camera sends after it runs. It must not block and must
	// not call back into the node.
	sendOffer(ctx context.Context, t target, o offer, arrived func(offerAnswer)) (*offerAnswer, error)
	// sendEndSession sends one EndSession and changes no record.
	sendEndSession(ctx context.Context, k sessionKey, reason uint8) error
	syncTime(ctx context.Context, nodeID datatype.NodeID) error
}

// requestorTable is the controller's WebRtcTransportRequestor: its
// endpoint, the OriginatingEndpointID of every offer, its session table and
// the hold on signals of sessions not in it.
//
// upsert and remove are the requestor's host setters
// (camera.Requestor.UpsertSession, RemoveSession): ctx is the caller's
// where one reaches the change, the service's values otherwise.
type requestorTable interface {
	endpointID() datatype.EndpointNumber
	sessions() []wrdef.WebRTCSessionStruct
	upsert(ctx context.Context, s wrdef.WebRTCSessionStruct) error
	remove(ctx context.Context, k wrdef.SessionKey)
	// holdUnknown is camera.Requestor.HoldUnknownSignals.
	holdUnknown(fabric datatype.FabricIndex, node datatype.NodeID) (release func())
}

// providerSessions is this side of the WebRTC sessions: the camera is the
// provider, and the local requestor has to know each session before the camera
// signals.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:93-283
// at 9df552b.
type providerSessions struct {
	nodes       providerNodes
	requestor   requestorTable
	fabricIndex datatype.FabricIndex
	watch       *sessionWatch
	clk         clock.Clock
	log         *slog.Logger
	// values is the service's values (its life without the
	// cancellation): the context of a requestor-table change no caller's
	// context reaches — an offer's answer at its arrival, a session a
	// report dropped.
	values context.Context //nolint:containedctx // the service's values for the requestor table's host setters

	// recordMu orders the recording of an answered session against an end
	// applied by identity, so a late end of an older session under the id
	// cannot remove a newer one's records.
	recordMu sync.Mutex

	// mu guards the fields below. It is taken under recordMu, never the
	// other way round, and held for no call out.
	mu      sync.Mutex
	records map[sessionKey]sessionRecord
	// openings counts the sessions recorded, for sessionRecord.opening.
	openings uint64
	// closed, set under recordMu too: the Service's Close began; a new
	// session answered from now on is ended, not registered. Every
	// requestor upsert checks it under recordMu, so once close returned no
	// entry is added and Close's end of the untracked entries sees every
	// one added before.
	closed bool
}

// sessionRecord is what the layer knows of a session beside the requestor's
// entry.
type sessionRecord struct {
	// offer is the last offer sent for it, nil for none.
	offer *sentOffer
	// owner is the session of the registry the record and the requestor's
	// entry are of, nil for one no registration names.
	owner *lifecycle
	// opening tells the session apart from every other one under its id, before
	// or after it; 0 for none.
	opening uint64
	// listed: a CurrentSessions report has listed the session. Kept for
	// the sessions the registry does not name (reconcileUntracked).
	listed bool
}

// record is what is known of the session, the zero record for nothing.
func (p *providerSessions) record(k sessionKey) sessionRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.records[k]
}

// change edits the record of a session; one left without anything goes.
func (p *providerSessions) change(k sessionKey, edit func(*sessionRecord)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.records[k]
	edit(&r)
	if r == (sessionRecord{}) {
		delete(p.records, k)
		return
	}
	p.records[k] = r
}

// open records, with edit, the session the id names now, and returns its
// opening.
func (p *providerSessions) open(k sessionKey, edit func(*sessionRecord)) (opening uint64) {
	p.change(k, func(r *sessionRecord) {
		p.openings++
		r.opening, opening = p.openings, p.openings
		edit(r)
	})
	return opening
}

// openingOf names the session the requestor holds under the id, 0 for none.
func (p *providerSessions) openingOf(k sessionKey) uint64 {
	if !p.tracks(k) {
		return 0
	}
	return p.record(k).opening
}

// newProviderSessions is a session layer over the nodes and the requestor;
// watch is nil for none.
func newProviderSessions(values context.Context, nodes providerNodes, requestor requestorTable, fabricIndex datatype.FabricIndex, watch *sessionWatch, clk clock.Clock, log *slog.Logger) *providerSessions {
	return &providerSessions{nodes: nodes, requestor: requestor, fabricIndex: fabricIndex, watch: watch, clk: clk, log: log, values: values, records: map[sessionKey]sessionRecord{}}
}

// close refuses every session answered from now on; it returns once no
// requestor upsert is in progress.
func (p *providerSessions) close() {
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

func (p *providerSessions) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// sentOffer is one recorded send of an offer; its address tells two sends
// of the same SDP apart.
type sentOffer struct{ sdp string }

// offerSent stores the SDP the camera's answer will be compared with, before
// the offer is out. The returned function takes it back and puts the offer
// before it in place again, unless a later one is stored by then.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcCallbackBridge.ts:125-135
// at 9df552b.
func (p *providerSessions) offerSent(k sessionKey, sdp string) (withdraw func()) {
	sent := &sentOffer{sdp: sdp}
	var replaced *sentOffer
	p.change(k, func(r *sessionRecord) { replaced, r.offer = r.offer, sent })
	return func() {
		p.change(k, func(r *sessionRecord) {
			if r.offer == sent {
				r.offer = replaced
			}
		})
	}
}

// offerOf is the recorded offer of a session.
func (p *providerSessions) offerOf(k sessionKey) (sdp string, ok bool) {
	if sent := p.record(k).offer; sent != nil {
		return sent.sdp, true
	}
	return "", false
}

// sessionEnded drops the record of a session that ended.
func (p *providerSessions) sessionEnded(k sessionKey) {
	p.change(k, func(r *sessionRecord) { *r = sessionRecord{} })
}

// ownedByOther reports whether the records of the id belong to another
// session than life. The caller holds recordMu.
func (p *providerSessions) ownedByOther(k sessionKey, life *lifecycle) bool {
	owner := p.record(k).owner
	return owner != nil && owner != life
}

// sessionEndedOf is sessionEnded for the session life names: the records
// of a newer session under the id stay.
func (p *providerSessions) sessionEndedOf(k sessionKey, life *lifecycle) {
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	if !p.ownedByOther(k, life) {
		p.sessionEnded(k)
	}
}

// entry is the requestor's entry of the session, on this controller's
// fabric. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:145-157 at
// 9df552b.
func (p *providerSessions) entry(k sessionKey) (wrdef.WebRTCSessionStruct, bool) {
	for _, s := range p.requestor.sessions() {
		if s.FabricIndex == p.fabricIndex && keyOf(s) == k {
			return s, true
		}
	}
	return wrdef.WebRTCSessionStruct{}, false
}

// keyOf names the session of a requestor entry.
func keyOf(s wrdef.WebRTCSessionStruct) sessionKey {
	return sessionKey{target{s.PeerNodeId, s.PeerEndpointId}, s.Id}
}

func (p *providerSessions) tracks(k sessionKey) bool {
	_, ok := p.entry(k)
	return ok
}

// establish is every offer's way out: it chooses between newSession and
// reOffer and keeps the leftover sweep off the endpoint until the requestor
// knows the session. registered may be nil; it is told a new session's id and
// returns the registration the entry belongs to, if there is one.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:185-243
// at 9df552b.
func (p *providerSessions) establish(ctx context.Context, t target, o offer, registered func(uint16) *lifecycle) (offerAnswer, error) {
	revision, known, err := p.nodes.providerRevision(t)
	if err != nil {
		return offerAnswer{}, err
	}
	o.origin = p.requestor.endpointID()
	if o, err = selectWebRTCStreamFields(o, revision, known); err != nil {
		return offerAnswer{}, err
	}
	run := func() (offerAnswer, error) {
		if o.live != nil {
			return p.reOffer(ctx, t, o)
		}
		return p.newSession(ctx, t, o, registered)
	}
	if p.watch == nil {
		return run()
	}
	return establishingDo(p.watch, t, run)
}

// offerWithClockRetry gets an offer past a camera that has no time yet and
// therefore refuses a TLS ICE server (INVALID_IN_STATE, see checksClock). The
// status has other causes, so the time is pushed once and the offer sent once
// more, no further. The error is the camera's: its second refusal, or the
// first when the push failed or the second offer got no status. unanswered:
// an offer went out that the camera did not answer, so it may have opened a
// session all the same.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/iceServerClock.ts:42-93
// at 9df552b.
func (p *providerSessions) offerWithClockRetry(ctx context.Context, t target, o offer, arrived func(offerAnswer)) (answer *offerAnswer, unanswered bool, err error) {
	answer, refusal := p.nodes.sendOffer(ctx, t, o, arrived)
	if refusal == nil || !statusIs(refusal, contract.StatusInvalidInState) || !o.checksClock() {
		return answer, leftOpen(refusal), refusal
	}
	if err := p.nodes.syncTime(ctx, t.nodeID); err != nil {
		p.log.InfoContext(ctx, "camera.offer.clock_push_failed", slog.Any("err", err))
		return nil, false, refusal
	}
	answer, err = p.nodes.sendOffer(ctx, t, o, arrived)
	if err != nil {
		if _, ok := deviceStatusOf(err); ok {
			return nil, false, err
		}
		return nil, leftOpen(err), refusal
	}
	return answer, false, nil
}

// leftOpen reports whether err leaves open what the camera did with the
// command: it is no answer of the camera, and not one of the client's errors
// that say the command was never sent.
func leftOpen(err error) bool {
	if err == nil {
		return false
	}
	_, answered := deviceStatusOf(err)
	_, unreachable := errors.AsType[*client.PeerUnreachableError](err)
	_, asleep := errors.AsType[*client.ICDPeerAsleepError](err)
	_, notAwaited := errors.AsType[*client.ICDPeerNotAwaitedError](err)
	return !answered && !unreachable && !asleep && !notAwaited && !errors.Is(err, client.ErrNotCommissioned) && !errors.Is(err, client.ErrClosed)
}

// isTrackableWebRTCSession guards the write of a WebRTCSessionStruct, which
// cannot do without a stream usage and a stream.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:117-136
// at 9df552b.
func isTrackableWebRTCSession(usage *wpdef.StreamUsageEnum, video, audio []uint16) bool {
	return usage != nil && (video != nil || audio != nil)
}

// trackableSession makes the requestor's entry out of the request and the
// answer; false when isTrackableWebRTCSession says so.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:382-403
// at 9df552b.
func (p *providerSessions) trackableSession(t target, o offer, a offerAnswer) (wrdef.WebRTCSessionStruct, bool) {
	video, audio := o.video.resolve(a.videoID), o.audio.resolve(a.audioID)
	if !isTrackableWebRTCSession(o.usage, video, audio) {
		return wrdef.WebRTCSessionStruct{}, false
	}
	out := wrdef.WebRTCSessionStruct{Id: a.sessionID, PeerNodeId: t.nodeID, PeerEndpointId: t.endpointID, StreamUsage: wrdef.StreamUsageEnum(*o.usage), MetadataEnabled: o.metadata != nil && *o.metadata, FabricIndex: p.fabricIndex}
	if video != nil {
		out.VideoStreams = &video
	}
	if audio != nil {
		out.AudioStreams = &audio
	}
	return out, true
}

// endWithinBudget ends a session the layer cannot track, with
// OutOfResources, within the cleanup budget. A session the camera may still
// have afterwards is left to the sweep, which matterjs-server does not do here
// (endSessionWithinBudget, packages/ws-controller/src/controller/webRtcSessionStreams.ts:203-220 at
// 9df552b, which this mirrors otherwise): BD-matterjs-server-Camera-SessionWatch.
func (p *providerSessions) endWithinBudget(ctx context.Context, k sessionKey) {
	cctx, cancel := cleanupContext(ctx, p.clk)
	defer cancel()
	if err := p.nodes.sendEndSession(cctx, k, endReasonOutOfResources); err != nil {
		p.log.WarnContext(cctx, "camera.session.cleanup_failed", slog.Int("webrtc_session_id", int(k.id)), slog.Any("err", err))
		if !deviceForgotSession(err) {
			p.sweepAgain(k.target)
		}
	}
}

// newSession sends an offer that opens a session. After it either the
// requestor holds the session or it is ended on the camera. A session only the
// camera knows of, as the offer got no answer that names one, is left to the
// sweep (BD-matterjs-server-Camera-SessionWatch).
//
// A signal can overtake the response that names its session: the camera sends
// it while it still handles the offer, or the response's datagram was lost and
// is sent again. The requestor's hold around the request keeps such a signal
// until the session is registered or given up. The hold ends before any
// EndSession, so no signal of a given-up session goes on waiting, unless
// another request to the same camera has a hold of its own.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:294-311
// at 9df552b, newSession.
func (p *providerSessions) newSession(ctx context.Context, t target, o offer, registered func(uint16) *lifecycle) (offerAnswer, error) {
	release := p.requestor.holdUnknown(p.fabricIndex, t.nodeID)
	defer release() // a panic below; the release is idempotent
	answer, givenUp, unnamed, err := p.registerNewSession(ctx, t, o, registered)
	release()
	if unnamed {
		p.sweepAgain(t)
	}
	for _, id := range givenUp {
		p.endWithinBudget(ctx, sessionKey{t, id})
	}
	return answer, err
}

// registerNewSession sends the offer and has the requestor take the session.
// givenUp are the sessions the camera holds and the requestor does not: the
// caller ends them. unnamed: the camera may hold one nobody knows the id of.
//
// The session is registered at the response's arrival, on the receive path
// (arrivedSession), so a signal that comes after the response finds it without
// a wait (notes/parity/by_design.md, BD-Matter-Camera-RequestorRegistersAtArrival).
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:313-360
// at 9df552b, registerNewSession.
func (p *providerSessions) registerNewSession(ctx context.Context, t target, o offer, registered func(uint16) *lifecycle) (_ offerAnswer, givenUp []uint16, unnamed bool, _ error) {
	a := &arrivedSession{p: p, t: t, offer: o, registered: registered}
	// An arrival after registerNewSession returned registers nothing: no one
	// would own the session.
	defer a.seal()
	answer, unanswered, err := p.offerWithClockRetry(ctx, t, o, a.learn)
	if err != nil {
		// The camera holds a session only this scope knows the id of.
		if a.forget() { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			return offerAnswer{}, []uint16{a.id}, false, err
		}
		return offerAnswer{}, nil, unanswered, err
	}
	if answer == nil {
		return offerAnswer{}, nil, true, stackError("node 0x%016X answered the offer without a WebRTCSessionID", t.nodeID)
	}
	id := answer.sessionID
	// learn registers the session unless its arrival did.
	a.learn(*answer) //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
	if a.isRefused() {
		// Answered once the service's Close began: no one would end it.
		return offerAnswer{}, []uint16{id}, false, ErrClosed
	}
	if a.learnedID() != id {
		// An internal invariant, not a camera's behaviour: the arrival and
		// the result are the same message, and the clock retry follows
		// only an INVALID_IN_STATE status, which carries no id. Should it
		// break, neither session can be routed: both are ended.
		if a.forget() { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			givenUp = append(givenUp, a.id)
		}
		return offerAnswer{}, append(givenUp, id), false, stackError("the offer's response for node 0x%016X named WebRTC session %d, its arrival session %d", t.nodeID, id, a.id)
	}
	if !a.trackable {
		return offerAnswer{}, []uint16{id}, false, stackError("the session node 0x%016X opened has no stream usage or neither video nor audio; an offer must name its streams", t.nodeID)
	}
	if a.upsertErr != nil {
		a.forget() //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
		return offerAnswer{}, []uint16{id}, false, a.upsertErr
	}
	return *answer, nil, false, nil
}

// arrivedSession registers the session a new offer's response names,
// once: registered, the recorded offer and the requestor's upsert, back
// to back, in the order of matterjs-server's registerNewSession
// (packages/ws-controller/src/controller/webRtcSessionStreams.ts:313-360 at
// 9df552b). learn runs at the response's arrival on the receive path and
// again when send returned; the second call finds the session registered.
// Once sealed — registerNewSession returned, or forget ran — learn does nothing:
// the queue notifier runs outside the exchange's lock and can still be
// delivering a response after the invoke failed.
type arrivedSession struct {
	p          *providerSessions
	t          target
	offer      offer
	registered func(uint16) *lifecycle

	mu        sync.Mutex
	learned   bool
	sealed    bool
	id        uint16
	session   wrdef.WebRTCSessionStruct
	trackable bool
	held      bool
	opening   uint64 // sessionRecord.opening, 0 until the session is recorded
	withdraw  func()
	upsertErr error
	// refused: the response arrived once the service's Close began, and
	// learn registered nothing.
	refused bool
}

func (a *arrivedSession) learn(answer offerAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.learned || a.sealed {
		return
	}
	a.learned, a.id = true, answer.sessionID
	if a.p.isClosed() {
		a.refused = true
		return
	}
	a.session, a.trackable = a.p.trackableSession(a.t, a.offer, answer)
	var life *lifecycle
	if a.registered != nil {
		life = a.registered(a.id)
	}
	if !a.trackable {
		return
	}
	a.p.recordMu.Lock()
	defer a.p.recordMu.Unlock()
	if a.p.isClosed() {
		// Close began after the check above: the session is ended, as
		// one answered after it.
		a.refused = true
		return
	}
	k := sessionKey{a.t, a.id}
	// A new session under the id starts unlisted: a mark an older session
	// under it left would let a report built before this offer remove it. A
	// re-offer keeps the mark.
	a.opening = a.p.open(k, func(r *sessionRecord) { r.owner, r.listed = life, false })
	if a.offer.sdp != nil {
		a.withdraw = a.p.offerSent(k, *a.offer.sdp)
	}
	a.upsertErr = a.p.requestor.upsert(a.p.values, a.session)
	a.held = a.upsertErr == nil
}

// isRefused reports whether learn refused the session for the service's
// Close.
func (a *arrivedSession) isRefused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused
}

// seal stops learn from registering a session from now on.
func (a *arrivedSession) seal() {
	a.mu.Lock()
	a.sealed = true
	a.mu.Unlock()
}

// learnedID is the id learn registered; reading it orders the caller
// after learn.
func (a *arrivedSession) learnedID() uint16 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.id
}

// forget undoes a registration: the requestor drops the session and the
// offer is withdrawn. It reports whether learn had registered one.
func (a *arrivedSession) forget() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sealed = true
	if !a.learned {
		return false
	}
	if a.held {
		a.p.requestor.remove(a.p.values, wrdef.KeyOf(a.session))
		a.held = false
	}
	if a.withdraw != nil {
		a.withdraw()
	}
	a.p.change(sessionKey{a.t, a.id}, func(r *sessionRecord) {
		if a.opening != 0 && r.opening == a.opening {
			r.owner, r.opening = nil, 0
		}
	})
	return true
}

// reOffer sends an offer for a session that is open. The session belongs to
// whoever started it, so a refusal only withdraws the offer, and the
// requestor's entry is left as it is; a missing one is added if
// trackableSession allows. Once the service's Close began it is [ErrClosed].
//
// The requestor holds the signals of a session it does not have until the
// entry is there or the offer failed.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:255-287
// at 9df552b, reOffer.
func (p *providerSessions) reOffer(ctx context.Context, t target, o offer) (offerAnswer, error) {
	k := sessionKey{t, *o.live}
	withdraw := p.offerSent(k, *o.sdp)
	if !p.tracks(k) {
		defer p.requestor.holdUnknown(p.fabricIndex, t.nodeID)()
	}
	answer, _, err := p.offerWithClockRetry(ctx, t, o, nil)
	if err == nil && answer == nil {
		err = stackError("node 0x%016X answered ProvideOffer without a WebRTCSessionID", t.nodeID)
	}
	if err != nil {
		withdraw()
		return offerAnswer{}, err
	}
	// The closed check and the upsert are one step against Close
	// (recordMu): an entry added before Close began is one Close ends.
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	if p.isClosed() {
		// Answered once the service's Close began, as newSession's arrival
		// refuses: the requestor gains no entry nothing would remove. A
		// re-offer never ends a session.
		withdraw()
		return offerAnswer{}, ErrClosed
	}
	if session, ok := p.trackableSession(t, o, *answer); ok && !p.tracks(k) {
		if err := p.requestor.upsert(ctx, session); err != nil {
			p.log.WarnContext(ctx, "camera.reoffer.untracked", slog.Int("webrtc_session_id", int(k.id)), slog.Any("err", err))
		} else {
			p.open(k, func(*sessionRecord) {})
		}
	}
	if !p.tracks(k) {
		withdraw()
	}
	return *answer, nil
}

// untracked are the requestor's entries of this fabric that tracked does
// not name: the sessions a host opened through the raw route.
func (p *providerSessions) untracked(tracked func(sessionKey) bool) []sessionKey {
	var out []sessionKey
	for _, s := range p.requestor.sessions() {
		if k := keyOf(s); s.FabricIndex == p.fabricIndex && !tracked(k) {
			out = append(out, k)
		}
	}
	return out
}

// reconcileUntracked drops requestor entries of the raw route whose session
// the camera lost, in a restart for example, without an End. Nobody else
// would: the registry does not know them, the sweep takes an entry for a live
// session, and the requestor would go on accepting signals. present is the
// controller's ids in one report of the endpoint; as in
// sessionRegistry.reconcile an entry has to be in one report before it can be
// missed in the next.
//
// matterjs-server at 9df552b keeps such an entry: it applies a report to
// registry lives only
// (packages/ws-controller/src/camera/sessionRegistry.ts:414-432), and a report
// takes a requestor entry away only through the registry's sessionVanished
// (packages/ws-controller/src/controller/MatterController.ts:588-591) — a
// divergence, the module's rule.
func (p *providerSessions) reconcileUntracked(t target, present map[uint16]bool, tracked func(sessionKey) bool) {
	for _, k := range p.unlisted(t, present, tracked) {
		if p.dropListed(k) {
			p.log.Info("camera.session.dropped_by_report", slog.Uint64("node_id", uint64(k.nodeID)), slog.Int("endpoint", int(k.endpointID)), slog.Int("webrtc_session_id", int(k.id)))
		}
	}
}

// unlisted marks the untracked sessions of the endpoint the report has and
// returns the marked ones it lacks.
func (p *providerSessions) unlisted(t target, present map[uint16]bool, tracked func(sessionKey) bool) []sessionKey {
	var out []sessionKey
	for _, k := range p.untracked(tracked) {
		switch {
		case k.target != t:
		case present[k.id]:
			p.change(k, func(r *sessionRecord) { r.listed = true })
		case p.record(k).listed:
			out = append(out, k)
		}
	}
	return out
}

// dropListed drops a listed raw entry a report no longer lists, deciding
// under recordMu: a session answered under the id since the mark was read
// recorded itself under recordMu and started unlisted (learn), so it is
// not dropped for the older session's absence. A session the registry
// took the id for since is its own (ownedByOther); a raw entry has no
// owner. It reports whether the entry was dropped.
func (p *providerSessions) dropListed(k sessionKey) bool {
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	if !p.record(k).listed || p.ownedByOther(k, nil) {
		return false
	}
	p.removeTracked(k)
	return true
}

// endSession ends a session and drops its records once the camera ended it
// or knew none (invokeEndSession).
func (p *providerSessions) endSession(ctx context.Context, k sessionKey, reason uint8) error {
	return invokeEndSession(ctx, func(ctx context.Context) error {
		return p.nodes.sendEndSession(ctx, k, reason)
	}, func(bool) { p.removeTracked(k) }) //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
}

// removeTracked forgets a session after this side ended it; after an End from
// the camera the requestor has done so itself.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:245-267
// at 9df552b.
func (p *providerSessions) removeTracked(k sessionKey) {
	if s, ok := p.entry(k); ok {
		p.requestor.remove(p.values, wrdef.KeyOf(s))
	}
	p.sessionEnded(k)
}

// removeTrackedOf is removeTracked for the session life names, applied
// when a report dropped it — possibly after the camera handed its id to a
// newer session, whose requestor entry and offer stay.
func (p *providerSessions) removeTrackedOf(k sessionKey, life *lifecycle) {
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	if !p.ownedByOther(k, life) {
		p.removeTracked(k)
	}
}

// abandon stops tracking a session this controller gave up and could not
// end; the next batch end sweeps the endpoint. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:269-276
// at 9df552b.
func (p *providerSessions) abandon(k sessionKey) {
	p.removeTracked(k)
	p.sweepAgain(k.target)
}

// sweepAgain has the next batch end sweep the endpoint.
func (p *providerSessions) sweepAgain(t target) {
	if p.watch != nil {
		p.watch.sweepAgain(t)
	}
}

// nodeRemoved forgets a node and drops its requestor sessions. Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:165-183
// at 9df552b.
func (p *providerSessions) nodeRemoved(nodeID datatype.NodeID) {
	if p.watch != nil {
		p.watch.nodeRemoved(nodeID)
	}
	for _, s := range p.requestor.sessions() {
		if s.PeerNodeId == nodeID && s.FabricIndex == p.fabricIndex {
			p.requestor.remove(p.values, wrdef.KeyOf(s))
			p.sessionEnded(keyOf(s))
		}
	}
}

// requestorSessionIDs are the ids of the provider's sessions the requestor
// holds on the endpoint.
func (p *providerSessions) requestorSessionIDs(t target) map[uint16]bool {
	out := map[uint16]bool{}
	for _, s := range p.requestor.sessions() {
		if s.FabricIndex == p.fabricIndex && keyOf(s).target == t {
			out[s.Id] = true
		}
	}
	return out
}
