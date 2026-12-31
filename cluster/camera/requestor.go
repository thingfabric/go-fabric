// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts (matter.js) — pin lifts are followed function by function.

package camera

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// EarlySignalHoldTime is matter.js's EARLY_SIGNAL_HOLD_TIME
// (WebRtcTransportRequestorServer.ts:24): [Requestor.HoldUnknownSignals]
// keeps no signal longer.
const EarlySignalHoldTime = 5 * time.Second

// RequestorConfig carries the construction parameters of a [Requestor].
type RequestorConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port receives the signalling; nil drops it (the commands are still
	// checked and answered).
	Port wrdef.RequestorPort
	// Clock times the wait of a held signal ([EarlySignalHoldTime]); nil is
	// the system clock.
	Clock clock.Clock
	// Logger receives the Debug lines of the sessions CurrentSessions takes and
	// drops, camera.requestor.session_added and .session_removed; slog.Default
	// when nil. The server does not know the endpoint it is on, so a host that
	// serves more than one hands in a logger that names it.
	Logger *slog.Logger
}

// Requestor implements [contract.ClusterServer] for WebRtcTransportRequestor,
// the server of a camera controller. The camera invokes Offer, Answer,
// IceCandidates and End on it; the server checks each against the session the
// host registered for the peer's fabric and node, tracks the sessions in
// CurrentSessions, and hands the signalling to the [wrdef.RequestorPort].
// This file ports parts of matter.js
// packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts:48-389.
//
// CurrentSessions is the host's to keep: [Requestor.UpsertSession],
// [Requestor.RemoveSession]; only the peer's End and the removal of its
// fabric take a session out without it. A new session's signalling can
// overtake the response that names its id, which is what
// [Requestor.HoldUnknownSignals] is for. An End's removal, and a fabric's
// ([Requestor.MatterDropFabric]), waits for the Offer, Answer and
// IceCandidates calls at the port, so the port sees no signal for a session
// after its End; a port that blocks in one of them holds back meanwhile every
// End and every removal of a fabric that holds a session or a hold (the node
// drops an index's state at a fabric's addition too; a fabric with neither
// returns at once), and may itself call UpsertSession or RemoveSession. The
// node installs the Operate entry the peer needs in the fabrics its host
// grants (node.WebRTCRequestorConfig.GrantFabric,
// node/webrtc_requestor_acl.go; matter.js
// WebRtcTransportRequestorServer.ts:117-128 and :142-180 write it into the
// first fabric its own controller administers).
type Requestor struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv.
	specserver.SelfHeld

	srv  *specserver.Server
	port wrdef.RequestorPort

	clock clock.Clock
	log   *slog.Logger

	// deliver orders a signal's delivery against End's removal: Offer,
	// Answer and IceCandidates hold it shared from the session's lookup
	// through the port call, End and MatterDropFabric hold it exclusively
	// while they remove sessions, so the port never sees a signal for a
	// session after its End (matter.js holds the behaviour lock from the lookup through the
	// event, #lockSession WebRtcTransportRequestorServer.ts:316-317, and
	// End removes under the same lock, :293-295). It is not pub: a port
	// may call UpsertSession or RemoveSession from inside a signal. The
	// lock order is deliver, pub, the spec server's, mu.
	deliver sync.RWMutex
	// pub serialises the changes of the session table with their
	// publication; mu guards sessions, the table CurrentSessions reports,
	// the holds, the waiters and recheck. Nothing is told under deliver or
	// pub (reentry): each change is told after both are released
	// ([begin], [holdOp]).
	pub      sync.Mutex
	mu       sync.Mutex
	sessions []wrdef.WebRTCSessionStruct
	// holds are the [Requestor.HoldUnknownSignals] holds; two holds for
	// one peer are two entries (matter.js's Set of PeerAddress objects,
	// WebRtcTransportRequestorServer.ts:106-107).
	holds map[*signalHold]struct{}
	// waiters are the held signals, each with the session key it waits
	// for; a committed change that tracks a waiter's key marks it, so the
	// waiter leaves its wait even when a later change removed the session
	// before the waiter looked again.
	waiters map[*signalWaiter]struct{}
	// recheck is closed, and replaced, when a held signal's wait may have
	// ended: a committed change of the table, a released hold, a quiesce
	// (matter.js internal.recheck,
	// WebRtcTransportRequestorServer.ts:417-421).
	recheck chan struct{}
	// heldForTests, nil in production, runs under pub once a change is
	// stored: a test that blocks in it holds the table as a transaction
	// holds matter.js's lock.
	heldForTests func()

	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile
}

