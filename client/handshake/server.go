// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// FabricResolver gives a CASE responder our side of the fabric a Sigma1
// addresses.
type FabricResolver interface {
	// FabricForDestination returns the first fabric one of whose
	// candidate destination ids equals destinationID for initiatorRandom,
	// false for none — matter.js FabricManager.findFabricFromDestinationId
	// (packages/protocol/src/fabric/FabricManager.ts:354-382 at effbe2151).
	// A fabric being deleted is not returned: matter.js throws
	// FabricNotFoundError for it (:360-362) as for no match (:381).
	FabricForDestination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (Fabric, bool)
	// FabricByIndex returns the fabric of a resumption record — matter.js
	// keeps the fabric in the record (SessionManager.ts:837-839,
	// CaseServer.ts:162 at effbe2151).
	FabricByIndex(fabricIndex datatype.FabricIndex) (Fabric, bool)
}

// FabricList is a [FabricResolver] over a fixed list of fabrics, in the
// order matter.js's FabricManager iterates them (FabricManager.ts:309).
type FabricList []Fabric

// FabricForDestination implements [FabricResolver]: the candidate is the
// destination id of the fabric's operational IPK, root public key, fabric
// id and our node id (Fabric.destinationIdsFor with the one IPK a
// controller fabric holds).
func (l FabricList) FabricForDestination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (Fabric, bool) {
	for _, f := range l {
		if f.Identity == nil {
			continue
		}
		id := f.Identity
		if sigma.ComputeDestinationID(id.IPK, initiatorRandom, f.RootPublicKey, id.FabricID, id.NodeID) == destinationID {
			return f, true
		}
	}
	return Fabric{}, false
}

// FabricByIndex implements [FabricResolver].
func (l FabricList) FabricByIndex(fabricIndex datatype.FabricIndex) (Fabric, bool) {
	for _, f := range l {
		if f.Identity != nil && f.Identity.FabricIndex == fabricIndex {
			return f, true
		}
	}
	return Fabric{}, false
}

