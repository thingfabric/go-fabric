// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/session/case/CaseClient.ts (matter.js) — the protocol fixes its steps.

package handshake

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// Fabric is our side of a fabric for CASE: the operational identity (NOC,
// ICAC, key, node id, fabric id, fabric index and the operational IPK,
// Identity.IPK), the fabric's root public key — an input of the
// destination id — and the verifier of the peer's NOC chain.
type Fabric struct {
	// Identity is our operational identity on the fabric.
	Identity *sigma.Identity
	// RootPublicKey is the 65-byte uncompressed root public key.
	RootPublicKey []byte
	// Verifier checks the peer's NOC chain against the root.
	Verifier *mattercert.Verifier
}

// CASEOptions configures [CASE]. matter.js has the same options in
// packages/protocol/src/session/case/CaseClient.ts:396-417 at 2fc8945be, with
// a validator of the session parameters beside them; here the connection
// process judges the parameters of the finished session.
type CASEOptions struct {
	// PeerParameters is what is known of the peer's session parameters
	// before the handshake (its operational DNS-SD record), nil for
	// nothing.
	PeerParameters *sessionparams.Parameters
	// Resumption holds the resumption records; nil neither offers nor
	// saves one.
	Resumption ResumptionStore
	// ExpectedProcessingTime is what the peer may take for each step beside
	// the messages' way; 0 is [ExpectedCryptoProcessingTime].
	ExpectedProcessingTime time.Duration
	// MaxInitialRetransmissions, MaxInitialRetransmissionTime and
	// InitialRetransmissionTime apply to Sigma1 only, as exchange.SendOptions
	// MaxRetransmissions, MaxRetransmissionTime and
	// InitialRetransmissionTime: the peer may be away, while the later
	// messages answer one that is there.
	MaxInitialRetransmissions    int
	MaxInitialRetransmissionTime time.Duration
	InitialRetransmissionTime    time.Duration
	// InitialRetransmissionTimeLimit and InitialBackoffOffset apply to Sigma1
	// only, as exchange.SendOptions RetransmissionTimeLimit and
	// BackoffOffset: a connection's schedule ends an identical Sigma1 after a
	// time and continues the backoff with a fresh one. A fresh Sigma1 is a
	// new handshake attempt, not a new Sigma message.
	InitialRetransmissionTimeLimit time.Duration
	InitialBackoffOffset           int
	// Exchange configures the exchange the handshake runs on: its
	// [exchange.Options.OnSend] and [exchange.Options.OnReceive] notifiers
	// are how a connection process watches the Sigma messages.
	Exchange exchange.Options
	// OnExchange, when set, is called with the exchange once it is open,
	// before Sigma1 goes out: a connection process's kick reads its
	// retransmission count.
	OnExchange func(x *exchange.Exchange)
	// Logger receives the warnings and debug diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// CASE establishes a CASE session with node peerNodeID of fabric on r,
// on a fresh exchange over a new unsecured session of mgr, and returns
// the secure session, registered with mgr, and whether it was resumed.
//
// Sigma1 offers resumption when the store has a record of the peer, and the
// peer's answer decides: it resumes (caseClient.resume) or goes on with the
// full handshake (caseClient.full). Either way the session is there before its resumption record is saved, and a record that cannot
// be saved is logged, not an error: the session works without it.
//
// A failure is reported to the peer as InvalidParam where it can still
// learn of it ([reportsFailureToPeer]). A cancelled ctx reports nothing.
// The report, and the Success of a resumption, wait at most five minutes for
// their acknowledgement, whatever ctx says.
//
// The steps, their order and what is reported are matter.js's
// (packages/protocol/src/session/case/CaseClient.ts:54-385 at 2fc8945be);
// the cryptography is secure/sigma's initiator.
//
// With a tracer on mgr the handshake is a matter.case span, failed when
// no session results.
func CASE(ctx context.Context, mgr *exchange.Manager, r route.Route, fabric Fabric, peerNodeID datatype.NodeID, opts CASEOptions) (s *exchange.Session, resumed bool, err error) {
	ctx, sp := managerTracer(mgr).Start(ctx, contract.SpanCASE, contract.SpanClient)
	defer func() {
		if sp.Recording() {
			sp.SetAttributes(slog.Uint64(contract.TraceNodeID, uint64(peerNodeID)))
			if fabric.Identity != nil {
				sp.SetAttributes(slog.Int(contract.TraceFabricIndex, int(fabric.Identity.FabricIndex)))
			}
			if s != nil {
				sp.SetAttributes(slog.Bool(contract.TraceResumed, resumed))
			}
		}
		endHandshake(sp, s, err)
	}()
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	if fabric.Identity == nil || fabric.Verifier == nil {
		return nil, false, errors.New("handshake: CASE needs an identity and a verifier")
	}
	us, err := mgr.NewUnsecuredSession(r, opts.PeerParameters)
	if err != nil {
		return nil, false, err
	}
	defer us.Close()
	x, err := mgr.Initiate(us, mrp.SecureChannelProtocolID, opts.Exchange)
	if err != nil {
		return nil, false, err
	}
	if opts.OnExchange != nil {
		opts.OnExchange(x)
	}
	c := &caseClient{mgr: mgr, us: us, x: x, fabric: fabric, peer: uint64(peerNodeID), opts: opts, log: log}
	s, rec, resumed, err := c.pair(ctx)
	if err != nil {
		if ctx.Err() == nil && reportsFailureToPeer(x, err) {
			if serr := sendCommittedStatus(ctx, mgr, x, mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam); serr != nil {
				log.DebugContext(ctx, "matter.controller.case.invalid_param_failed", slog.Any("err", serr))
			}
		}
		x.Close()
		return nil, false, err
	}
	x.Close()
	if opts.Resumption != nil {
		// Saved in the client's role, also when resumed from a record the
		// responder saved.
		rec.Initiator = true
		// On ctx's values without its cancellation: a cancel between the
		// handshake's end and the save would leave the peer's older record
		// resumable.
		if err := opts.Resumption.SaveResumptionRecord(context.WithoutCancel(ctx), rec); err != nil {
			log.WarnContext(ctx, "matter.controller.case.resumption_save_failed", slog.Any("err", err))
		}
	}
	return s, resumed, nil
}

// caseClient is one CASE handshake.
type caseClient struct {
	mgr    *exchange.Manager
	us     *exchange.Session
	x      *exchange.Exchange
	fabric Fabric
	peer   uint64
	opts   CASEOptions
	log    *slog.Logger
}

func (c *caseClient) ept() time.Duration {
	if c.opts.ExpectedProcessingTime > 0 {
		return c.opts.ExpectedProcessingTime
	}
	return ExpectedCryptoProcessingTime
}

// pair is #doPair up to the record save.
func (c *caseClient) pair(ctx context.Context) (*exchange.Session, ResumptionRecord, bool, error) {
	sessionID, err := reserveID(ctx, c.mgr)
	if err != nil {
		return nil, ResumptionRecord{}, false, err
	}
	defer sessionID.release()
	address := exchange.PeerAddress{FabricIndex: c.fabric.Identity.FabricIndex, NodeID: datatype.NodeID(c.peer)}
	record, err := lookupResumption(ctx, c.log, "matter.controller.case.resumption_lookup_failed", func() (ResumptionRecord, bool, error) {
		if c.opts.Resumption == nil {
			return ResumptionRecord{}, false, nil
		}
		return c.opts.Resumption.FindResumptionRecord(ctx, address)
	})
	if err != nil {
		return nil, ResumptionRecord{}, false, err
	}
	local := c.mgr.LocalParameters()
	cfg := sigma.InitiatorConfig{
		Identity:      c.fabric.Identity,
		Verifier:      c.fabric.Verifier,
		SessionID:     sessionID.id,
		PeerNodeID:    datatype.NodeID(c.peer),
		RootPublicKey: c.fabric.RootPublicKey,
		SessionParams: &local,
	}
	if record != nil {
		cfg.Resumption = &sigma.ResumptionRecord{
			SharedSecret: record.SharedSecret,
			ResumptionID: record.ResumptionID,
			FabricIndex:  record.Peer.FabricIndex,
			PeerNodeID:   record.Peer.NodeID,
			PeerCATs:     record.CaseAuthenticatedTags,
		}
	}
	init, err := sigma.NewPeerInitiator(cfg)
	if err != nil {
		return nil, ResumptionRecord{}, false, err
	}
	sigma1, err := init.GenerateSigma1()
	if err != nil {
		return nil, ResumptionRecord{}, false, err
	}
	if err := send(ctx, c.x, mrp.SCOpcodeSigma1, sigma1, exchange.SendOptions{
		ExpectedProcessingTime:    c.ept(),
		MaxRetransmissions:        c.opts.MaxInitialRetransmissions,
		MaxRetransmissionTime:     c.opts.MaxInitialRetransmissionTime,
		InitialRetransmissionTime: c.opts.InitialRetransmissionTime,
		RetransmissionTimeLimit:   c.opts.InitialRetransmissionTimeLimit,
		BackoffOffset:             c.opts.InitialBackoffOffset,
	}); err != nil {
		return nil, ResumptionRecord{}, false, err
	}
	msg, err := c.x.Next(ctx, exchange.ReceiveOptions{ExpectedProcessingTime: c.ept()})
	if err != nil {
		return nil, ResumptionRecord{}, false, err
	}
	if err := checkStatus(msg); err != nil {
		return nil, ResumptionRecord{}, false, err
	}
	switch op := mrp.SCOpcode(msg.Opcode); op {
	case mrp.SCOpcodeSigma2Resume:
		s, rec, err := c.resume(ctx, init, record, sessionID, msg.Payload)
		return s, rec, true, err
	case mrp.SCOpcodeSigma2:
		s, rec, err := c.full(ctx, init, sessionID, msg.Payload)
		return s, rec, false, err
	default:
		// CaseMessenger.ts:46-59 (readSigma2).
		return nil, ResumptionRecord{}, false, fmt.Errorf("%w: message type 0x%02X while expecting Sigma2 or Sigma2Resume", ErrUnexpectedData, op)
	}
}

// resume takes the peer's Sigma2Resume: without a record of ours nothing was
// offered, and the answer is an error. The new session's salt comes from the
// resumption id that was offered; the record takes the one the peer sent for
// the next time (packages/protocol/src/session/case/CaseClient.ts:169-234 at
// 2fc8945be).
func (c *caseClient) resume(ctx context.Context, init *sigma.Initiator, record *ResumptionRecord, sessionID *reservedID, raw []byte) (*exchange.Session, ResumptionRecord, error) {
	if record == nil {
		return nil, ResumptionRecord{}, sigma.ErrUnexpectedSigma2Resume
	}
	if err := init.ProcessSigma2Resume(raw); err != nil {
		return nil, ResumptionRecord{}, err
	}
	res, _ := init.Result()
	// What the peer says now replaces what the record holds, and that what
	// the unsecured session assumed.
	recordParams := record.SessionParameters
	params := exchange.PeerParameters(ptr(exchange.Overlay(exchange.Overlay(c.us.Parameters(), &recordParams), res.PeerSessionParams)))
	cats := record.CaseAuthenticatedTags
	s, err := sessionID.registered(c.mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID:    sessionID.id,
		Route: c.us.Route(),
		Channel: channel.Config{
			EncryptKey:    res.Keys.I2RKey[:],
			DecryptKey:    res.Keys.R2IKey[:],
			LocalNodeID:   c.fabric.Identity.NodeID,
			PeerNodeID:    datatype.NodeID(c.peer),
			PeerCATs:      res.PeerCATs,
			PeerSessionID: res.PeerSessionID,
		},
		PeerParameters:        params,
		ReportedParameters:    res.PeerSessionParams,
		CaseAuthenticatedTags: cats,
		AttestationChallenge:  res.Keys.AttestationChallenge[:],
		Resumed:               true,
		AuthMode:              datatype.AuthModeCASE,
		FabricIndex:           c.fabric.Identity.FabricIndex,
	}))
	if err != nil {
		return nil, ResumptionRecord{}, err
	}
	rec := *record
	rec.ResumptionID = res.ResumptionID
	rec.SessionParameters = s.Parameters()
	// The session is registered before Success goes out, and stays when the
	// send fails: the peer may have got it all the same.
	if err := sendCommittedStatus(ctx, c.mgr, c.x, mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess); err != nil {
		c.log.InfoContext(ctx, "matter.controller.case.resume_success_failed", slog.Any("err", err))
	}
	return s, rec, nil
}