// maxHeldSignals is how many signals of one peer wait for their registration
// at once. A camera that signals before its response is read sends an Offer
// and the candidates it has until then; each signal that waits keeps its
// payload and the goroutine that handles it. The module's own judgement:
// matter.js holds any number
// (WebRtcTransportRequestorServer.ts:361-388, #awaitRegistration at 2fc8945be).
const maxHeldSignals = 32

// signalWaiter is one held signal: the key it waits for, and whether a
// committed change tracked that key since the signal started waiting
// (matter.js re-checks #isHeld in the continuation of the committed change,
// WebRtcTransportRequestorServer.ts:373-383 with recheck from
// #sessionsChanged :231).
type signalWaiter struct {
	key        wrdef.SessionKey
	registered bool
}

// signalHold is one hold: the provider's fabric and node, the session key
// without its id (matter.js PeerAddress,
// WebRtcTransportRequestorServer.ts:106 — signals name no provider endpoint).
type signalHold struct {
	fabricIndex datatype.FabricIndex
	peerNodeID  datatype.NodeID
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Requestor)(nil)
	_ contract.ClusterDataVersion      = (*Requestor)(nil)
	_ contract.AttributeChangeNotifier = (*Requestor)(nil)
	_ contract.Lifecycle               = (*Requestor)(nil)
	_ specserver.AttributeSetter       = (*Requestor)(nil)
	_ specserver.CommandRegistrar      = (*Requestor)(nil)
)

// NewRequestor builds a WebRtcTransportRequestor server with no session.
func NewRequestor(cfg RequestorConfig) (*Requestor, error) {
	if err := versiondef.Check(cfg.Version, "camera.RequestorConfig"); err != nil {
		return nil, err
	}
	r := &Requestor{profile: cfg.Version, port: cfg.Port, clock: clock.Or(cfg.Clock), log: cmp.Or(cfg.Logger, slog.Default()), holds: map[*signalHold]struct{}{}, waiters: map[*signalWaiter]struct{}{}, recheck: make(chan struct{})}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		wrdef.CmdOffer:         r.offer,
		wrdef.CmdAnswer:        r.answer,
		wrdef.CmdIceCandidates: r.iceCandidates,
		wrdef.CmdEnd:           r.end,
	}
	srv, err := specserver.New(wrdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	r.srv, r.Elements, r.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values{wrdef.AttrCurrentSessions: spec.List[wrdef.WebRTCSessionStruct]{}}); err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	return r, nil
}

// Sessions returns the tracked sessions, in the order they were added: a
// deep copy, which the caller may change.
func (r *Requestor) Sessions() []wrdef.WebRTCSessionStruct {
	r.mu.Lock()
	defer r.mu.Unlock()
	return deepcopy.Each(r.sessions)
}

// UpsertSession stores a session in CurrentSessions, in place of the one with
// its [wrdef.SessionKey] if there is one, and then delivers the signals held
// for it ([Requestor.HoldUnknownSignals]). A client of cluster revision 1 reads
// VideoStreamId and AudioStreamId: each repeats element 0 of VideoStreams and
// AudioStreams, null for an empty list. The table is held to the attribute's schema; a session it
// refuses is an error and changes nothing. Mirrors matter.js
// WebRtcTransportRequestorServer.ts:193-207.
//
// It must not be called from the server's own change notification.
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (r *Requestor) UpsertSession(ctx context.Context, session wrdef.WebRTCSessionStruct) error {
	ctx = hostcall.Enter(ctx)
	enriched := session.Clone()
	enriched.VideoStreamId = firstStream(session.VideoStreams)
	enriched.AudioStreamId = firstStream(session.AudioStreams)
	return r.change(ctx, contract.OriginHostSet, func(sessions []wrdef.WebRTCSessionStruct) ([]wrdef.WebRTCSessionStruct, bool) {
		idx := slices.IndexFunc(sessions, func(s wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(s) == wrdef.KeyOf(session) })
		if idx == -1 {
			return append(sessions, enriched), true
		}
		sessions[idx] = enriched
		return sessions, true
	})
}

