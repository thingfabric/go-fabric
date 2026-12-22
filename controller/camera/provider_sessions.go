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

// offerStreams are the four stream fields of an offer request.
type offerStreams struct {
	videoStreams, audioStreams *[]uint16
	videoID, audioID           *spec.Nullable[uint16]
}

func streamsOf(fields spec.Encodable) *offerStreams {
	switch f := fields.(type) {
	case wpdef.ProvideOfferRequest:
		return &offerStreams{videoStreams: f.VideoStreams, audioStreams: f.AudioStreams, videoID: f.VideoStreamId, audioID: f.AudioStreamId}
	case wpdef.SolicitOfferRequest:
		return &offerStreams{videoStreams: f.VideoStreams, audioStreams: f.AudioStreams, videoID: f.VideoStreamId, audioID: f.AudioStreamId}
	}
	return nil
}

func withStreams(fields spec.Encodable, s *offerStreams) spec.Encodable {
	switch f := fields.(type) {
	case wpdef.ProvideOfferRequest:
		f.VideoStreams, f.AudioStreams, f.VideoStreamId, f.AudioStreamId = s.videoStreams, s.audioStreams, s.videoID, s.audioID
		return f
	case wpdef.SolicitOfferRequest:
		f.VideoStreams, f.AudioStreams, f.VideoStreamId, f.AudioStreamId = s.videoStreams, s.audioStreams, s.videoID, s.audioID
		return f
	}
	return fields
}

// selectWebRTCStreamFields reconciles an offer's stream fields with the
// provider's revision: both forms is refused (the provider answers
// INVALID_COMMAND, §11.5.6.1, §11.5.6.3); an empty list is refused; below
// revision 2, or with the revision unknown, a single-entry list becomes
// the singular id and a longer one is refused. A refusal changes nothing.
// Mirrors matterjs-server packages/ws-controller/src/controller/webRtcSessionStreams.ts:52-104
// at 0bd06f2.
func selectWebRTCStreamFields(fields spec.Encodable, revision uint16, known bool) (spec.Encodable, error) {
	s := streamsOf(fields)
	if s == nil {
		return fields, nil
	}
	var listed, singular []string
	if s.videoStreams != nil {
		listed = append(listed, "videoStreams")
	}
	if s.audioStreams != nil {
		listed = append(listed, "audioStreams")
	}
	if s.videoID != nil {
		singular = append(singular, "videoStreamId")
	}
	if s.audioID != nil {
		singular = append(singular, "audioStreamId")
	}
	if len(listed) > 0 && len(singular) > 0 {
		return nil, invalidArguments("%s cannot be sent together with %s: the WebRTC provider refuses a request that states both the stream lists and the stream ids they deprecate. Send one form for both media kinds.",
			strings.Join(listed, " and "), strings.Join(singular, " and "))
	}
	type entry struct {
		list, kind string
		ids        *[]uint16
		id         **spec.Nullable[uint16]
	}
	entries := []entry{{"videoStreams", "video", s.videoStreams, &s.videoID}, {"audioStreams", "audio", s.audioStreams, &s.audioID}}
	for _, e := range entries {
		if e.ids != nil && len(*e.ids) == 0 {
			return nil, invalidArguments("%s names no stream. Leave it out to ask for no %s stream.", e.list, e.kind)
		}
	}
	if known && revision >= streamListMinRevision {
		return fields, nil
	}
	why := "this controller has not read this camera's WebRTC Provider ClusterRevision"
	if known {
		why = "this camera's WebRTC Provider states cluster revision " + strconv.Itoa(int(revision))
	}
	for _, e := range entries {
		if e.ids != nil && len(*e.ids) > 1 {
			return nil, invalidArguments("%s names %d streams, and %s, so this request can carry one %s stream at most. Ask for one %s stream.", e.list, len(*e.ids), why, e.kind, e.kind)
		}
	}
	out := *s
	if s.videoStreams != nil {
		out.videoID, out.videoStreams = &spec.Nullable[uint16]{Value: (*s.videoStreams)[0]}, nil
	}
	if s.audioStreams != nil {
		out.audioID, out.audioStreams = &spec.Nullable[uint16]{Value: (*s.audioStreams)[0]}, nil
	}
	return withStreams(fields, &out), nil
}

// resolveWebRTCSessionStreams is a session's streams: a non-empty list
// verbatim; a stated id; a null id the provider's echo; nil when the
// request left the kind out. Mirrors matterjs-server
// packages/ws-controller/src/controller/webRtcSessionStreams.ts:24-39 at
// 0bd06f2.
func resolveWebRTCSessionStreams(list *[]uint16, requestID, responseID *spec.Nullable[uint16]) []uint16 {
	if list != nil && len(*list) > 0 {
		return slices.Clone(*list)
	}
	if requestID != nil && !requestID.Null {
		return []uint16{requestID.Value}
	}
	if requestID != nil && requestID.Null && responseID != nil && !responseID.Null {
		return []uint16{responseID.Value}
	}
	return nil
}