// CASEServerConfig configures [NewCASEServer].
type CASEServerConfig struct {
	// Fabrics resolves the fabric a Sigma1 addresses. Required.
	Fabrics FabricResolver
	// Resumption holds the resumption records: a resuming Sigma1 is
	// looked up by its resumption id, and every established session's
	// record is saved. Nil neither resumes nor saves.
	Resumption ResumptionStore
	// OnSession is called with every session the responder established
	// and its fabric index, as its establishment completes — matter.js's
	// session joins SessionManager.sessions on its established event
	// (SessionManager.ts:1274-1280 at effbe2151), the establishment
	// completed at CaseServer.ts:215 (resumed, once the initiator's
	// Success arrived) or :341 (full, at the first transmission of our
	// Success, before its acknowledgement is awaited)
	// — which a peer set observes to adopt the session
	// (packages/protocol/src/peer/PeerSet.ts:104-110). It runs inside the
	// establishment, before the per-peer cap's eviction the establishment
	// sets off, so no effect of an establishment is observable before the
	// session is handed over (F-b25ed960-44); it must not block on the
	// session's own handshake. It runs before the record is saved, as
	// matter.js saves it after (CaseServer.ts:225-226, :366-367). Nil
	// ignores it.
	OnSession func(s *exchange.Session, fabricIndex datatype.FabricIndex)
	// Logger receives the diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// CASEServer is the controller's CASE responder: a peer that opens CASE to
// us — a node re-establishing its subscriptions after a restart — is
// answered as a device answers a controller. It is the port of matter.js
// packages/protocol/src/session/case/CaseServer.ts:50-360 at db91886c
// over secure/sigma's Responder, which holds the cryptography; this type
// holds the exchange loop, the status reports, the session and the
// record.
type CASEServer struct {
	mgr *exchange.Manager
	cfg CASEServerConfig
	log *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	// mu guards closed and wg.
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup

	// seen are the initiator randoms of the Sigma1s that started a
	// handshake, pending those of the Sigma1s being checked
	// ([CASEServer.claim]); guarded by seenMu. pending holds one entry per
	// handshake in flight, so the manager's inbound sessions bound it.
	seenMu    sync.Mutex
	seen      map[[sigma.RandomSize]byte]time.Duration
	seenOrder [][sigma.RandomSize]byte
	pending   map[[sigma.RandomSize]byte]bool
	clock     clock.Clock

	// resuming are the resumption ids a resume holds ([recordLookup]);
	// guarded by seenMu. An id leaves with the end of its resume; one whose
	// record could not be replaced stays for the server's life. The set is
	// bounded by those resumes, each with a valid resume MIC over a record
	// the store held.
	resuming map[string]bool
}

// Bounds of the initiator randoms the responder remembers (review II,
// R2-P3-ctl-lan-02; module's own — neither matter.js's CaseServer nor
// connectedhomeip's CASESession remembers them). The lifetime is the
// longest an inbound unsecured session lives and so the longest a
// handshake a Sigma1 opened can hold its slot (client/exchange/manager.go
// inboundUnsecuredLifetime = 60 s); the count is the number of such
// sessions the manager holds at once (maxInboundUnsecuredSessions = 256).
const (
	seenSigma1Lifetime = 60 * time.Second
	seenSigma1Limit    = 256
)

// errRepeatedSigma1 ends a handshake whose Sigma1 started one before: it
// is answered with nothing.
var errRepeatedSigma1 = errors.New("handshake: a Sigma1 with this initiator random started a handshake before")

// NewCASEServer returns the responder over mgr. [CASEServer.Register]
// installs it.
func NewCASEServer(mgr *exchange.Manager, cfg CASEServerConfig) (*CASEServer, error) {
	if mgr == nil || cfg.Fabrics == nil {
		return nil, errors.New("handshake: a CASE server needs a manager and a FabricResolver")
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &CASEServer{
		mgr: mgr, cfg: cfg, log: log, ctx: ctx, cancel: cancel,
		seen: map[[sigma.RandomSize]byte]time.Duration{}, pending: map[[sigma.RandomSize]byte]bool{}, clock: clock.System{},
		resuming: map[string]bool{},
	}, nil
}

// claim takes random for a Sigma1 about to be checked, false when a Sigma1
// with it is being checked or started a handshake within
// [seenSigma1Lifetime]. A Sigma1 is fresh for its initiator: each
// handshake draws a new random (matter.js CaseClient.ts:120 at effbe2151,
// connectedhomeip CASESession.cpp:798-800 at 043d5633), and a retransmission
// rides the session it came on, whose duplicate detection answers it. So
// a repeat under another source node id is a copy, and the work of a
// Sigma2 for it would hold a session for nobody. The claim ends with
// [CASEServer.remember] or [CASEServer.release].
func (c *CASEServer) claim(random [sigma.RandomSize]byte) bool {
	now := clock.MonotonicOf(c.clock)
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	if at, ok := c.seen[random]; c.pending[random] || ok && now-at < seenSigma1Lifetime {
		return false
	}
	c.pending[random] = true
	return true
}

// release ends a claim whose Sigma1 started no handshake: a Sigma1 that
// addressed none of our fabrics costs nothing and is not remembered, so
// it cannot crowd out the randoms that did.
func (c *CASEServer) release(random [sigma.RandomSize]byte) {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	delete(c.pending, random)
}

// remember ends a claim whose Sigma1 started a handshake: random is
// remembered, the oldest forgotten beyond [seenSigma1Limit] or past
// [seenSigma1Lifetime].
func (c *CASEServer) remember(random [sigma.RandomSize]byte) {
	now := clock.MonotonicOf(c.clock)
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	delete(c.pending, random)
	for len(c.seenOrder) > 0 {
		oldest := c.seenOrder[0]
		if len(c.seenOrder) < seenSigma1Limit && now-c.seen[oldest] < seenSigma1Lifetime {
			break
		}
		delete(c.seen, oldest)
		c.seenOrder = c.seenOrder[1:]
	}
	if _, ok := c.seen[random]; !ok {
		c.seenOrder = append(c.seenOrder, random)
	}
	c.seen[random] = now
}

// forget drops random from the remembered randoms: its handshake ended
// before its first answer reached the wire ([CASEServer.sendAnswer]), so
// the initiator's retransmission of the Sigma1 is not a copy but the only
// way that handshake can go on (review II, R2-P3-dr-ctl-06).
func (c *CASEServer) forget(random [sigma.RandomSize]byte) {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	if _, ok := c.seen[random]; !ok {
		return
	}
	delete(c.seen, random)
	if i := slices.Index(c.seenOrder, random); i >= 0 {
		c.seenOrder = slices.Delete(c.seenOrder, i, i+1)
	}
}

// sendAnswer sends the handshake's first answer to the Sigma1 with random,
// Sigma2 or Sigma2_Resume. A send whose first transmission the socket
// refused put nothing on the wire — the exchange returns
// [exchange.ErrNetwork] for that transmission only and logs a refused
// retransmission (client/exchange/exchange.go Send, transmitLocked and
// retransmit) — so the Sigma1 is forgotten: the initiator's MRP
// retransmission of it, on a new unsecured session once this one closed,
// starts the handshake again. A Sigma2 that left and was not
// acknowledged keeps the Sigma1 remembered, as a copy of it would.
func (c *CASEServer) sendAnswer(ctx context.Context, x *exchange.Exchange, random [sigma.RandomSize]byte, reply mrp.HandshakeReply) error {
	err := send(ctx, x, reply.Opcode, reply.Payload, exchange.SendOptions{ExpectedProcessingTime: ExpectedCryptoProcessingTime})
	if errors.Is(err, exchange.ErrNetwork) {
		c.forget(random)
	}
	return err
}

// Register installs the responder as the manager's Secure Channel handler,
// which receives the Sigma1 of an unsecured session a peer opens —
// matter.js SecureChannelProtocol.ts:96-100 (the CaseServer it creates)
// and :146-148 (Sigma1 dispatched to it).
func (c *CASEServer) Register() {
	c.mgr.SetProtocolHandler(mrp.SecureChannelProtocolID, c.Serve)
}

// Close removes the responder from the manager, ends the handshakes in
// flight and waits for them.
func (c *CASEServer) Close() {
	c.mgr.SetProtocolHandler(mrp.SecureChannelProtocolID, nil)
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	c.wg.Wait()
}

// Serve answers the CASE handshake the peer opened on x with first, its
// Sigma1. It is the responder's exchange.ProtocolHandler. Mirrors matter.js
// CaseServer.onNewExchange (CaseServer.ts:62-102 at effbe2151): the handshake; on an
// error a StatusReport unless the exchange counts as closed or a message
// we sent is unacknowledged (:84-88) — NoSharedTrustRoots when no fabric
// matched (:90-92), nothing when the peer reported the failure itself or
// stopped answering (:93-94), InvalidParam otherwise (:95); and in every
// case the unsecured session closes (:97-100). A handshake the server's
// Close cut short reports nothing.
func (c *CASEServer) Serve(x *exchange.Exchange, first *exchange.Message) {
	defer x.Session().Close()
	defer x.Close()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.wg.Add(1)
	c.mu.Unlock()
	defer c.wg.Done()
	err := c.handleSigma1(c.ctx, x, first)
	if err == nil {
		return
	}
	if errors.Is(err, errRepeatedSigma1) {
		c.log.Debug("matter.controller.case_server.failed", slog.Any("err", err))
		return
	}
	c.log.Info("matter.controller.case_server.failed", slog.Any("err", err))
	if c.ctx.Err() != nil || x.ConsiderClosed() || x.HasUnackedMessage() {
		return
	}
	var code mrp.SecureChannelStatusCode
	switch {
	case errors.Is(err, sigma.ErrNoSharedTrustRoots):
		code = mrp.SecureChannelStatusNoSharedTrustRoots
	case causedByPeerStatusOrUnresponsive(err):
		return
	default:
		code = mrp.SecureChannelStatusInvalidParam
	}
	if serr := c.sendStatus(c.ctx, x, mrp.GeneralStatusFailure, code); serr != nil {
		c.log.Debug("matter.controller.case_server.status_failed", slog.Any("err", serr))
	}
}

// causedByPeerStatusOrUnresponsive is CaseServer.ts:94's (at effbe2151)
// causedBy(error, ChannelStatusResponseError, PeerUnresponsiveError): the
// peer's own StatusReport, or a peer that did not answer
// (PeerMessageMissingError extends PeerUnresponsiveError).
func causedByPeerStatusOrUnresponsive(err error) bool {
	var status *exchange.StatusReportError
	var unresponsive *exchange.PeerUnresponsiveError
	return errors.As(err, &status) || errors.As(err, &unresponsive) || errors.Is(err, &exchange.PeerUnresponsiveError{})
}

// sendStatus sends a Secure Channel StatusReport with the messenger's
// crypto processing time (SecureChannelMessenger.ts:160-172).
func (c *CASEServer) sendStatus(ctx context.Context, x *exchange.Exchange, general mrp.GeneralStatusCode, code mrp.SecureChannelStatusCode) error {
	report := mrp.StatusReport{General: general, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(code)}
	return send(ctx, x, mrp.SCOpcodeStatusReport, report.Encode(), exchange.SendOptions{ExpectedProcessingTime: ExpectedCryptoProcessingTime})
}

// responderFabrics adapts a FabricResolver to sigma's resolvers and
// remembers the fabric the handshake landed on.
type responderFabrics struct {
	fabrics FabricResolver
	chosen  Fabric
	found   bool
}

// ResolveSigma1Destination implements sigma.IdentityResolver.
func (r *responderFabrics) ResolveSigma1Destination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, bool) {
	f, ok := r.fabrics.FabricForDestination(destinationID, initiatorRandom)
	if !ok || f.Identity == nil || f.Verifier == nil {
		return nil, nil, false
	}
	r.chosen, r.found = f, true
	return f.Identity, f.Verifier, true
}

// CommitResolution implements sigma.IdentityResolver: the server reads what
// was resolved only after the Sigma1 was accepted.
func (*responderFabrics) CommitResolution() {}

// ResolveFabricIndex implements sigma.FabricIndexResolver for the resume
// path: the record's fabric (CaseServer.ts:162 at effbe2151).
func (r *responderFabrics) ResolveFabricIndex(fabricIndex datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) {
	f, ok := r.fabrics.FabricByIndex(fabricIndex)
	if !ok || f.Identity == nil || f.Verifier == nil {
		return nil, nil, false
	}
	r.chosen, r.found = f, true
	return f.Identity, f.Verifier, true
}

// recordLookup serves sigma's resume probe the one record the Sigma1's
// resumption id named (CaseServer.ts:115-118 at effbe2151), to one resume at
// a time.
type recordLookup struct {
	rec *ResumptionRecord
	// find reads the record from the store again, nil when it is gone.
	find    func() (*ResumptionRecord, error)
	claimed bool
	server  *CASEServer
}

// ClaimResumptionID implements [sigma.ResumptionStore], as the
// device's responder does (owner decision 231): the id is held until its
// record was replaced or the resume ended without a session, so a second
// Sigma1 that presents it meanwhile takes the full handshake. The record is
// read again under the claim: a resume that ended since may have replaced
// it. matter.js claims nothing
// (BD-Matter-CASEServer-ResumptionRecordSingleUse).
func (l *recordLookup) ClaimResumptionID(id []byte) (release func(), ok bool) {
	c, key := l.server, string(id)
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	if c.resuming[key] {
		return nil, false
	}
	c.resuming[key] = true
	l.claimed = true
	return func() {
		c.seenMu.Lock()
		defer c.seenMu.Unlock()
		delete(c.resuming, key)
	}, true
}

// GetByID implements sigma.ResumptionStore.
func (l *recordLookup) GetByID(id []byte) (*sigma.ResumptionRecord, error) {
	if l.claimed {
		rec, err := l.find()
		if err != nil {
			return nil, err
		}
		l.rec = rec
	}
	if l.rec == nil {
		return nil, errors.New("handshake: no resumption record")
	}
	return &sigma.ResumptionRecord{
		SharedSecret: l.rec.SharedSecret,
		ResumptionID: id,
		FabricIndex:  l.rec.Peer.FabricIndex,
		PeerNodeID:   l.rec.Peer.NodeID,
		PeerCATs:     l.rec.CaseAuthenticatedTags,
	}, nil
}

// handleSigma1 is CaseServer.#handleSigma1 (CaseServer.ts:104-148 at db91886c).
func (c *CASEServer) handleSigma1(ctx context.Context, x *exchange.Exchange, first *exchange.Message) error {
	// readSigma1 (CaseMessenger.ts:22-25): a malformed Sigma1 is data the
	// peer sent (SecureChannelMessenger.ts:117-139).
	sigma1, err := sigma.UnmarshalSigma1(first.Payload)
	if err != nil {
		return fmt.Errorf("%w: malformed Sigma1: %w", ErrUnexpectedData, err)
	}
	// Both or neither of resumptionId and initiatorResumeMic (:108-111).
	if (len(sigma1.ResumptionID) == 0) != (len(sigma1.InitiatorResumeMIC) == 0) {
		return fmt.Errorf("%w: Sigma1 must carry both resumptionId and initiatorResumeMic or neither", ErrUnexpectedData)
	}
	// A Sigma1 that started a handshake before, or is being checked, is
	// answered with nothing, before any work for it (review II,
	// R2-P3-ctl-lan-02).
	if !c.claim(sigma1.InitiatorRandom) {
		return errRepeatedSigma1
	}
	started := false
	defer func() {
		if !started {
			c.release(sigma1.InitiatorRandom)
		}
	}()
	// The record the resumption id names, if any (:113-116).
	find := func() (*ResumptionRecord, error) {
		return lookupResumption(ctx, c.log, "matter.controller.case_server.resumption_lookup_failed", func() (ResumptionRecord, bool, error) {
			if len(sigma1.ResumptionID) == 0 || c.cfg.Resumption == nil {
				return ResumptionRecord{}, false, nil
			}
			return c.cfg.Resumption.FindByResumptionID(ctx, sigma1.ResumptionID)
		})
	}
	record, err := find()
	if err != nil {
		return err
	}
	// The responder session id is taken before Sigma2 (or Sigma2_Resume)
	// announces it (:173, :266).
	sessionID, err := reserveID(ctx, c.mgr)
	if err != nil {
		return err
	}
	defer sessionID.release()
	fabrics := &responderFabrics{fabrics: c.cfg.Fabrics}
	responder := sigma.NewResponder(nil, nil, sessionID.id)
	responder.SetIdentityResolver(fabrics)
	local := c.mgr.LocalParameters()
	// The responder's session parameters ride in Sigma2 and Sigma2_Resume
	// (:195-200, :272).
	responder.SetSessionParameters(&local)
	lookup := &recordLookup{rec: record, find: find, server: c}
	if record != nil {
		responder.SetResumptionStore(lookup)
	}
	// Resume first; a MIC that does not decrypt falls back to the full
	// handshake (:127-135, :163-172) — secure/sigma's
	// ProcessSigma1 does both. The third outcome of :137-147
	// cannot arise: with both fields present and a record, the resume
	// either succeeds or clears them for the full handshake.
	result, err := responder.ProcessSigma1(first.Payload)
	if err != nil {
		return err
	}
	// The Sigma1 addressed one of our fabrics (or a record of ours): its
	// handshake starts.
	started = true
	c.remember(sigma1.InitiatorRandom)
	// From here on the initiator's parameters time the unsecured session; the
	// report for a refused Sigma1 keeps the default intervals. Mirrors
	// matter.js packages/protocol/src/session/case/CaseServer.ts:
	// #adoptPeerTimingParameters (:145-155 at effbe2151), called once the
	// resume MIC verified (:181) or the destination id named a fabric (:247).
	if sigma1.InitiatorSessionParams != nil {
		x.Session().SetTimingParameters(*sigma1.InitiatorSessionParams)
	}
	if result.IsResume() {
		return c.resume(ctx, x, fabrics, lookup.rec, sigma1, result, sessionID)
	}
	return c.full(ctx, x, responder, fabrics, sigma1, result, sessionID)
}

// resume is CaseServer.#resume after the MIC check (CaseServer.ts:157-229
// at effbe2151): the session from the record, registered establishing
// (:183-199); Sigma2_Resume with a fresh resumption id, our session id and
// parameters (:202-211); the initiator's Success awaited and the session's
// establishment completed then (:213-215) — a session closed during the
// handshake is refused with errClosedBeforeEstablished (:377-386); any
// failure in between closes the session without a CloseSession and ends
// the handshake (:216-220); the record's id replaced and the record saved
// after (:223-226).
//
// The session is registered before Sigma2_Resume goes out and, while it
// establishes, processes what the initiator sends on it
// (NodeSession.ts:223-225 at effbe2151): the initiator holds the session once
// Sigma2_Resume reached it and sends on it at once, its Success first and
// then its first request, which this manager reads on another goroutine
// while this one still returns from the send
// (BD-Matter-CASEServer-ResumedSessionBeforeSigma2Resume).
//
// The claim of the presented id ([recordLookup.ClaimResumptionID]) ends here:
// with the record replaced, or with no session made of it. It stays when
// the record could not be replaced, as the id would resume again.
func (c *CASEServer) resume(ctx context.Context, x *exchange.Exchange, fabrics *responderFabrics, record *ResumptionRecord, sigma1 sigma.Sigma1, result sigma.Sigma1ProcessResult, sessionID *reservedID) error {
	held := false // the record could not be replaced
	defer func() {
		if !held {
			result.Claim.Release()
		}
	}()
	if !fabrics.found {
		return fmt.Errorf("%w: resumption record of an unknown fabric", ErrUnexpectedData)
	}
	fabric := fabrics.chosen
	keys := result.ResumeKeys
	s, err := sessionID.registered(c.newEstablishingSession(exchange.SecureSessionConfig{
		ID:    result.Established.SessionID,
		Route: x.Session().Route(),
		Channel: channel.Config{
			EncryptKey:    keys.R2IKey[:],
			DecryptKey:    keys.I2RKey[:],
			LocalNodeID:   fabric.Identity.NodeID,
			PeerNodeID:    record.Peer.NodeID,
			PeerCATs:      result.Established.PeerCATs,
			PeerSessionID: sigma1.InitiatorSessionID,
		},
		PeerParameters:        exchange.PeerParameters(sigma1.InitiatorSessionParams),
		ReportedParameters:    sigma1.InitiatorSessionParams,
		CaseAuthenticatedTags: record.CaseAuthenticatedTags,
		AttestationChallenge:  keys.AttestationChallenge[:],
		Resumed:               true,
		AuthMode:              datatype.AuthModeCASE,
		FabricIndex:           fabric.Identity.FabricIndex,
		Responder:             true,
	}))
	if err != nil {
		return err
	}
	if err := c.sendAnswer(ctx, x, sigma1.InitiatorRandom, mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2Resume, Payload: sigma.MarshalSigma2Resume(*result.Sigma2Resume)}); err != nil {
		s.Close()
		return err
	}
	if _, err := nextMessage(ctx, x, mrp.SCOpcodeStatusReport, ExpectedCryptoProcessingTime); err != nil {
		s.Close()
		return err
	}
	// Handed over inside the establishment (F-b25ed960-44).
	if err := c.completeEstablishmentOf(s, fabric); err != nil {
		s.Close()
		return err
	}
	rec := *record
	rec.ResumptionID = append([]byte(nil), result.Sigma2Resume.ResumptionID...)
	held = !c.established(ctx, s, fabric, rec)
	return nil
}