// RemoveSession stops tracking a session, after the host tore its stream
// down; a key no session has changes nothing. Mirrors matter.js
// WebRtcTransportRequestorServer.ts:216-222.
// ctx is the host's, entered as [Requestor.UpsertSession] enters it.
func (r *Requestor) RemoveSession(ctx context.Context, key wrdef.SessionKey) {
	ctx = hostcall.Enter(ctx)
	_ = r.change(ctx, contract.OriginHostSet, func(sessions []wrdef.WebRTCSessionStruct) ([]wrdef.WebRTCSessionStruct, bool) {
		return removeKey(sessions, key)
	})
}

// removeKey drops the session of key; false when no session has it.
func removeKey(sessions []wrdef.WebRTCSessionStruct, key wrdef.SessionKey) ([]wrdef.WebRTCSessionStruct, bool) {
	if !slices.ContainsFunc(sessions, func(s wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(s) == key }) {
		return sessions, false
	}
	return slices.DeleteFunc(sessions, func(s wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(s) == key }), true
}

// HoldUnknownSignals makes the signals of fabricIndex's node peerNodeID wait
// whose session CurrentSessions does not have. A host needs it around a
// SolicitOffer or ProvideOffer without a session id.
//
// Such a signal, one for an ended session included, waits for the first of
// three: its session is stored, which delivers it; the peer's last hold is
// released, or [EarlySignalHoldTime] is over, which refuse it (NOT_FOUND, and
// the [wrdef.RequestorRefusals] report). A waiting signal releases its CASE
// session's turn, so the peer's other messages on that session are handled
// meanwhile. Signals held for one session are delivered without an order
// among them once it is registered: an IceCandidates may reach the port
// before the Offer it belongs to, and a held End may remove the session
// before a held Offer, which is then refused NOT_FOUND. matter.js does not
// order one session's events either
// (WebRtcTransportRequestorServer.ts:427-428; the test comment
// WebRtcTransportRequestorServerTest.ts:1337-1338).
//
// release comes after the attempt to register the session. After a failed
// attempt it comes before the host's EndSession as well, or the signals of
// the failed session would wait for [EarlySignalHoldTime]. Each call is its
// own hold; release is idempotent, and only its first call can end a wait.
// [Requestor.MatterClose] ends every hold taken before it; a hold taken
// afterwards holds again.
//
// Mirrors matter.js WebRtcTransportRequestorServer.ts:101-115
// (holdUnknownSignals; its doc :59-101), with the holds ended by
// #endHolds :137-140. A method of the server rather than a function over
// an endpoint, so matter.js's ImplementationError for an endpoint without
// the behavior (:103-105) has no Go counterpart.
func (r *Requestor) HoldUnknownSignals(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (release func()) {
	h := &signalHold{fabricIndex: fabricIndex, peerNodeID: peerNodeID}
	r.mu.Lock()
	r.holds[h] = struct{}{}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.holds[h]; ok {
			delete(r.holds, h)
			r.recheckLocked()
		}
	}
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops. Every hold ends and every
// held signal whose session is still not tracked is refused, with the
// [wrdef.RequestorRefusals] report; the server stays usable, and a hold taken
// afterwards holds again. Mirrors matter.js
// WebRtcTransportRequestorServer.ts:137-140 (#endHolds), which runs when
// the node goes offline (:123) and when the behavior is disposed
// (:131-135).
func (r *Requestor) MatterClose(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.holds)
	r.recheckLocked()
	return nil
}

// MatterStart implements [contract.Lifecycle]: Requestor arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*Requestor) MatterStart(context.Context) error { return nil }

// recheckLocked wakes the held signals to look again (matter.js
// recheck.emit()). The caller holds mu.
func (r *Requestor) recheckLocked() {
	close(r.recheck)
	r.recheck = make(chan struct{})
}

// isHeldLocked reports whether a signal for key waits: a hold for its peer
// exists and its session is not tracked. Mirrors matter.js
// WebRtcTransportRequestorServer.ts:344-346 (#isHeld). The caller holds
// mu.
func (r *Requestor) isHeldLocked(key wrdef.SessionKey) bool {
	if slices.ContainsFunc(r.sessions, func(s wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(s) == key }) {
		return false
	}
	for h := range r.holds {
		if h.fabricIndex == key.FabricIndex && h.peerNodeID == key.PeerNodeID {
			return true
		}
	}
	return false
}

