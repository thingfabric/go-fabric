// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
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
	"thingfabric.dev/go-fabric/datatype"
)

// streamListMinRevision is the WebRtcTransportProvider ClusterRevision from
// which VideoStreams and AudioStreams replace the singular ids. Mirrors
// matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:44-45
// at 0bd06f2.
const streamListMinRevision = 2

// selectWebRTCStreamFields reconciles an offer's stream fields with the
// provider's revision: both forms is refused (the provider answers
// INVALID_COMMAND, §11.5.6.1, §11.5.6.3); an empty list is refused; below
// revision 2, or with the revision unknown, a single-entry list becomes
// the singular id and a longer one is refused. A refusal changes nothing.
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:52-104
// at 0bd06f2.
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
		return offer{}, invalidArguments("%s cannot be sent together with %s: the WebRTC provider refuses a request that states both the stream lists and the stream ids they deprecate. Send one form for both media kinds.",
			strings.Join(listed, " and "), strings.Join(singular, " and "))
	}
	for _, k := range kinds {
		if k.streams.list != nil && len(*k.streams.list) == 0 {
			return offer{}, invalidArguments("%sStreams names no stream. Leave it out to ask for no %s stream.", k.name, k.name)
		}
	}
	if known && revision >= streamListMinRevision {
		return o, nil
	}
	why := "this controller has not read this camera's WebRTC Provider ClusterRevision"
	if known {
		why = "this camera's WebRTC Provider states cluster revision " + strconv.Itoa(int(revision))
	}
	for _, k := range kinds {
		list := k.streams.list
		switch {
		case list == nil:
		case len(*list) > 1:
			return offer{}, invalidArguments("%sStreams names %d streams, and %s, so this request can carry one %s stream at most. Ask for one %s stream.", k.name, len(*list), why, k.name, k.name)
		default:
			*k.streams = offeredStreams{id: &spec.Nullable[uint16]{Value: (*list)[0]}}
		}
	}
	return o, nil
}

// resolve is the session's streams of the kind: a non-empty list verbatim;
// a stated id; for a null id the one the camera answered; nil when the
// request left the kind out. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:24-39 at
// 0bd06f2.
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
// packages/ws-controller/src/controller/iceServerClock.ts:13 at 0bd06f2.
var tlsICEScheme = regexp.MustCompile(`(?i)^(turns|stuns):`)

// checksClock reports whether the camera checks its clock for the
// offer: a SolicitOffer, or a ProvideOffer for a new session, with a
// turns: or stuns: ICE server (§11.5.6.1.10, §11.5.6.3.12). Mirrors
// matterjs-server packages/ws-controller/src/controller/iceServerClock.ts:16-40
// at 0bd06f2.
func (o offer) checksClock() bool {
	if o.live != nil || o.iceServers == nil {
		return false
	}
	return slices.ContainsFunc(*o.iceServers, func(s wpdef.ICEServerStruct) bool { return slices.ContainsFunc(s.Urls, tlsICEScheme.MatchString) })
}

// providerKey is a session with the provider endpoint it runs on, the
// address every route uses for it. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:136-143 at
// 0bd06f2.
type providerKey struct {
	id          uint16
	fabricIndex datatype.FabricIndex
	peerNodeID  datatype.NodeID
	peerEP      datatype.EndpointNumber
}

// providerNodes is what the session layer needs from the camera nodes.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:24-50
// at 0bd06f2.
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
	sendEndSession(ctx context.Context, t target, sessionID uint16, reason uint8) error
	syncTime(ctx context.Context, nodeID datatype.NodeID) error
}

// requestorTable is the controller's WebRtcTransportRequestor: its
// endpoint, the OriginatingEndpointID of every offer, and its session
// table.
//
// upsert and remove are the requestor's host setters
// (camera.Requestor.UpsertSession, RemoveSession): ctx is the caller's
// where one reaches the change, the service's values otherwise.
type requestorTable interface {
	endpointID() datatype.EndpointNumber
	sessions() []wrdef.WebRTCSessionStruct
	upsert(ctx context.Context, s wrdef.WebRTCSessionStruct) error
	remove(ctx context.Context, k wrdef.SessionKey)
}