// full takes the peer's Sigma2, answers with Sigma3 and waits for the peer's
// Success (packages/protocol/src/session/case/CaseClient.ts:235-370 at
// 2fc8945be). secure/sigma holds the peer's certificate to the node, the
// fabric and the root.
func (c *caseClient) full(ctx context.Context, init *sigma.Initiator, sessionID *reservedID, raw []byte) (*exchange.Session, ResumptionRecord, error) {
	sigma2, err := sigma.UnmarshalSigma2(raw)
	if err != nil {
		return nil, ResumptionRecord{}, fmt.Errorf("%w: malformed Sigma2: %w", ErrUnexpectedData, err)
	}
	if sigma2.SessionParams != nil {
		c.us.SetTimingParameters(*sigma2.SessionParams)
	}
	params := exchange.PeerParameters(ptr(exchange.Overlay(c.us.Parameters(), sigma2.SessionParams)))
	sigma3, err := init.ProcessSigma2Bytes(raw)
	if err != nil {
		return nil, ResumptionRecord{}, err
	}
	// The keys are final once Sigma2 is processed
	// (secure/sigma/initiator.go processSigma2 ends in the finished state).
	res, _ := init.Result()
	c.warnNonCanonicalSerial(ctx, res.PeerNOC)
	// The session's CATs are those of the peer's NOC: the subject its
	// requests over this session have in the ACL.
	cats := res.PeerCATs
	// The session is registered before Sigma3 goes out, establishing: a
	// responder can send on its session as soon as its Success is out
	// (matter.js registers it before the Success goes out,
	// packages/protocol/src/session/case/CaseServer.ts:324-341 at 2fc8945be;
	// connectedhomeip activates right after,
	// src/protocols/secure_channel/CASESession.cpp:2260-2274 at 043d5633), and
	// this manager reads that message on its listener goroutine while this one
	// still waits for the Success — registered after the Success, as matter.js
	// does (CaseClient.ts:336-369 at 2fc8945be), the message met no session and
	// was dropped, for good over TCP. Until the Success activates it the
	// session delivers nothing it receives (it holds it) and is not listed
	// among the peer's sessions; a Sigma3 that cannot be sent, a failure
	// StatusReport and a Success that does not arrive close it, and the caller
	// never sees it. connectedhomeip activates on the Success too
	// (CASESession.cpp:2449-2473 → PairingSession.cpp:42-66 at 043d5633) and
	// drops what arrives before (SessionManager.cpp:1025-1030).
	// BD-Matter-CASEClient-SessionBeforeSigma3.
	s, err := sessionID.registered(newEstablishingSecureSession(c.mgr, exchange.SecureSessionConfig{
		ID:    sessionID.id,
		Route: c.us.Route(),
		Channel: channel.Config{
			EncryptKey:    res.Keys.I2RKey[:],
			DecryptKey:    res.Keys.R2IKey[:],
			LocalNodeID:   c.fabric.Identity.NodeID,
			PeerNodeID:    datatype.NodeID(c.peer),
			PeerCATs:      res.PeerCATs,
			PeerSessionID: res.PeerSessionID,
		},
		PeerParameters:        params,
		ReportedParameters:    sigma2.SessionParams,
		CaseAuthenticatedTags: cats,
		AttestationChallenge:  res.Keys.AttestationChallenge[:],
		AuthMode:              datatype.AuthModeCASE,
		FabricIndex:           c.fabric.Identity.FabricIndex,
	}))
	if err != nil {
		return nil, ResumptionRecord{}, err
	}
	if err := send(ctx, c.x, mrp.SCOpcodeSigma3, sigma3, exchange.SendOptions{ExpectedProcessingTime: c.ept()}); err != nil {
		s.Close()
		return nil, ResumptionRecord{}, err
	}
	if _, err := nextMessage(ctx, c.x, mrp.SCOpcodeStatusReport, c.ept()); err != nil {
		s.Close()
		return nil, ResumptionRecord{}, err
	}
	activateSecureSession(s)
	return s, ResumptionRecord{
		Peer:                  exchange.PeerAddress{FabricIndex: c.fabric.Identity.FabricIndex, NodeID: datatype.NodeID(c.peer)},
		SharedSecret:          res.SharedSecret,
		ResumptionID:          res.ResumptionID,
		SessionParameters:     s.Parameters(),
		CaseAuthenticatedTags: cats,
	}, nil
}