// waitingLocked is how many signals of key's peer wait. The caller holds mu.
func (r *Requestor) waitingLocked(key wrdef.SessionKey) (n int) {
	for w := range r.waiters {
		if w.key.FabricIndex == key.FabricIndex && w.key.PeerNodeID == key.PeerNodeID {
			n++
		}
	}
	return n
}

// firstStream is a stream list's first id, null for none (matter.js
// `session.videoStreams?.[0] ?? null`).
func firstStream(streams *[]uint16) *spec.Nullable[uint16] {
	v := spec.NullOf[uint16]()
	if streams != nil && len(*streams) > 0 {
		v = spec.ValueOf((*streams)[0])
	}
	return &v
}

// change applies edit to a copy of the table and publishes the result when
// edit reports a change and the schema admits it.
//
// The table is kept between the store and the notification
// ([specserver.Server.SetAttributesKept]): a change listener, and whatever
// it wakes, reads through Sessions() the table it is told about. keep runs
// under the spec server's lock, so it takes only mu, and no holder of mu
// calls the spec server: the lock order is pub, then the server's, then
// mu. Mirrors matter.js Datasource.ts at 2fc8945be: commit2 makes the
// committed values canonical (:1475-1489, the assignment :1488) before
// postCommit emits the change events (:1520), and a refused commit's
// values never become canonical (rollback, :1539-1540). The table is
// published under ctx.
//
// The sessions the change added and dropped are logged once it holds, after
// the locks and before the listeners hear of it.
func (r *Requestor) change(ctx context.Context, origin contract.Origin, edit func([]wrdef.WebRTCSessionStruct) ([]wrdef.WebRTCSessionStruct, bool)) error {
	var before, after []wrdef.WebRTCSessionStruct
	logged := afterRelease(ctx, func() { r.logSessions(ctx, before, after) })
	tx, tell := begin(ctx, r.srv)
	defer tell() // after pub's release, or op's: see begin
	defer logged()
	r.pub.Lock()
	defer r.pub.Unlock()
	type sessions = []wrdef.WebRTCSessionStruct
	table := kept[sessions]{
		pub: &r.pub, mu: &r.mu, state: &r.sessions, clone: deepcopy.Each[wrdef.WebRTCSessionStruct],
		then: r.sessionsChangedLocked,
	}
	var held, stored sessions
	if err := table.store(tx, origin, func(next *sessions) map[datatype.AttributeID]any {
		held = slices.Clone(*next) // edit may write to next
		list, changed := edit(*next)
		if !changed {
			return nil
		}
		*next = nonNil(list)
		value := deepcopy.Each(*next)
		stored = value
		return wrdef.Patch{CurrentSessions: &value}.AttributeValues()
	}); err != nil {
		return fmt.Errorf("camera: CurrentSessions: %w", err)
	}
	if stored != nil {
		before, after = held, stored
	}
	if r.heldForTests != nil {
		r.heldForTests()
	}
	return nil
}

// logSessions writes a line for each session after has and before does not, and
// for each before had and after does not. A session stored again under its key
// is neither.
func (r *Requestor) logSessions(ctx context.Context, before, after []wrdef.WebRTCSessionStruct) {
	if !r.log.Enabled(ctx, slog.LevelDebug) {
		return
	}
	missing := func(event string, of, in []wrdef.WebRTCSessionStruct) {
		for _, s := range of {
			if slices.ContainsFunc(in, func(o wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(o) == wrdef.KeyOf(s) }) {
				continue
			}
			r.log.LogAttrs(ctx, slog.LevelDebug, event, slog.Int("webrtc_session_id", int(s.Id)), slog.Int("fabric_index", int(s.FabricIndex)),
				slog.Uint64("node_id", uint64(s.PeerNodeId)), slog.Int("peer_endpoint", int(s.PeerEndpointId)))
		}
	}
	missing("camera.requestor.session_removed", before, after)
	missing("camera.requestor.session_added", after, before)
}