// full is CaseServer.#generateSigma2 (CaseServer.ts:231-370 at effbe2151)
// around secure/sigma's crypto: Sigma2 sent, Sigma3 read and verified (a
// fabric id mismatch is UnexpectedData, :313-315, an InvalidParam), the
// session registered establishing (:319-337), Success sent with the
// session established — and handed over ([CASEServerConfig.OnSession]) —
// at its first transmission (:339-341, the send's
// exchange.SendOptions.OnTransmitted), the record built (:357-364) and
// saved (:367). A Success whose first
// transmission fails — or that went out while the session was already
// closing — closes the session and ends the handshake (:343-346); one that
// went out and then fails (no acknowledgement) keeps the established
// session and the handshake completes, since the initiator may use the
// session from that moment (:347-352). A session closed before its
// establishment completed is refused with errClosedBeforeEstablished
// (:354, :377-386) and not closed again: it is closing already.
func (c *CASEServer) full(ctx context.Context, x *exchange.Exchange, responder *sigma.Responder, fabrics *responderFabrics, sigma1 sigma.Sigma1, result sigma.Sigma1ProcessResult, sessionID *reservedID) error {
	fabric := fabrics.chosen
	if err := c.sendAnswer(ctx, x, sigma1.InitiatorRandom, mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2, Payload: result.Sigma2.Marshal()}); err != nil {
		return err
	}
	msg, err := nextMessage(ctx, x, mrp.SCOpcodeSigma3, ExpectedCryptoProcessingTime)
	if err != nil {
		return err
	}
	// The responder is this exchange's own and has read no Sigma3 yet, so
	// the step either finishes the handshake or fails it:
	// sigma.ErrSigma3Retransmitted, the answer to a second Sigma3, cannot
	// arise here and would end the handshake as any error does.
	est, err := responder.ProcessSigma3(msg.Payload)
	if err != nil {
		return err
	}
	keys := est.Keys
	peerNodeID := est.PeerNodeID
	cats := est.PeerCATs
	s, err := sessionID.registered(c.newEstablishingSession(exchange.SecureSessionConfig{
		ID:    est.SessionID,
		Route: x.Session().Route(),
		Channel: channel.Config{
			EncryptKey:    keys.R2IKey[:],
			DecryptKey:    keys.I2RKey[:],
			LocalNodeID:   fabric.Identity.NodeID,
			PeerNodeID:    peerNodeID,
			PeerCATs:      cats,
			PeerSessionID: est.PeerSessionID,
		},
		PeerParameters:        exchange.PeerParameters(sigma1.InitiatorSessionParams),
		ReportedParameters:    sigma1.InitiatorSessionParams,
		CaseAuthenticatedTags: cats,
		AttestationChallenge:  keys.AttestationChallenge[:],
		AuthMode:              datatype.AuthModeCASE,
		FabricIndex:           fabric.Identity.FabricIndex,
		Responder:             true,
	}))
	if err != nil {
		return err
	}
	established := false
	report := mrp.StatusReport{General: mrp.GeneralStatusSuccess, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(mrp.SecureChannelStatusSuccess)}
	if err := x.Send(ctx, uint8(mrp.SCOpcodeStatusReport), report.Encode(), exchange.SendOptions{
		ExpectedProcessingTime: ExpectedCryptoProcessingTime,
		OnTransmitted: func() {
			established = completeSecureSessionEstablishment(s, func() { c.handOver(s, fabric) })
		},
	}); err != nil {
		if !established {
			s.Close()
			return err
		}
		c.log.DebugContext(ctx, "matter.controller.case_server.success_failed_after_transmission",
			slog.Int("session_id", int(s.ID())), slog.Any("err", err))
	}
	if err := c.completeEstablishmentOf(s, fabric); err != nil {
		return err
	}
	c.established(ctx, s, fabric, ResumptionRecord{
		Peer:                  exchange.PeerAddress{FabricIndex: fabric.Identity.FabricIndex, NodeID: peerNodeID},
		SharedSecret:          est.SharedSecret,
		ResumptionID:          est.ResumptionID,
		SessionParameters:     s.Parameters(),
		CaseAuthenticatedTags: cats,
	})
	return nil
}