// providerSessions is this controller's side of the WebRTC sessions it
// holds with cameras: it establishes them, keeps the local requestor's
// records and the offers the answers are checked against. Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:79-278
// at 0bd06f2.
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

	mu     sync.Mutex
	offers map[providerKey]*sentOffer
	// owners is the identity of the session each key's offer and
	// requestor entry were recorded for, guarded by mu; recordMu orders
	// that recording against an end applied by identity, so a late end
	// of an older session under the id cannot remove a newer one's
	// (review II, R2-P1-cam-b-02).
	owners   map[providerKey]*lifecycle
	recordMu sync.Mutex
	// listed, guarded by mu: the requestor entries the registry does not
	// name that a CurrentSessions report has listed (reconcileUntracked).
	listed map[providerKey]bool
	// closed, guarded by mu and set under recordMu too: the Service's
	// Close began; a new session answered from now on is ended, not
	// registered (review II, R2-P2-stop-03). Every requestor upsert
	// checks it under recordMu, so once close returned no entry is added
	// and Close's end of the untracked entries sees every one added
	// before (review II, R2-P6-conc-2201).
	closed bool

	// dropping, nil outside tests, runs in reconcileUntracked between the
	// decision to drop an entry and the drop (R2-C2-conc-2202).
	dropping func(k providerKey)
}

// newProviderSessions is a session layer over the nodes and the requestor;
// watch is nil for none.
func newProviderSessions(values context.Context, nodes providerNodes, requestor requestorTable, fabricIndex datatype.FabricIndex, watch *sessionWatch, clk clock.Clock, log *slog.Logger) *providerSessions {
	return &providerSessions{nodes: nodes, requestor: requestor, fabricIndex: fabricIndex, watch: watch, clk: clk, log: log, values: values, offers: map[providerKey]*sentOffer{}}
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

func (p *providerSessions) key(t target, id uint16) providerKey {
	return providerKey{id: id, fabricIndex: p.fabricIndex, peerNodeID: t.nodeID, peerEP: t.endpointID}
}

// sentOffer is one recorded send of an offer; its address tells two sends
// of the same SDP apart.
type sentOffer struct{ sdp string }

// offerSent records the SDP sent for the session, so the camera's answer
// can be narrowed to it; the returned function withdraws this send: while
// it is still the record, the offer it replaced comes back, or the key
// goes when it replaced none (review II, R2-P6-wire-2204). Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcCallbackBridge.ts:125-135
// at 0bd06f2.
func (p *providerSessions) offerSent(k providerKey, sdp string) func() {
	sent := &sentOffer{sdp: sdp}
	p.mu.Lock()
	if p.offers == nil {
		p.offers = map[providerKey]*sentOffer{}
	}
	replaced := p.offers[k]
	p.offers[k] = sent
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.offers[k] != sent {
			return
		}
		if replaced == nil {
			delete(p.offers, k)
		} else {
			p.offers[k] = replaced
		}
	}
}

// offerOf is the recorded offer of a session.
func (p *providerSessions) offerOf(k providerKey) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	sent, ok := p.offers[k]
	if !ok {
		return "", false
	}
	return sent.sdp, true
}

// sessionEnded drops the recorded offer of a session that ended.
func (p *providerSessions) sessionEnded(k providerKey) {
	p.mu.Lock()
	delete(p.offers, k)
	delete(p.owners, k)
	delete(p.listed, k)
	p.mu.Unlock()
}

// own records whose session the key's offer and requestor entry are; nil
// is a session no registration names. The caller holds recordMu.
func (p *providerSessions) own(k providerKey, life *lifecycle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if life == nil {
		delete(p.owners, k)
		return
	}
	if p.owners == nil {
		p.owners = map[providerKey]*lifecycle{}
	}
	p.owners[k] = life
}