// sessionsChangedLocked marks the held signals whose session the table now
// tracks and wakes them all (matter.js #sessionsChanged,
// packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts:230-231
// at 2fc8945be); the caller holds mu.
func (r *Requestor) sessionsChangedLocked() {
	for w := range r.waiters {
		if !w.registered && slices.ContainsFunc(r.sessions, func(s wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(s) == w.key }) {
			w.registered = true
		}
	}
	r.recheckLocked()
}

// SetAttributes implements [specserver.AttributeSetter]: CurrentSessions
// replaces the table, each session as [Requestor.UpsertSession] stores it.
// ctx is the host's, entered as [Requestor.UpsertSession] enters it.
func (r *Requestor) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		if id != wrdef.AttrCurrentSessions {
			return fmt.Errorf("%w: camera: WebRtcTransportRequestor attribute 0x%04X", specserver.ErrNotHeld, id)
		}
	}
	v, ok := values[wrdef.AttrCurrentSessions]
	if !ok {
		return nil
	}
	var list []wrdef.WebRTCSessionStruct
	switch l := v.(type) {
	case []wrdef.WebRTCSessionStruct:
		list = l
	case spec.List[wrdef.WebRTCSessionStruct]:
		list = l
	default:
		return fmt.Errorf("%w: camera: CurrentSessions %T", specserver.ErrInvalidValue, v)
	}
	next := make([]wrdef.WebRTCSessionStruct, 0, len(list))
	for _, s := range list {
		s.VideoStreamId = firstStream(s.VideoStreams)
		s.AudioStreamId = firstStream(s.AudioStreams)
		next = append(next, s)
	}
	return r.change(ctx, contract.OriginHostSet, func([]wrdef.WebRTCSessionStruct) ([]wrdef.WebRTCSessionStruct, bool) { return next, true })
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (r *Requestor) MatterDataVersion() datatype.DataVersion { return r.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets the change\'s context
// without its cancellation.
func (r *Requestor) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return r.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (r *Requestor) SettleChanges(ctx context.Context) { r.srv.SettleChanges(ctx) }

// readPlain resolves an attribute for a local caller: CurrentSessions
// holds every fabric's sessions.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (r *Requestor) readPlain(attrID datatype.AttributeID) (any, bool) {
	return r.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

// readScoped is MatterRead's read by its reader.
// CurrentSessions is a fabric-sensitive list ("R S A"): a peer's read sees
// the sessions of its own fabric only, whether or not it filters, and a
// session without a fabric sees none. Mirrors matter.js
// packages/node/src/behavior/state/managed/values/ListManager.ts:615-634 at 2fc8945be
// (createProxy: a fabric-sensitive list is filtered for every read of a
// remote actor).
func (r *Requestor) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, _, request := subject.FabricView()
	if attrID != wrdef.AttrCurrentSessions || !request {
		return r.readPlain(attrID) //nolint:contextcheck // MatterRead is the unfiltered cluster-interface read
	}
	out := spec.List[wrdef.WebRTCSessionStruct]{}
	for _, s := range r.Sessions() {
		if fabric != 0 && s.FabricIndex == fabric {
			out = append(out, s)
		}
	}
	return out, true
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (r *Requestor) MatterDescribe() contract.ClusterDescription {
	d := r.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [Requestor.readScoped] for a reader its value depends on, and
// [Requestor.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (r *Requestor) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := r.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, r.profile, r.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return r.readPlain(attrID)
}

// MatterWrite answers every write by the definition: the cluster has no
// writable attribute.
//
// It names the attributes the generated server's write changed.
func (r *Requestor) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return r.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches a signalling command; a host's handler runs in
// its place ([specserver.SelfHeld.Handle]).
func (r *Requestor) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &r.SelfHeld, cmdID, fields)
}

// offer carries out Offer: the session the peer names is surfaced with the
// request. Mirrors matter.js WebRtcTransportRequestorServer.ts:257-261.
func (r *Requestor) offer(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[wrdef.OfferRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportRequestor: Offer payload %T", fields)
	}
	key, err := r.awaitSession(ctx, wrdef.SignalOffer, req.WebRtcSessionId)
	if err != nil {
		return nil, err
	}
	r.deliver.RLock()
	defer r.deliver.RUnlock()
	session, err := r.findSessionStrict(ctx, wrdef.SignalOffer, key)
	if err != nil {
		return nil, err
	}
	if r.port != nil {
		r.port.Offer(ctx, session, req)
	}
	return nil, nil
}