// errClosedBeforeEstablished is a responder session closed during its
// handshake — closed with its peer, its fabric's sessions or the manager —
// which therefore never becomes established: matter.js's SessionClosedError
// of completeEstablishmentOf (CaseServer.ts:377-386 at effbe2151). The
// handshake ends without handing the session over or saving a record, and
// Serve answers it with InvalidParam unless the exchange counts as closed
// or a message is unacknowledged (:84-96).
var errClosedBeforeEstablished = fmt.Errorf("%w before its establishment completed", exchange.ErrSessionClosed)

// newEstablishingSession registers the responder session establishing
// (CaseServer.ts:186-199, :324-337 at effbe2151, establishing: true).
func (c *CASEServer) newEstablishingSession(cfg exchange.SecureSessionConfig) (*exchange.Session, error) {
	return newEstablishingSecureSession(c.mgr, cfg)
}

// completeEstablishmentOf ends the establishment of s, refusing a session
// that closed during its handshake, and hands s over in the call that
// establishes it ([CASEServer.handOver]) — before the per-peer cap's
// eviction the establishment sets off, so the peer holds every established
// session (F-b25ed960-44); a session established already was handed over
// then. Mirrors matter.js CaseServer.ts:377-386 at effbe2151
// (completeEstablishmentOf).
func (c *CASEServer) completeEstablishmentOf(s *exchange.Session, fabric Fabric) error {
	if !completeSecureSessionEstablishment(s, func() { c.handOver(s, fabric) }) {
		return fmt.Errorf("handshake: session %d: %w", s.ID(), errClosedBeforeEstablished)
	}
	return nil
}