func ptr[T any](v T) *T { return &v }

// warnNonCanonicalSerial warns when the peer's NOC — verified under our
// fabric's root — has a serial that is not canonical DER
// (mattercert.SerialNumberIsCanonical): a NOC issued by go-fabric's CA
// before v0.34.0 with a certificate id of 128–255, … (issue 693). The
// peer accepts it, and so does this module, but a CHIP-SDK node of the
// same fabric rejects it. The NOC is not replaced here: updating a node's
// NOC arms its fail-safe, so the host decides when
// (commissioner.Commissioner.UpdateOperationalCertificate). The warning is
// given once per node id and serial per process ([peerSerialWarnings]);
// repeats are logged at Debug.
// BD-Matter-CertSerialIsDERIntegerContent.
func (c *caseClient) warnNonCanonicalSerial(ctx context.Context, noc []byte) {
	if len(noc) == 0 {
		return
	}
	cert, err := mattercert.Decode(noc)
	if err != nil || mattercert.SerialNumberIsCanonical(cert.SerialNumber) {
		return
	}
	serial := hex.EncodeToString(cert.SerialNumber)
	level := slog.LevelDebug
	if peerSerialWarnings.first(datatype.NodeID(c.peer), serial) {
		level = slog.LevelWarn
	}
	c.log.Log(ctx, level, "matter.controller.case.peer_noc_serial_not_canonical",
		slog.Uint64("node_id", c.peer),
		slog.String("serial", serial),
		slog.String("action", "re-issue the node's NOC (UpdateOperationalCertificate); CHIP-SDK nodes reject this one"))
}

// peerSerialWarnings holds, for the process, the (node id, serial) pairs
// [caseClient.warnNonCanonicalSerial] has warned about. [CASE] owns every
// caseClient for the length of one handshake, so the state outlives them
// here. It grows by one entry per node whose NOC has a non-canonical
// serial.
var peerSerialWarnings = &serialWarnings{seen: map[serialWarningKey]struct{}{}}

type serialWarningKey struct {
	node   datatype.NodeID
	serial string
}

type serialWarnings struct {
	mu   sync.Mutex
	seen map[serialWarningKey]struct{}
}

// first reports whether (node, serial) is seen for the first time, and
// records it.
func (w *serialWarnings) first(node datatype.NodeID, serial string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := serialWarningKey{node, serial}
	if _, ok := w.seen[k]; ok {
		return false
	}
	w.seen[k] = struct{}{}
	return true
}