// answer carries out Answer: the session is surfaced with the SDP. Mirrors
// matter.js WebRtcTransportRequestorServer.ts:267-271.
func (r *Requestor) answer(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[wrdef.AnswerRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportRequestor: Answer payload %T", fields)
	}
	key, err := r.awaitSession(ctx, wrdef.SignalAnswer, req.WebRtcSessionId)
	if err != nil {
		return nil, err
	}
	r.deliver.RLock()
	defer r.deliver.RUnlock()
	session, err := r.findSessionStrict(ctx, wrdef.SignalAnswer, key)
	if err != nil {
		return nil, err
	}
	if r.port != nil {
		r.port.Answer(ctx, session, req.Sdp)
	}
	return nil, nil
}

// iceCandidates carries out IceCandidates: an empty list is
// CONSTRAINT_ERROR before any session is looked up or waited for (a peer's
// empty list is refused by the request's schema already, "min 1"); the
// session is surfaced with the candidates. Mirrors matter.js
// WebRtcTransportRequestorServer.ts:275-286.
func (r *Requestor) iceCandidates(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[wrdef.IceCandidatesRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportRequestor: IceCandidates payload %T", fields)
	}
	if len(req.IceCandidates) == 0 {
		return nil, spec.Errorf(contract.StatusConstraintError, "WebRtcTransportRequestor: no ICE candidate")
	}
	key, err := r.awaitSession(ctx, wrdef.SignalIceCandidates, req.WebRtcSessionId)
	if err != nil {
		return nil, err
	}
	r.deliver.RLock()
	defer r.deliver.RUnlock()
	session, err := r.findSessionStrict(ctx, wrdef.SignalIceCandidates, key)
	if err != nil {
		return nil, err
	}
	if r.port != nil {
		r.port.IceCandidates(ctx, session, req.IceCandidates)
	}
	return nil, nil
}

// end carries out End: the session leaves the table, then it is surfaced
// with the reason. The lookup and the removal are one step under pub, so
// of two Ends for one session one removes it and is surfaced, and the
// other is refused NOT_FOUND, as is an End for a session the host removed
// while the End waited. The removal waits for every Offer, Answer and
// IceCandidates already at the port (deliver), so none reaches the port
// after the End for its session. Mirrors matter.js
// WebRtcTransportRequestorServer.ts:292-297 (removeSession under the lock
// #lockSession took, :293-295).
func (r *Requestor) end(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[wrdef.EndRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportRequestor: End payload %T", fields)
	}
	key, err := r.awaitSession(ctx, wrdef.SignalEnd, req.WebRtcSessionId)
	if err != nil {
		return nil, err
	}
	var session wrdef.WebRTCSessionStruct
	found := false
	// The removal is told after deliver is released (see holdOp), so a
	// listener may deliver a signal.
	ctx, tell := holdOp(ctx)
	r.deliver.Lock()
	err = r.change(ctx, contract.OriginCommand, func(sessions []wrdef.WebRTCSessionStruct) ([]wrdef.WebRTCSessionStruct, bool) {
		idx := slices.IndexFunc(sessions, func(s wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(s) == key })
		if idx < 0 {
			return sessions, false
		}
		session, found = sessions[idx], true
		return slices.Delete(sessions, idx, idx+1), true
	})
	r.deliver.Unlock()
	tell()
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, r.refuse(ctx, wrdef.SignalEnd, key)
	}
	if r.port != nil {
		r.port.End(ctx, session, wrdef.WebRTCEndReasonEnum(req.Reason))
	}
	return nil, nil
}