// handOver hands the established session to [CASEServerConfig.OnSession]:
// matter.js's established event, which adds the session to
// SessionManager.sessions (SessionManager.ts:1274-1280 at effbe2151) where
// the peer set adopts it (PeerSet.ts:104-110).
func (c *CASEServer) handOver(s *exchange.Session, fabric Fabric) {
	if c.cfg.OnSession != nil {
		c.cfg.OnSession(s, fabric.Identity.FabricIndex)
	}
}

// established logs the session and saves its record — the save of
// CaseServer.ts:226 and :367 at effbe2151, a failure only logged as the CASE
// client logs it (CaseClient.ts:369-381). The session was handed over
// already ([CASEServer.handOver]). It reports whether the record was saved.
func (c *CASEServer) established(ctx context.Context, s *exchange.Session, fabric Fabric, rec ResumptionRecord) (saved bool) {
	c.log.InfoContext(ctx, "matter.controller.case_server.session",
		slog.Int("session_id", int(s.ID())), slog.Bool("resumed", s.Resumed()),
		slog.Int("fabric_index", int(fabric.Identity.FabricIndex)), slog.Uint64("node_id", uint64(s.PeerNodeID())))
	if c.cfg.Resumption == nil {
		return false
	}
	// Saved in the responder's role, also when resumed from a record
	// the client saved (R2-P7-sec-01).
	rec.Initiator = false
	// Without ctx's cancellation, as the CASE client saves (WB-7b).
	if err := c.cfg.Resumption.SaveResumptionRecord(context.WithoutCancel(ctx), rec); err != nil {
		c.log.WarnContext(ctx, "matter.controller.case_server.resumption_save_failed", slog.Any("err", err))
		return false
	}
	return true
}