// tlsICEScheme is an ICE URL that needs a valid clock for its certificate
// check. Mirrors matterjs-server
// packages/ws-controller/src/controller/iceServerClock.ts:13 at 0bd06f2.
var tlsICEScheme = regexp.MustCompile(`(?i)^(turns|stuns):`)

// offerChecksClock reports whether the camera checks its clock for the
// offer: a SolicitOffer, or a ProvideOffer for a new session, with a
// turns: or stuns: ICE server (§11.5.6.1.10, §11.5.6.3.12). Mirrors
// matterjs-server packages/ws-controller/src/controller/iceServerClock.ts:16-40
// at 0bd06f2.
func offerChecksClock(fields spec.Encodable) bool {
	var servers *[]wpdef.ICEServerStruct
	switch f := fields.(type) {
	case wpdef.ProvideOfferRequest:
		if !f.WebRtcSessionId.Null {
			return false
		}
		servers = f.IceServers
	case wpdef.SolicitOfferRequest:
		servers = f.IceServers
	default:
		return false
	}
	if servers == nil {
		return false
	}
	for _, s := range *servers {
		if slices.ContainsFunc(s.Urls, tlsICEScheme.MatchString) {
			return true
		}
	}
	return false
}

// offerWithClockRetry sends an offer; when the camera checks its clock for
// it and refuses with INVALID_IN_STATE, it pushes time once and sends the
// same offer once more. A failed push, or a second offer failing without a
// device status, returns the first refusal; a second device refusal is
// returned. Mirrors matterjs-server
// packages/ws-controller/src/controller/iceServerClock.ts:42-93 at 0bd06f2.
func offerWithClockRetry(ctx context.Context, fields spec.Encodable, invoke func(context.Context) (any, error), syncTime func(context.Context) error, log *slog.Logger) (any, error) {
	resp, refusal := invoke(ctx)
	if refusal == nil || !statusIs(refusal, contract.StatusInvalidInState) || !offerChecksClock(fields) {
		return resp, refusal
	}
	if err := syncTime(ctx); err != nil {
		log.InfoContext(ctx, "camera.offer.clock_push_failed", slog.Any("err", err))
		return nil, refusal
	}
	resp, err := invoke(ctx)
	if err != nil {
		if _, ok := deviceStatusOf(err); ok {
			return nil, err
		}
		return nil, refusal
	}
	return resp, nil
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
	invokeProvider(ctx context.Context, t target, command string, fields spec.Encodable) (any, error)
	// invokeEstablishing is invokeProvider for ProvideOffer and
	// SolicitOffer; arrived, when not nil, is called with the response at
	// its arrival, decoded as the result is, on the receive path — before
	// the handler of a message the camera sends after it runs. It must
	// not block and must not call back into the node.
	invokeEstablishing(ctx context.Context, t target, command string, fields spec.Encodable, arrived func(resp any)) (any, error)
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
	log         *slog.Logger
	// cleanup is the context a cleanup end runs under: detached, within
	// the cleanup budget.
	cleanup func(context.Context) (context.Context, context.CancelFunc)
	// values is the service's values (its life without the
	// cancellation): the context of a requestor-table change no caller's
	// context reaches — an offer's answer at its arrival, a session a
	// report dropped. nil is context.Background().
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

// establish sends a ProvideOffer or SolicitOffer and stores the session
// with the local requestor; while it runs, the leftover sweep skips the
// endpoint. establishing is called with the id before the requestor holds
// the session. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:181-233
// at 0bd06f2.
func (p *providerSessions) establish(ctx context.Context, t target, fields spec.Encodable, establishing func(uint16)) (any, error) {
	return p.establishOwned(ctx, t, fields, func(id uint16) *lifecycle {
		if establishing != nil {
			establishing(id)
		}
		return nil
	})
}

// establishOwned is establish whose establishing returns the identity of
// the session it registered under the id, recorded with the session's
// offer and requestor entry.
func (p *providerSessions) establishOwned(ctx context.Context, t target, fields spec.Encodable, establishing func(uint16) *lifecycle) (any, error) {
	revision, known, err := p.nodes.providerRevision(t)
	if err != nil {
		return nil, err
	}
	origin := p.requestor.endpointID()
	switch f := fields.(type) {
	case wpdef.ProvideOfferRequest:
		f.OriginatingEndpointId = &origin
		fields = f
	case wpdef.SolicitOfferRequest:
		f.OriginatingEndpointId = origin
		fields = f
	}
	if fields, err = selectWebRTCStreamFields(fields, revision, known); err != nil {
		return nil, err
	}
	run := func() (any, error) {
		if po, ok := fields.(wpdef.ProvideOfferRequest); ok && !po.WebRtcSessionId.Null {
			return p.reOffer(ctx, t, po)
		}
		return p.newSession(ctx, t, fields, establishing)
	}
	if p.watch == nil {
		return run()
	}
	return establishingDo(p.watch, t, run)
}

// send invokes an establishing command with the clock retry; arrived hears
// each response at its arrival (providerNodes.invokeEstablishing).
func (p *providerSessions) send(ctx context.Context, t target, fields spec.Encodable, arrived func(resp any)) (any, error) {
	command := callSolicitOffer
	if _, ok := fields.(wpdef.ProvideOfferRequest); ok {
		command = callProvideOffer
	}
	return offerWithClockRetry(ctx, fields,
		func(ctx context.Context) (any, error) {
			return p.nodes.invokeEstablishing(ctx, t, command, fields, arrived)
		},
		func(ctx context.Context) error { return p.nodes.syncTime(ctx, t.nodeID) }, p.log)
}

// sessionIDOf is the id and echoed stream ids of an establishing
// command's response.
func sessionIDOf(resp any) (id uint16, video, audio *spec.Nullable[uint16], ok bool) {
	switch r := resp.(type) {
	case wpdef.ProvideOfferResponse:
		return r.WebRtcSessionId, r.VideoStreamId, r.AudioStreamId, true
	case wpdef.SolicitOfferResponse:
		return r.WebRtcSessionId, r.VideoStreamId, r.AudioStreamId, true
	}
	return 0, nil, nil, false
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
func (p *providerSessions) trackableSession(t target, fields spec.Encodable, resp any) (wrdef.WebRTCSessionStruct, bool) {
	id, rv, ra, _ := sessionIDOf(resp)
	s := streamsOf(fields)
	var usage *wpdef.StreamUsageEnum
	metadata := false
	switch f := fields.(type) {
	case wpdef.ProvideOfferRequest:
		usage = f.StreamUsage
		metadata = f.MetadataEnabled != nil && *f.MetadataEnabled
	case wpdef.SolicitOfferRequest:
		u := f.StreamUsage
		usage = &u
		metadata = f.MetadataEnabled != nil && *f.MetadataEnabled
	}
	video := resolveWebRTCSessionStreams(s.videoStreams, s.videoID, rv)
	audio := resolveWebRTCSessionStreams(s.audioStreams, s.audioID, ra)
	if !isTrackableWebRTCSession(usage, video, audio) {
		return wrdef.WebRTCSessionStruct{}, false
	}
	out := wrdef.WebRTCSessionStruct{Id: id, PeerNodeId: t.nodeID, PeerEndpointId: t.endpointID, StreamUsage: wrdef.StreamUsageEnum(*usage), MetadataEnabled: metadata, FabricIndex: p.fabricIndex}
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
func (p *providerSessions) endWithinBudget(ctx context.Context, cleanup func(context.Context) (context.Context, context.CancelFunc), t target, id uint16) {
	cctx, cancel := cleanup(ctx)
	defer cancel()
	if _, err := p.nodes.invokeProvider(cctx, t, callEndSession, wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: endReasonOutOfResources}); err != nil {
		p.log.WarnContext(cctx, "camera.session.cleanup_failed", slog.Int("webrtc_session_id", int(id)), slog.Any("err", err))
	}
}

// newSession establishes a session: the id goes to establishing, the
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
func (p *providerSessions) newSession(ctx context.Context, t target, fields spec.Encodable, establishing func(uint16) *lifecycle) (any, error) {
	a := &arrivedSession{p: p, t: t, fields: fields, establishing: establishing}
	// An arrival after newSession returned registers nothing: no one would
	// own the session.
	defer a.seal()
	resp, err := p.send(ctx, t, fields, a.learn)
	if err != nil {
		// The camera holds a session only this scope knows the id of.
		if a.forget() { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			p.endWithinBudget(ctx, p.cleanup, t, a.id)
		}
		return nil, err
	}
	id, _, _, ok := sessionIDOf(resp)
	if !ok {
		return nil, stackError("the offer did not return a WebRTCSessionID for node 0x%016X", t.nodeID)
	}
	// learn registers the session unless its arrival did.
	a.learn(resp) //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
	if a.isRefused() {
		// Answered once the service's Close began: no one would end it.
		p.endWithinBudget(ctx, p.cleanup, t, id)
		return nil, ErrClosed
	}
	if a.learnedID() != id {
		// An internal invariant, not a camera's behaviour: the arrival and
		// the result are the same message, and the clock retry follows
		// only an INVALID_IN_STATE status, which carries no id. Should it
		// break, neither session can be routed: both are ended.
		if a.forget() { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			p.endWithinBudget(ctx, p.cleanup, t, a.id)
		}
		p.endWithinBudget(ctx, p.cleanup, t, id)
		return nil, stackError("the offer's response for node 0x%016X named WebRTC session %d, its arrival session %d", t.nodeID, id, a.id)
	}
	if !a.trackable {
		p.endWithinBudget(ctx, p.cleanup, t, id)
		return nil, stackError("the offer for node 0x%016X produced a session with no stream usage or video/audio stream; deferred/auto-select streaming is not supported", t.nodeID)
	}
	if a.upsertErr != nil {
		if a.withdraw != nil {
			a.withdraw()
		}
		p.endWithinBudget(ctx, p.cleanup, t, id)
		return nil, a.upsertErr
	}
	return resp, nil
}

// arrivedSession registers the session a new offer's response names,
// once: establishing, the recorded offer and the requestor's upsert, back
// to back, in matterjs-server's order
// (packages/ws-controller/src/controller/webRtcSessionStreams.ts:284-308 at
// 0bd06f2). learn runs at the response's arrival on the receive path and
// again when send returned; the second call finds the session registered.
// Once sealed — newSession returned, or forget ran — learn does nothing:
// the queue notifier runs outside the exchange's lock and can still be
// delivering a response after the invoke failed.
type arrivedSession struct {
	p            *providerSessions
	t            target
	fields       spec.Encodable
	establishing func(uint16) *lifecycle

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

func (a *arrivedSession) learn(resp any) {
	id, _, _, ok := sessionIDOf(resp)
	if !ok {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.learned || a.sealed {
		return
	}
	a.learned, a.id = true, id
	if a.p.isClosed() {
		a.refused = true
		return
	}
	a.session, a.trackable = a.p.trackableSession(a.t, a.fields, resp)
	var life *lifecycle
	if a.establishing != nil {
		life = a.establishing(id)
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
	k := a.p.key(a.t, id)
	a.p.own(k, life)
	// A new session under the id starts unlisted: a mark an older session
	// under it left would let a report built before this offer remove it
	// (review II, R2-P6-store-2203). A re-offer keeps the mark.
	a.p.unlist(k)
	if po, ok := a.fields.(wpdef.ProvideOfferRequest); ok {
		a.withdraw = a.p.offerSent(k, po.Sdp)
	}
	a.upsertErr = a.p.requestor.upsert(a.p.valuesOr(), a.session)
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
		a.p.requestor.remove(a.p.valuesOr(), wrdef.KeyOf(a.session))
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
func (p *providerSessions) reOffer(ctx context.Context, t target, fields wpdef.ProvideOfferRequest) (any, error) {
	k := p.key(t, fields.WebRtcSessionId.Value)
	withdraw := p.offerSent(k, fields.Sdp)
	resp, err := p.send(ctx, t, fields, nil)
	if err != nil {
		withdraw()
		return nil, err
	}
	if _, _, _, ok := sessionIDOf(resp); !ok {
		withdraw()
		return nil, stackError("ProvideOffer did not return a WebRTCSessionID for node 0x%016X", t.nodeID)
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
		return nil, ErrClosed
	}
	if session, ok := p.trackableSession(t, fields, resp); ok && !p.tracks(k) {
		if err := p.requestor.upsert(ctx, session); err != nil {
			p.log.WarnContext(ctx, "camera.reoffer.untracked", slog.Int("webrtc_session_id", int(k.id)), slog.Any("err", err))
		}
	}
	if !p.tracks(k) {
		withdraw()
	}
	return resp, nil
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

// sendEndSession ends a session with UserHangup through the provider
// route and drops its records once the camera ended it or knew none
// (invokeEndSession).
func (p *providerSessions) sendEndSession(t target, id uint16) func(context.Context) error {
	return func(ctx context.Context) error {
		return invokeEndSession(ctx, func(ctx context.Context) error {
			_, err := p.nodes.invokeProvider(ctx, t, callEndSession, wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: endReasonUserHangup})
			return err
		}, func(bool) { p.removeTracked(t, id) }) //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
	}
}

// removeTracked drops a session this controller ended from the requestor
// and the recorded offers. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:235-258
// at 0bd06f2.
func (p *providerSessions) removeTracked(t target, id uint16) {
	k := p.key(t, id)
	if s, ok := trackedSessionOf(p.requestor.sessions(), k); ok {
		p.requestor.remove(p.valuesOr(), wrdef.KeyOf(s))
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
			p.requestor.remove(p.valuesOr(), wrdef.KeyOf(s))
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

// valuesOr is p.values, context.Background() when none was set (a table
// built without a service, in a test).
func (p *providerSessions) valuesOr() context.Context {
	if p.values == nil {
		return context.Background()
	}
	return p.values
}