// findSessionStrict finds the session of key — the id a signal names on
// the peer's fabric from the peer's node, once a held signal's wait ended
// ([Requestor.awaitSession]). An unknown session is reported to the
// port's [wrdef.RequestorRefusals] and answered NOT_FOUND. The caller holds
// deliver shared. Mirrors matter.js WebRtcTransportRequestorServer.ts:305-336
// (#lockSession and #sessionOrRefuse: the lookup after the wait :316-317,
// :326, the refusal :327-334).
func (r *Requestor) findSessionStrict(ctx context.Context, signal wrdef.Signal, key wrdef.SessionKey) (wrdef.WebRTCSessionStruct, error) {
	r.mu.Lock()
	idx := slices.IndexFunc(r.sessions, func(s wrdef.WebRTCSessionStruct) bool { return wrdef.KeyOf(s) == key })
	var session wrdef.WebRTCSessionStruct
	if idx >= 0 {
		session = r.sessions[idx]
	}
	r.mu.Unlock()
	if idx < 0 {
		return wrdef.WebRTCSessionStruct{}, r.refuse(ctx, signal, key)
	}
	return session, nil
}

// refuse reports a signal for an unknown session to the port's
// [wrdef.RequestorRefusals] and returns its NOT_FOUND. Mirrors matter.js
// WebRtcTransportRequestorServer.ts:327-334 (refused.emit :332; the
// debug line's wait outcome :328-331 has no Go counterpart, see
// notes/parity/by_design.md).
func (r *Requestor) refuse(ctx context.Context, signal wrdef.Signal, key wrdef.SessionKey) error {
	if obs, ok := r.port.(wrdef.RequestorRefusals); ok {
		obs.Refused(ctx, signal, key.ID, key.FabricIndex, key.PeerNodeID)
	}
	return spec.Errorf(contract.StatusNotFound, "WebRTC session %d not found", key.ID)
}

// awaitSession returns the session key a signal names for the invoking
// peer, after the signal's wait for its registration: a command without a
// remote node session behind it (a local call, a group message) fails, as
// matter.js's assertRemoteActor and NodeSession.assert throw (#peer,
// WebRtcTransportRequestorServer.ts:338-342). A signal for an untracked
// session of a held peer waits — at most [EarlySignalHoldTime] from its
// arrival, a timer started once and not restarted — until its session is
// tracked (a committed change tracked it, even if a later one removed it
// again before the signal looked), no hold for its peer is left, or ctx
// ends. It waits holding
// neither pub, nor mu, nor the spec server's lock (matter.js
// lockOnInvoke = false, :57), and it hands its CASE session's turn to the
// session's next message first, so the peer's other signals on that
// session are not queued behind it. With [maxHeldSignals] of its peer waiting
// a signal does not wait, and is refused as after its time
// (BD-Matter-Camera-HeldSignalsBounded). Mirrors matter.js
// WebRtcTransportRequestorServer.ts:361-388 (#awaitRegistration).
func (r *Requestor) awaitSession(ctx context.Context, signal wrdef.Signal, id uint16) (wrdef.SessionKey, error) {
	// Only a peer has a node session behind it, and its fabric is the one
	// Subject.FabricView reads: a subject nobody stated — or one built by
	// hand without a peer's auth mode — is no peer and has no fabric, the
	// node itself is no request, and a group message has no session.
	subject := contract.SubjectOf(ctx)
	if !subject.IsPeer() || subject.IsGroup() {
		return wrdef.SessionKey{}, spec.Errorf(contract.StatusFailure, "WebRtcTransportRequestor: %s needs a peer's node session", signal)
	}
	fabric, _, _ := subject.FabricView()
	node := subject.NodeID
	key := wrdef.SessionKey{ID: id, FabricIndex: fabric, PeerNodeID: node}
	w := &signalWaiter{key: key}
	r.mu.Lock()
	held := r.isHeldLocked(key) && r.waitingLocked(key) < maxHeldSignals
	if held {
		r.waiters[w] = struct{}{}
	}
	r.mu.Unlock()
	if !held {
		return key, nil
	}
	defer func() {
		r.mu.Lock()
		delete(r.waiters, w)
		r.mu.Unlock()
	}()
	timeout := r.clock.NewTimer(EarlySignalHoldTime) // from the arrival
	defer timeout.Stop()
	sessionturn.Leave(ctx)
	for {
		r.mu.Lock()
		held, wake := !w.registered && r.isHeldLocked(key), r.recheck
		r.mu.Unlock()
		if !held {
			return key, nil
		}
		select {
		case <-wake:
		case <-timeout.C():
			return key, nil
		case <-ctx.Done():
			return key, nil
		}
	}
}

// The host methods the typed server's Host returns.
var _ wrdef.Host = (*Requestor)(nil)