// ownedByOther reports whether the key's records belong to another
// session than life. The caller holds recordMu.
func (p *providerSessions) ownedByOther(k providerKey, life *lifecycle) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	o := p.owners[k]
	return o != nil && o != life
}

// sessionEndedOf is sessionEnded for the session life names: the records
// of a newer session under the id stay.
func (p *providerSessions) sessionEndedOf(k providerKey, life *lifecycle) {
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	if p.ownedByOther(k, life) {
		return
	}
	p.sessionEnded(k)
}

// trackedSessionOf is the requestor's entry for the session on the
// endpoint. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:145-157 at
// 0bd06f2.
func trackedSessionOf(sessions []wrdef.WebRTCSessionStruct, k providerKey) (wrdef.WebRTCSessionStruct, bool) {
	for _, s := range sessions {
		if s.Id == k.id && s.FabricIndex == k.fabricIndex && s.PeerNodeId == k.peerNodeID && s.PeerEndpointId == k.peerEP {
			return s, true
		}
	}
	return wrdef.WebRTCSessionStruct{}, false
}

func (p *providerSessions) tracks(k providerKey) bool {
	_, ok := trackedSessionOf(p.requestor.sessions(), k)
	return ok
}

// establish sends an offer and stores its session with the local
// requestor; while it runs, the leftover sweep skips the endpoint.
// registered, when not nil, is called with a new session's id before the
// requestor holds the session, and returns the identity recorded with the
// session's offer and requestor entry, nil for a session no registration
// names. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:181-233
// at 0bd06f2.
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

// offerWithClockRetry sends an offer; when the camera checks its clock for
// it and refuses with INVALID_IN_STATE, it pushes time once and sends the
// same offer once more. A failed push, or a second offer failing without a
// device status, returns the first refusal; a second device refusal is
// returned. Mirrors matterjs-server
// packages/ws-controller/src/controller/iceServerClock.ts:42-93 at 0bd06f2.
func (p *providerSessions) offerWithClockRetry(ctx context.Context, t target, o offer, arrived func(offerAnswer)) (*offerAnswer, error) {
	answer, refusal := p.nodes.sendOffer(ctx, t, o, arrived)
	if refusal == nil || !statusIs(refusal, contract.StatusInvalidInState) || !o.checksClock() {
		return answer, refusal
	}
	if err := p.nodes.syncTime(ctx, t.nodeID); err != nil {
		p.log.InfoContext(ctx, "camera.offer.clock_push_failed", slog.Any("err", err))
		return nil, refusal
	}
	answer, err := p.nodes.sendOffer(ctx, t, o, arrived)
	if err != nil {
		if _, ok := deviceStatusOf(err); ok {
			return nil, err
		}
		return nil, refusal
	}
	return answer, nil
}

// isTrackableWebRTCSession reports whether a session can be stored in the
// WebRTCSessionStruct: a stream usage (mandatory) and a video or audio
// stream (choice a, min 1). Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:106-124 at
// 0bd06f2.
func isTrackableWebRTCSession(usage *wpdef.StreamUsageEnum, video, audio []uint16) bool {
	return usage != nil && (video != nil || audio != nil)
}

// trackableSession is the requestor entry for the session, false when the
// request lacks what the struct requires: a stream usage and a video or
// audio stream. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:339-364 at
// 0bd06f2.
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
// OutOfResources, within the cleanup budget. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:193-215 at
// 0bd06f2.
func (p *providerSessions) endWithinBudget(ctx context.Context, t target, id uint16) {
	cctx, cancel := cleanupContext(ctx, p.clk)
	defer cancel()
	if err := p.nodes.sendEndSession(cctx, t, id, endReasonOutOfResources); err != nil {
		p.log.WarnContext(cctx, "camera.session.cleanup_failed", slog.Int("webrtc_session_id", int(id)), slog.Any("err", err))
	}
}

// newSession establishes a session: the id goes to registered, the
// offer is recorded before the requestor holds the session, and a session
// that cannot be tracked or stored is ended. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:270-317 at
// 0bd06f2.
//
// The session is registered at the response's arrival, on the receive
// path (arrivedSession), before the handler of the camera's Answer can
// run: the camera sends it on the same CASE session right after the
// response, and the served requestor answers NOT_FOUND to an Answer for a
// session it does not hold (cluster/camera Requestor.findSessionStrict;
// matter.js packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts:305-336
// at effbe2151). The registration at the arrival is why the controller
// takes no Requestor.HoldUnknownSignals hold (notes/parity/by_design.md,
// BD-Matter-Camera-RequestorRegistersAtArrival). matterjs-server registers the session after the invoke
// resolves, and the local requestor accepts the camera's signalling from
// then on (packages/ws-controller/src/camera/sessionRegistry.ts:284-296 at
// 0bd06f2); on Node the response's continuation runs to its end before the
// Answer's datagram is decoded — a runtime property Go's scheduling does
// not have, so the registration moves to the arrival (issue 464).
func (p *providerSessions) newSession(ctx context.Context, t target, o offer, registered func(uint16) *lifecycle) (offerAnswer, error) {
	a := &arrivedSession{p: p, t: t, offer: o, registered: registered}
	// An arrival after newSession returned registers nothing: no one would
	// own the session.
	defer a.seal()
	answer, err := p.offerWithClockRetry(ctx, t, o, a.learn)
	if err != nil {
		// The camera holds a session only this scope knows the id of.
		if a.forget() { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			p.endWithinBudget(ctx, t, a.id)
		}
		return offerAnswer{}, err
	}
	if answer == nil {
		return offerAnswer{}, stackError("the offer did not return a WebRTCSessionID for node 0x%016X", t.nodeID)
	}
	id := answer.sessionID
	// learn registers the session unless its arrival did.
	a.learn(*answer) //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
	if a.isRefused() {
		// Answered once the service's Close began: no one would end it.
		p.endWithinBudget(ctx, t, id)
		return offerAnswer{}, ErrClosed
	}
	if a.learnedID() != id {
		// An internal invariant, not a camera's behaviour: the arrival and
		// the result are the same message, and the clock retry follows
		// only an INVALID_IN_STATE status, which carries no id. Should it
		// break, neither session can be routed: both are ended.
		if a.forget() { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			p.endWithinBudget(ctx, t, a.id)
		}
		p.endWithinBudget(ctx, t, id)
		return offerAnswer{}, stackError("the offer's response for node 0x%016X named WebRTC session %d, its arrival session %d", t.nodeID, id, a.id)
	}
	if !a.trackable {
		p.endWithinBudget(ctx, t, id)
		return offerAnswer{}, stackError("the offer for node 0x%016X produced a session with no stream usage or video/audio stream; deferred/auto-select streaming is not supported", t.nodeID)
	}
	if a.upsertErr != nil {
		if a.withdraw != nil {
			a.withdraw()
		}
		p.endWithinBudget(ctx, t, id)
		return offerAnswer{}, a.upsertErr
	}
	return *answer, nil
}

// arrivedSession registers the session a new offer's response names,
// once: registered, the recorded offer and the requestor's upsert, back
// to back, in matterjs-server's order
// (packages/ws-controller/src/controller/webRtcSessionStreams.ts:284-308 at
// 0bd06f2). learn runs at the response's arrival on the receive path and
// again when send returned; the second call finds the session registered.
// Once sealed — newSession returned, or forget ran — learn does nothing:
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
		// one answered after it (review II, R2-P6-conc-2201).
		a.refused = true
		return
	}
	k := a.p.key(a.t, a.id)
	a.p.own(k, life)
	// A new session under the id starts unlisted: a mark an older session
	// under it left would let a report built before this offer remove it
	// (review II, R2-P6-store-2203). A re-offer keeps the mark.
	a.p.unlist(k)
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
	return true
}

// reOffer is a ProvideOffer naming a session the camera holds: it never
// ends a session nor overwrites a requestor entry; it adds one only when
// absent and trackable. The offer is withdrawn when the camera refuses it
// or the requestor does not hold the session, and an answer that arrives
// once the service's Close began adds nothing and returns [ErrClosed].
// Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:240-268 at
// 0bd06f2.
func (p *providerSessions) reOffer(ctx context.Context, t target, o offer) (offerAnswer, error) {
	k := p.key(t, *o.live)
	withdraw := p.offerSent(k, *o.sdp)
	answer, err := p.offerWithClockRetry(ctx, t, o, nil)
	if err == nil && answer == nil {
		err = stackError("ProvideOffer did not return a WebRTCSessionID for node 0x%016X", t.nodeID)
	}
	if err != nil {
		withdraw()
		return offerAnswer{}, err
	}
	// The closed check and the upsert are one step against Close
	// (recordMu): an entry added before Close began is one Close ends
	// (review II, R2-P6-conc-2201).
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	if p.isClosed() {
		// Answered once the service's Close began, as newSession's arrival
		// refuses: the requestor gains no entry nothing would remove. A
		// re-offer never ends a session (review II, rework of
		// R2-P2-stop-03).
		withdraw()
		return offerAnswer{}, ErrClosed
	}
	if session, ok := p.trackableSession(t, o, *answer); ok && !p.tracks(k) {
		if err := p.requestor.upsert(ctx, session); err != nil {
			p.log.WarnContext(ctx, "camera.reoffer.untracked", slog.Int("webrtc_session_id", int(k.id)), slog.Any("err", err))
		}
	}
	if !p.tracks(k) {
		withdraw()
	}
	return *answer, nil
}

// untracked are the requestor's entries of this fabric that tracked does
// not name: the sessions a host opened through the raw route (review II,
// R2-P6-fsm-2202).
func (p *providerSessions) untracked(tracked func(t target, id uint16) bool) []wrdef.WebRTCSessionStruct {
	var out []wrdef.WebRTCSessionStruct
	for _, s := range p.requestor.sessions() {
		if s.FabricIndex == p.fabricIndex && !tracked(target{s.PeerNodeId, s.PeerEndpointId}, s.Id) {
			out = append(out, s)
		}
	}
	return out
}

// unlist clears the listed mark of a key.
func (p *providerSessions) unlist(k providerKey) {
	p.mu.Lock()
	delete(p.listed, k)
	p.mu.Unlock()
}

// reconcileUntracked applies one CurrentSessions report of an endpoint
// (present: the ids it lists for this controller) to the requestor's
// entries of this fabric on that endpoint the registry does not name — the
// raw route's — as the registry applies a report to its own sessions
// (sessionRegistry.reconcile): an entry the report lists is marked listed,
// and one an earlier report listed and this one does not is dropped, its
// records with it, as a vanished session's are. A report built before the
// offer does not list the session, so only a listed entry can go. The
// camera dropped the session without an End (a restart); kept, the entry
// would count as held for the sweep and the requestor would accept
// signals for a dead id. matterjs-server at 0bd06f2 keeps it: it applies
// a report to registry lives only
// (packages/ws-controller/src/camera/sessionRegistry.ts:414-432), and a
// report takes a requestor entry away only through the registry's
// sessionVanished
// (packages/ws-controller/src/controller/MatterController.ts:581-584) —
// a divergence, the module's rule (review II, R2-P6-store-2203, decision
// 207).
func (p *providerSessions) reconcileUntracked(t target, present map[uint16]bool, tracked func(t target, id uint16) bool) {
	for _, s := range p.requestor.sessions() {
		if s.FabricIndex != p.fabricIndex || s.PeerNodeId != t.nodeID || s.PeerEndpointId != t.endpointID || tracked(t, s.Id) {
			continue
		}
		k := p.key(t, s.Id)
		p.mu.Lock()
		listed := p.listed[k]
		if present[s.Id] && !listed {
			if p.listed == nil {
				p.listed = map[providerKey]bool{}
			}
			p.listed[k] = true
		}
		p.mu.Unlock()
		if present[s.Id] || !listed {
			continue
		}
		if p.dropping != nil {
			p.dropping(k)
		}
		if p.dropListed(t, s.Id) {
			p.log.Info("camera.session.dropped_by_report", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)), slog.Int("webrtc_session_id", int(s.Id)))
		}
	}
}

// dropListed drops a listed raw entry a report no longer lists, deciding
// under recordMu: a session answered under the id since the mark was read
// recorded itself under recordMu and started unlisted (learn), so it is
// not dropped for the older session's absence (review II,
// R2-C2-conc-2202). A session the registry took the id for since is its
// own (ownedByOther); a raw entry has no owner. It reports whether the
// entry was dropped.
func (p *providerSessions) dropListed(t target, id uint16) bool {
	k := p.key(t, id)
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	p.mu.Lock()
	listed := p.listed[k]
	p.mu.Unlock()
	if !listed || p.ownedByOther(k, nil) {
		return false
	}
	p.removeTracked(t, id)
	return true
}

// endSession ends a session and drops its records once the camera ended it
// or knew none (invokeEndSession).
func (p *providerSessions) endSession(ctx context.Context, t target, id uint16, reason uint8) error {
	return invokeEndSession(ctx, func(ctx context.Context) error {
		return p.nodes.sendEndSession(ctx, t, id, reason)
	}, func(bool) { p.removeTracked(t, id) }) //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
}

// removeTracked drops a session this controller ended from the requestor
// and the recorded offers. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:235-258
// at 0bd06f2.
func (p *providerSessions) removeTracked(t target, id uint16) {
	k := p.key(t, id)
	if s, ok := trackedSessionOf(p.requestor.sessions(), k); ok {
		p.requestor.remove(p.values, wrdef.KeyOf(s))
	}
	p.sessionEnded(k)
}

// removeTrackedOf is removeTracked for the session life names, applied
// when a report dropped it — possibly after the camera handed its id to a
// newer session, whose requestor entry and offer stay.
func (p *providerSessions) removeTrackedOf(t target, id uint16, life *lifecycle) {
	p.recordMu.Lock()
	defer p.recordMu.Unlock()
	if p.ownedByOther(p.key(t, id), life) {
		return
	}
	p.removeTracked(t, id)
}

// abandon stops tracking a session this controller gave up and could not
// end; the next batch end sweeps the endpoint. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:260-267
// at 0bd06f2.
func (p *providerSessions) abandon(t target, id uint16) {
	p.removeTracked(t, id)
	if p.watch != nil {
		p.watch.sweepAgain(t.nodeID, t.endpointID)
	}
}

// nodeRemoved forgets a node and drops its requestor sessions. Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:157-176
// at 0bd06f2.
func (p *providerSessions) nodeRemoved(nodeID datatype.NodeID) {
	if p.watch != nil {
		p.watch.nodeRemoved(nodeID)
	}
	for _, s := range p.requestor.sessions() {
		if s.PeerNodeId == nodeID && s.FabricIndex == p.fabricIndex {
			p.requestor.remove(p.values, wrdef.KeyOf(s))
			p.sessionEnded(providerKey{id: s.Id, fabricIndex: s.FabricIndex, peerNodeID: s.PeerNodeId, peerEP: s.PeerEndpointId})
		}
	}
}

// requestorSessionIDs are the ids of the provider's sessions the requestor
// holds on the endpoint.
func (p *providerSessions) requestorSessionIDs(nodeID datatype.NodeID, endpointID datatype.EndpointNumber) map[uint16]bool {
	out := map[uint16]bool{}
	for _, s := range p.requestor.sessions() {
		if s.PeerNodeId == nodeID && s.FabricIndex == p.fabricIndex && s.PeerEndpointId == endpointID {
			out[s.Id] = true
		}
	}
	return out
}
