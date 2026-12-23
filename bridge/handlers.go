// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/im"

	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors specific to the production handler adapters.
var (
	// ErrPBKDFParamsMissing refuses a PBKDFParamRequest on an adapter whose
	// [PaseConfig] has no iterations or no salt.
	ErrPBKDFParamsMissing = errors.New("bridge: PBKDF params not configured")

	// ErrUnsupportedPasscodeID is returned by
	// [PaseAdapter.ProcessPBKDFParamRequest] when the commissioner's
	// PBKDFParamRequest carries a non-zero PasscodeId. The default (and
	// only) commissioning passcode lives at PasscodeId 0
	// (DEFAULT_PASSCODE_ID per Matter §4.14.1.2); a non-zero id addresses
	// a multi-passcode onboarding slot the bridge does not implement.
	// Mirrors matter.js PaseServer.ts:151-153 at effbe2151
	// (throw UnexpectedDataError when passcodeId !== DEFAULT_PASSCODE_ID).
	ErrUnsupportedPasscodeID = errors.New("bridge: unsupported PASE passcode id")
)

// PaseAdapter runs the device's side of one PASE pairing at a time: the
// PBKDFParamRequest, the Pake1 and the Pake3, each taken once and in this
// order, on [spake2.Verifier]. The session's shared secret goes to the host
// through [PaseConfig.OnEstablished]. A [PerExchangePaseProvider] gives every
// pairing an adapter of its own.
type PaseAdapter struct {
	cfg PaseConfig

	// mu guards the fields below and is held across the key exchange.
	mu sync.Mutex
	// stage is the message the pairing takes next.
	stage paseStage
	// verifier is the pairing's, from its Pake1 on.
	verifier *spake2.Verifier
	// request and response are the pairing's PBKDFParamRequest and
	// PBKDFParamResponse as they went over the wire: the key exchange is
	// bound to them ([PaseAdapter.paseContextLocked]).
	request, response []byte
	// peerSessionID is the commissioner's local session id: every message
	// to it over the session carries it.
	peerSessionID datatype.SessionID
	// peerParams are the SessionParameters the commissioner stated, nil for
	// none (matter.js PaseServer.ts:160-163, :201 at effbe2151).
	peerParams *sessionparams.Parameters
	// staked is set while the id of [PaseConfig.SessionID] is the pairing's: a
	// session takes it, or it goes back to the host.
	staked bool
	// spent: the last pairing it took is over ([PaseAdapter.isSpent]).
	spent bool
}

// PaseConfig is what a [PaseAdapter] pairs with, fixed at [NewPaseAdapter].
type PaseConfig struct {
	// Verifier makes the verifier of one pairing, bound to context, the 32
	// bytes both sides derive from the pairing's first two messages (Matter
	// §4.14.1.2). It returns a fresh one each time; the adapter closes it
	// when the pairing ends ([spake2.Verifier.Close]).
	Verifier func(context []byte) *spake2.Verifier
	// Iterations and Salt are the PBKDF parameters the PBKDFParamResponse
	// states, those the verifier was derived with. Without them every
	// PBKDFParamRequest is refused ([ErrPBKDFParamsMissing]).
	Iterations uint32
	Salt       []byte
	// SessionID is the id staked for the session, which the
	// PBKDFParamResponse announces.
	SessionID datatype.SessionID
	// SessionParameters are the node's own, which every PBKDFParamResponse
	// states. Nil states [DefaultSessionParameters], an empty value none
	// (matter.js PaseServer.ts:158, :165-171 at effbe2151).
	SessionParameters *sessionparams.Parameters
	// OnEstablished installs the session of a confirmed Pake3; nil installs
	// none.
	OnEstablished PaseSessionEstablished
	// OnUnfinished is called once with SessionID when the adapter's provider
	// lets it go without a session — the pairing's minute ran out, Forget,
	// Reset — so the host gives the staked id back (operational
	// Manager.ReleaseStake). matter.js reserves no id ahead of the session
	// (packages/protocol/src/session/SessionManager.ts:627-644 at effbe2151).
	OnUnfinished func(sessionID datatype.SessionID)

	// Rand is where a pairing's ResponderRandom comes from, nil for
	// crypto/rand.
	Rand io.Reader
}

// paseStage is the message a PASE pairing takes next. A pairing takes each
// message once and in order: matter.js reads them one after the other, each
// read naming the one type it takes
// (packages/protocol/src/session/pase/PaseServer.ts:150, :179, :185 at
// effbe2151), and connectedhomeip compares each with mNextExpectedMsg
// (src/protocols/secure_channel/PASESession.cpp:929-931 at 043d5633).
//
// The bridge keeps the order of a pairing it runs, for every handler
// ([scRouter.beginPaseStep]). The adapter keeps its own for a program that
// hands it messages without a bridge.
type paseStage uint8

const (
	// paseAwaitRequest: no pairing is in progress.
	paseAwaitRequest paseStage = iota
	// paseAwaitPake1: the PBKDFParamRequest was answered.
	paseAwaitPake1
	// paseAwaitPake3: the Pake1 was answered.
	paseAwaitPake3
	// paseBusy: a message is with its handler; the bridge's claim only.
	paseBusy
)

// errPaseStepOutOfOrder refuses a PASE message the pairing does not take
// next.
var errPaseStepOutOfOrder = errors.New("bridge: PASE message out of order")

// PaseEstablished is the session a confirmed Pake3 establishes.
type PaseEstablished struct {
	// SharedSecret is the 16-byte Ke the session's keys are derived from.
	// The slice is the callback's own; the adapter keeps no reference. One
	// that has derived the keys overwrites it.
	SharedSecret []byte
	// PeerSessionID is the commissioner's local session id, which every
	// message to it over the session carries.
	PeerSessionID datatype.SessionID
	// PeerParameters are the SessionParameters the commissioner stated in
	// its PBKDFParamRequest, nil for none. The callback's own.
	PeerParameters *sessionparams.Parameters
}

// PaseSessionEstablished installs the session est, under the id of
// [PaseConfig.SessionID]. An error means that none was installed; it fails
// the pairing.
type PaseSessionEstablished func(est PaseEstablished) error

// NewPaseAdapter returns an adapter that pairs with cfg.
func NewPaseAdapter(cfg PaseConfig) *PaseAdapter {
	cfg.Salt = bytes.Clone(cfg.Salt)
	if p := cfg.SessionParameters; p != nil {
		own := *p
		cfg.SessionParameters = &own
	} else {
		own := DefaultSessionParameters()
		cfg.SessionParameters = &own
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Reader
	}
	return &PaseAdapter{cfg: cfg, staked: true}
}

// dropped ends the adapter's handshake when its provider lets the adapter
// go ([PerExchangePaseProvider]: the pairing's minute ran out, Forget,
// Reset): a verifier still held is closed, as at every other end
// of a handshake ([PaseAdapter.endHandshakeLocked]), and the staked
// session id is returned ([PaseAdapter.releaseStakedID]).
func (a *PaseAdapter) dropped() {
	a.mu.Lock()
	a.endHandshakeLocked()
	a.mu.Unlock()
	a.releaseStakedID()
}

// isSpent reports that the last pairing the adapter took is over: its provider
// gives the next one under the same key an adapter of its own.
func (a *PaseAdapter) isSpent() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spent
}

// releaseStakedID calls [PaseConfig.OnUnfinished] with the
// announced session id, unless a session was established under it or the
// id was returned already.
func (a *PaseAdapter) releaseStakedID() {
	a.mu.Lock()
	release := a.staked
	a.staked = false
	a.mu.Unlock()
	if release && a.cfg.OnUnfinished != nil {
		a.cfg.OnUnfinished(a.cfg.SessionID)
	}
}

// PeerSessionParams returns the commissioner's SessionParameters from
// the most recent PBKDFParamRequest, or nil when it sent none. The PASE
// session opener stamps them onto the operational entry (matter.js
// PaseServer.ts:201 at effbe2151).
func (a *PaseAdapter) PeerSessionParams() *sessionparams.Parameters {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.peerParamsLocked()
}

// peerParamsLocked is a copy of what the commissioner stated. Caller holds
// a.mu.
func (a *PaseAdapter) peerParamsLocked() *sessionparams.Parameters {
	if a.peerParams == nil {
		return nil
	}
	own := *a.peerParams
	return &own
}

// ProcessPBKDFParamRequest begins a pairing: it answers the commissioner's
// PBKDFParamRequest with the PBKDFParamResponse and keeps both messages,
// which the key exchange is bound to ([PaseAdapter.ProcessPake1]). The
// response carries the PBKDF salt and iterations only when the request says
// that the commissioner has none.
//
// A pairing the adapter was still in ends with it. Under the bridge none is:
// a further PBKDFParamRequest of a pairing in progress ends that pairing
// before it reaches a handler ([Bridge.endRepeatedPairing]).
//
// A request the adapter refuses is an error, which the bridge answers with
// one failure report and counts as a failed attempt: a malformed one, one
// that names a PasscodeId other than 0 ([ErrUnsupportedPasscodeID]; matter.js
// packages/protocol/src/session/pase/PaseServer.ts:151-153 at effbe2151), and
// any request while the host set no PBKDF parameters
// ([ErrPBKDFParamsMissing]).
func (a *PaseAdapter) ProcessPBKDFParamRequest(payload []byte) (reply mrp.HandshakeReply, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.endHandshakeLocked()
	defer func() { a.spent = err != nil }()
	if a.cfg.Iterations == 0 || len(a.cfg.Salt) == 0 {
		return mrp.HandshakeReply{}, ErrPBKDFParamsMissing
	}
	req, err := spake2.DecodePBKDFParamRequest(payload)
	if err != nil {
		return mrp.HandshakeReply{}, fmt.Errorf("bridge: PBKDFParamRequest decode: %w", err)
	}
	if req.PasscodeID != 0 {
		return mrp.HandshakeReply{}, fmt.Errorf("%w: %d", ErrUnsupportedPasscodeID, req.PasscodeID)
	}
	respRand := make([]byte, spake2.PBKDFRandomSize)
	if _, err := io.ReadFull(a.cfg.Rand, respRand); err != nil {
		return mrp.HandshakeReply{}, fmt.Errorf("bridge: ResponderRandom: %w", err)
	}
	resp := spake2.PBKDFParamResponse{
		InitiatorRandom:        req.InitiatorRandom,
		ResponderRandom:        respRand,
		ResponderSessionID:     a.cfg.SessionID,
		ResponderSessionParams: a.cfg.SessionParameters,
	}
	if !req.HasPBKDFParameters {
		resp.Parameters = &spake2.PBKDFParameters{Iterations: a.cfg.Iterations, Salt: a.cfg.Salt}
	}
	respBytes := resp.Marshal()
	// Copies: the receive path reuses the payload's buffer.
	a.request = bytes.Clone(payload)
	a.response = bytes.Clone(respBytes)
	a.peerSessionID = req.InitiatorSessionID
	a.peerParams = req.InitiatorSessionParams
	a.stage = paseAwaitPake1
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodePBKDFParamResponse, Payload: respBytes}, nil
}

// ProcessPake1 answers the pairing's Pake1 with the Pake2, on a verifier of
// its own from the factory, bound to the PBKDFParamRequest and
// PBKDFParamResponse of the pairing.
//
// A pairing takes one Pake1, after its PBKDFParamRequest. Any other one, a
// malformed one and one whose point is not on the curve are errors that end
// the pairing; the bridge answers with one failure report and counts a failed
// attempt, as matter.js counts whatever ends a pairing before its session is
// established (packages/protocol/src/session/pase/PaseServer.ts:179-181 at
// effbe2151, PaseServer.ts:102-103 and PaseServer.ts:118-120).
func (a *PaseAdapter) ProcessPake1(payload []byte) (reply mrp.HandshakeReply, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	pake2, err := a.pake2Locked(payload)
	if err != nil {
		a.endHandshakeLocked()
		return mrp.HandshakeReply{}, err
	}
	a.stage = paseAwaitPake3
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodePake2, Payload: pake2}, nil
}

// pake2Locked is the Pake2 that answers the Pake1 payload, with the
// pairing's verifier made on the way. Caller holds a.mu and ends the pairing
// on an error.
func (a *PaseAdapter) pake2Locked(payload []byte) ([]byte, error) {
	if a.stage != paseAwaitPake1 {
		return nil, fmt.Errorf("%w: Pake1", errPaseStepOutOfOrder)
	}
	if a.cfg.Verifier == nil {
		return nil, errors.New("bridge: PaseConfig without a Verifier")
	}
	a.verifier = a.cfg.Verifier(a.paseContextLocked())
	if a.verifier == nil {
		return nil, errors.New("bridge: PaseConfig.Verifier returned none")
	}
	pA, err := spake2.DecodePake1(payload)
	if err != nil {
		return nil, fmt.Errorf("bridge: Pake1 decode: %w", err)
	}
	out, err := a.verifier.ProcessPake1(pA)
	if err != nil {
		return nil, fmt.Errorf("bridge: Pake1 verify: %w", err)
	}
	return spake2.EncodePake2(out), nil
}

// endHandshakeLocked ends the pairing in progress, if there is one — at a
// refused message, at the confirmed Pake3 and when the provider drops the
// adapter: its verifier is closed, which overwrites what that still holds of
// the pairing ([spake2.Verifier.Close]), and its PBKDFParamRequest and
// PBKDFParamResponse go, so no later message runs against it. The next
// pairing starts with a PBKDFParamRequest of its own. Caller holds a.mu.
func (a *PaseAdapter) endHandshakeLocked() {
	a.spent = a.spent || a.stage != paseAwaitRequest
	a.stage = paseAwaitRequest
	a.closeVerifierLocked()
	a.request = nil
	a.response = nil
}

// closeVerifierLocked closes and drops the pairing's verifier. Caller holds
// a.mu.
func (a *PaseAdapter) closeVerifierLocked() {
	if a.verifier != nil {
		a.verifier.Close()
		a.verifier = nil
	}
}

// paseContextLocked is the context the pairing's key exchange is bound to
// (Matter §4.14.1.2): the SHA-256 of [spake2.MatterContext], the
// PBKDFParamRequest and the PBKDFParamResponse. Caller holds a.mu and
// checked that the request was answered.
func (a *PaseAdapter) paseContextLocked() []byte {
	h := sha256.New()
	h.Write([]byte(spake2.MatterContext))
	h.Write(a.request)
	h.Write(a.response)
	return h.Sum(nil)
}

// ProcessPake3 checks the commissioner's key confirmation against the
// pairing's verifier, hands the shared secret to the host
// ([PaseConfig.OnEstablished]) and answers with the success
// report that ends the pairing.
//
// A pairing takes one Pake3, after its Pake1. Any other one, a malformed one,
// one whose confirmation does not verify ([spake2.ErrConfirmationFailed]) and
// a session the host refuses are errors that end the pairing; the bridge
// answers with one failure report and counts a failed attempt. Mirrors
// matter.js packages/protocol/src/session/pase/PaseServer.ts:185-203 at
// effbe2151, with :102-108 and :118-120 for the failure, counted by
// packages/protocol/src/protocol/DeviceCommissioner.ts:251.
func (a *PaseAdapter) ProcessPake3(payload []byte) (reply mrp.HandshakeReply, err error) {
	res, err := a.processPake3(payload)
	return res.reply, err
}

// step implements [paseStepper].
func (a *PaseAdapter) step(stage paseStage, payload []byte) (res stepResult, err error) {
	switch stage {
	case paseAwaitRequest:
		res.reply, err = a.ProcessPBKDFParamRequest(payload)
	case paseAwaitPake1:
		res.reply, err = a.ProcessPake1(payload)
	default:
		res, err = a.processPake3(payload)
	}
	if err == nil && res.outcome == stepRefused {
		res.outcome = stepAdvanced
	}
	res.peer = a.PeerSessionParams()
	return res, err
}

// processPake3 is [PaseAdapter.ProcessPake3] with the session it established.
func (a *PaseAdapter) processPake3(payload []byte) (res stepResult, err error) {
	est, err := a.consumePake3(payload)
	if err != nil {
		return stepResult{}, err
	}
	// The host installs the session without a.mu held: it may ask the
	// adapter, whose lock is not reentrant. The pairing is over by then, and
	// the bridge runs one pairing at a time.
	if a.cfg.OnEstablished != nil {
		if err := a.cfg.OnEstablished(est); err != nil {
			return stepResult{}, fmt.Errorf("bridge: PASE session pickup: %w", err)
		}
		a.mu.Lock()
		a.staked = false
		a.mu.Unlock()
		res.session = a.cfg.SessionID
	}
	res.outcome = stepEstablished
	res.reply = mrp.HandshakeReply{
		Opcode:  mrp.SCOpcodeStatusReport,
		Payload: secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess),
	}
	return res, nil
}

// consumePake3 checks the Pake3 payload and ends the pairing, either way. It
// returns the session for the host to install without a.mu held.
func (a *PaseAdapter) consumePake3(payload []byte) (PaseEstablished, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	defer a.endHandshakeLocked()
	if a.stage != paseAwaitPake3 {
		return PaseEstablished{}, fmt.Errorf("%w: Pake3", errPaseStepOutOfOrder)
	}
	cA, err := spake2.DecodePake3(payload)
	if err != nil {
		return PaseEstablished{}, fmt.Errorf("bridge: Pake3 decode: %w", err)
	}
	if err := a.verifier.ProcessPake3(cA); err != nil {
		return PaseEstablished{}, err
	}
	return PaseEstablished{
		SharedSecret: a.verifier.SharedSecret(), PeerSessionID: a.peerSessionID, PeerParameters: a.peerParamsLocked(),
	}, nil
}

// CaseAdapter runs the device's side of CASE handshakes on a
// [sigma.Responder]: Sigma1, answered with Sigma2 or, for a resumption,
// Sigma2_Resume, and Sigma3. The sessions go to the host through
// [CaseConfig.OnEstablished]. A [PerExchangeCaseProvider] gives every
// handshake an adapter of its own.
type CaseAdapter struct {
	cfg       CaseConfig
	responder caseResponder
	// place is the adapter's in the provider that made it, nil for an adapter
	// made without one. It is set before the provider answers with the adapter.
	place *caseEntry

	// steps is held while a message is with the responder and until the adapter
	// noted what it did: one message at a time. mu is not, so nobody who asks
	// about the handshake, or ends it, waits for its cryptography.
	steps sync.Mutex

	// mu guards the fields below.
	mu sync.RWMutex
	// stage is the message the handshake takes next, or its end.
	stage caseStage
	// session is the session the handshake established, zero for none. An
	// ended handshake keeps it: its id is not returned to the host. A
	// resumption that announces another id is another session, whose keys
	// are installed too: the responder takes a fresh id for one on a
	// finished handshake (matter.js CaseServer.ts:184 at effbe2151).
	session datatype.SessionID
	// last is the step that established last, nil when a Sigma1 began
	// another handshake since ([CaseAdapter.establishLocked]).
	last *establishStep
	// lastSigma2 is the Sigma2 wire reply of the current handshake, so
	// a Sigma1 that yields the same bytes is recognised as the
	// responder's idempotent replay rather than a restart.
	lastSigma2 []byte
	// stepPeer is the initiator's SessionParameters as the Sigma1 that
	// began the current handshake stated them (nil for none), set under mu
	// in the same step that records the handshake, so a Sigma3 takes the
	// ones of the handshake it completes ([CaseAdapter.processSigma3])
	// (R4-sec-4401).
	stepPeer *sessionparams.Parameters
	// staked is the session id the host set aside for the adapter's handshake:
	// the one the responder was built with, then the one each accepted Sigma1
	// is answered with. It goes back to the host once, unless it is session's
	// ([CaseAdapter.returnStake]); 0 when there is none to go back.
	staked datatype.SessionID
	// wait is the resumed session that waits for the initiator's Success
	// ([CaseAdapter.awaitResumeSuccess]). It is no stage: on a handler its
	// provider shares between keys another handshake may run meanwhile.
	wait resumeWait
}

// CaseConfig is what a [CaseAdapter] answers with, fixed at
// [NewCaseAdapter].
type CaseConfig struct {
	// Responder builds the adapter's responder. Without SessionParameters it
	// states [DefaultSessionParameters]: matter.js states its own in every
	// Sigma2 (CaseServer.ts:275-281 at effbe2151), and a controller that
	// finds none assumes a MaxPathsPerInvoke of 1.
	Responder sigma.ResponderConfig
	// OnEstablished installs every session a handshake establishes
	// ([CaseEstablished]); nil installs none.
	OnEstablished CaseEstablished
	// OnCompletion is told how the handshake of a session OnEstablished
	// installed ended, for a host that installs its sessions establishing
	// (operational Manager.OpenEstablishing):
	//
	//   - completed true: a new session's success report went out for the
	//     first time — before its acknowledgement is awaited — or a resumed
	//     session's initiator sent its Success. The host completes the
	//     session (operational Manager.CompleteEstablishment) and saves the
	//     resumption record only then.
	//   - completed false: the handshake failed before that — the report or
	//     the Sigma2_Resume could not be sent, or the resumed session's wait
	//     ended without the Success (a failure report, another message on the
	//     exchange, the deadline). The host closes the session (operational
	//     Manager.CloseEntry) and saves nothing.
	//
	// It reports whether the session is established: false also for one
	// closed while it was establishing. It runs without the adapter's lock.
	// Nil says the host installs its sessions established.
	//
	// Mirrors matter.js
	// packages/protocol/src/session/case/CaseServer.ts:341 and :342-346 at
	// effbe2151 (a new session), :214-220 (a resumption), :354 and :382-386
	// (completeEstablishmentOf), :225-226 and :366-367 (the record saved
	// after it).
	OnCompletion func(sessionID datatype.SessionID, completed bool) bool
	// OnUnfinished is called once with the id the responder announces when
	// the handshake ends without a session under it: a Sigma1 or Sigma3 that
	// failed on an adapter a [PerExchangeCaseProvider] manages, the bridge
	// ending a handshake no Sigma3 completed, or the provider dropping the
	// adapter. The host gives the staked id back (operational
	// Manager.ReleaseStake). A failed adapter leaves its provider at once, so
	// the id is never announced again.
	OnUnfinished func(sessionID datatype.SessionID)
}

// caseResponder is the [sigma.Responder] of an adapter.
type caseResponder interface {
	ProcessSigma1(payload []byte) (sigma.Sigma1ProcessResult, error)
	ProcessSigma3(payload []byte) (*sigma.Established, error)
	Fabric() (index datatype.FabricIndex, ok bool)
}

// resumeWait is the wait of a resumed session for the initiator's Success on
// the exchange its Sigma2_Resume went out on; the zero value waits for
// nothing.
type resumeWait struct {
	session datatype.SessionID
	key     HandshakeKey
	// timer ends the wait at its deadline, once armed.
	timer clock.Timer
	// acked is set once the deadline was armed again at the
	// Sigma2_Resume's acknowledgement, which happens once.
	acked bool
}

// stop stops the wait's deadline.
func (w resumeWait) stop() {
	if w.timer != nil {
		w.timer.Stop()
	}
}

// completeEstablishment tells the host that the handshake of the session
// sessionID completed — completed true: a new session's Success went out
// for the first time, or a resumed one's initiator sent its Success — or
// failed before it did — completed false: the host closes the session. It
// reports whether the session is established: false when it was closed
// while establishing, or the handshake failed. Without a host hook the
// session was installed established, and the report is completed.
// Mirrors matter.js packages/protocol/src/session/case/CaseServer.ts:213-219
// and :339-354 at effbe2151 (completeEstablishmentOf, and the force close of
// a session whose handshake failed while it was establishing).
func (a *CaseAdapter) completeEstablishment(sessionID datatype.SessionID, completed bool) bool {
	if a.cfg.OnCompletion == nil {
		return completed
	}
	return a.cfg.OnCompletion(sessionID, completed)
}

// awaitResumeSuccess records that the resumed session sessionID waits for
// the initiator's Success on the exchange key names: set before the
// Sigma2_Resume goes out, so a Success that arrives before the send
// returned finds it ([Bridge.handleCase]). A wait it replaces is returned
// (prev, true) for the caller to fail: no session is left waiting without
// its deadline.
func (a *CaseAdapter) awaitResumeSuccess(key HandshakeKey, sessionID datatype.SessionID) (prev datatype.SessionID, replaced bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.wait.stop()
	prev, replaced = a.wait.session, a.wait.session != 0 && a.wait.session != sessionID
	a.wait = resumeWait{session: sessionID, key: key}
	return prev, replaced
}

// armAwaitedResume (re)starts the deadline of the wait for the initiator's
// Success on the exchange key names: expire runs with the waiting session
// once d passed on clk, unless the wait ended before. A deadline armed
// before is replaced, at the acknowledgement (atAck) once only; without a
// wait on key nothing is armed.
func (a *CaseAdapter) armAwaitedResume(key HandshakeKey, clk clock.Clock, d time.Duration, atAck bool, expire func(sessionID datatype.SessionID)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.wait.session == 0 || a.wait.key != key || (atAck && a.wait.acked) {
		return
	}
	a.wait.acked = a.wait.acked || atAck
	a.wait.stop()
	a.wait.timer = clk.AfterFunc(d, func() {
		if id, ok := a.takeAwaitedResume(key); ok {
			expire(id)
		}
	})
}

// completesEstablishment reports whether a host hook completes or ends the
// establishment of the adapter's sessions ([CaseConfig.OnCompletion]).
func (a *CaseAdapter) completesEstablishment() bool { return a.cfg.OnCompletion != nil }

// takeAwaitedResume returns, once, the resumed session that waits for the
// initiator's Success on the exchange key names.
func (a *CaseAdapter) takeAwaitedResume(key HandshakeKey) (datatype.SessionID, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.wait.session == 0 || a.wait.key != key {
		return 0, false
	}
	id := a.wait.session
	a.wait.stop()
	a.wait = resumeWait{}
	return id, true
}

// establishedUnder reports whether the handshake established its session
// under id.
func (a *CaseAdapter) establishedUnder(id datatype.SessionID) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.session != 0 && a.session == id
}

// hasBegun reports whether a handshake is in progress or established on the
// adapter.
func (a *CaseAdapter) hasBegun() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.session != 0 || a.lastSigma2 != nil
}

// returnStake gives the staked session id back to the host
// ([CaseConfig.OnUnfinished]), once, unless a session was established under it.
func (a *CaseAdapter) returnStake() {
	a.mu.Lock()
	id := a.takeStakeLocked()
	a.mu.Unlock()
	a.unfinished(id)
}

// takeStakeLocked is the staked id that has to go back, which the caller then
// hands to [CaseAdapter.unfinished] without a.mu; 0 for none. Caller holds
// a.mu.
func (a *CaseAdapter) takeStakeLocked() datatype.SessionID {
	if a.staked == a.session {
		return 0
	}
	id := a.staked
	a.staked = 0
	return id
}

// unfinished tells the host that no session comes of id; 0 is none.
func (a *CaseAdapter) unfinished(id datatype.SessionID) {
	if id != 0 && a.cfg.OnUnfinished != nil {
		a.cfg.OnUnfinished(id)
	}
}

// handshakeFailed ends a failed handshake on an adapter its provider
// manages: the adapter returns its staked id and leaves the provider, so a
// later message of the same initiator and exchange meets a fresh one. An
// adapter without a provider keeps its id: whoever holds it may run the next
// handshake on it, under that id.
func (a *CaseAdapter) handshakeFailed() {
	if a.place != nil {
		a.returnStake()
		a.place.leave(true)
	}
}

// endHandshake ends the handshake of an adapter its provider manages, at
// the end of the router's record of it ([Bridge.endSigma1Record]): the
// adapter is marked ended, returns its staked id unless its handshake
// completed (completed) or a session was established under the id, and
// leaves its provider, so a later Sigma1 of the same initiator and exchange
// meets a fresh adapter. An adapter without a provider — one a custom provider
// returns, perhaps for several keys — is left as it is: the end of one key's
// record ends no other key's handshake.
func (a *CaseAdapter) endHandshake(completed bool) {
	if a.place == nil {
		return
	}
	a.mu.Lock()
	if a.stage == caseEnded {
		a.mu.Unlock()
		return
	}
	a.stage = caseEnded
	var id datatype.SessionID
	if !completed {
		id = a.takeStakeLocked()
	}
	a.mu.Unlock()
	a.unfinished(id)
	// The router ended the record already, so leaving the provider runs
	// no eviction hook: a by-key forget would reach a record a fresh
	// adapter of the same key began meanwhile ([Bridge.ForgetSigma1Replied]).
	a.place.leave(false)
}

// heldByProvider reports whether a provider manages the adapter and has not
// let it go: a record of such an adapter is the handshake of the adapter
// its provider answers now, not of one the provider evicted
// ([Bridge.ForgetSigma1Replied]).
func (a *CaseAdapter) heldByProvider() bool { return a.place != nil && a.place.held() }

// endedRefusal is the step of a Sigma1 that reached an adapter whose
// handshake the router ended ([CaseAdapter.endHandshake]): it begins nothing
// here and is refused as a Sigma1 the responder refuses; the initiator's
// next Sigma1 meets a fresh adapter.
// peer is what the Sigma1 stated once the responder accepted it.
func endedRefusal(peer *sessionparams.Parameters) stepResult {
	return stepResult{reply: mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: caseSigma3Refusal()}, peer: peer}
}

// handshakeEnded reports whether the router ended the adapter's handshake
// ([CaseAdapter.endHandshake]).
func (a *CaseAdapter) handshakeEnded() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.stage == caseEnded
}

// awaitsResume reports whether a resumed session waits for the initiator's
// Success on the exchange key names ([CaseAdapter.awaitResumeSuccess]). A
// session a host installed established — no completion hook
// ([CaseAdapter.completesEstablishment]) — has nothing to wait for, and its
// wait, which no deadline ends ([Bridge.armResumeDeadline]), holds nothing.
func (a *CaseAdapter) awaitsResume(key HandshakeKey) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg.OnCompletion != nil && a.wait.session != 0 && a.wait.key == key
}

// CaseEstablished fires once for every session a handshake of the adapter
// establishes — by Sigma3, or by resumption — with that session as the
// step that established it built it under the responder's lock
// ([sigma.Established]). A host installs the session from this value
// alone: the responder's accessors, read afterwards, may already describe
// another Sigma1's handshake (review II, R5-sec-5101). An error means no
// session was installed; the handshake then ends without one, and the
// adapter clears the value's SharedSecret once the callback returned, so
// a callback that refuses the value must not keep that slice (decision
// 658).
type CaseEstablished func(est sigma.Established) error

// NewCaseAdapter returns an adapter that answers with cfg.
func NewCaseAdapter(cfg CaseConfig) *CaseAdapter {
	if cfg.Responder.SessionParameters == nil {
		p := DefaultSessionParameters()
		cfg.Responder.SessionParameters = &p
	}
	return &CaseAdapter{cfg: cfg, responder: sigma.NewResponder(cfg.Responder), staked: cfg.Responder.SessionID}
}

// SessionParametersFor is [DefaultSessionParameters] with the node's
// transports stated: the SupportedTransports bitmap
// ([sessionparams.TransportTCPClient], [sessionparams.TransportTCPServer])
// and, when it names TCP, MaxTCPMessageSize — matter.js's fallback of
// 64000 bytes unless the host passes its own bound (SessionParameters.ts:58-63,
// :152). A node without TCP states the bitmap as 0 and no size, as matter.js
// does ([sessionparams.Parameters.Encode]; review II, R2-P6-par-2905).
func SessionParametersFor(transports uint16, maxTCPMessageSize uint32) sessionparams.Parameters {
	p := DefaultSessionParameters()
	p.SupportedTransports = transports
	if p.SupportsTCP() {
		p.MaxTCPMessageSize = maxTCPMessageSize
		if p.MaxTCPMessageSize == 0 {
			p.MaxTCPMessageSize = sessionparams.DefaultMaxTCPMessageSize
		}
	}
	return p
}

// DefaultSessionParameters is what a node advertises in Sigma2 when the
// host chose nothing: matter.js SessionParameters.defaults
// (packages/protocol/src/session/SessionParameters.ts) — the MRP intervals
// of SessionIntervals.defaults (idle 500 ms, active 300 ms, active
// threshold 4000 ms), this module's DataModelRevision, Interaction Model
// revision and SpecificationVersion, and MaxPathsPerInvoke equal to what
// BasicInformation advertises and the invoke path enforces
// ([im.DefaultMaxPathsPerInvoke]).
func DefaultSessionParameters() sessionparams.Parameters {
	return sessionparams.Parameters{
		SessionIdleInterval:      500,
		SessionActiveInterval:    300,
		SessionActiveThreshold:   4000,
		DataModelRevision:        defaultDataModelRevision,
		InteractionModelRevision: uint16(im.MatterInteractionModelRevision),
		SpecificationVersion:     cluster.SpecificationVersion,
		MaxPathsPerInvoke:        im.DefaultMaxPathsPerInvoke,
	}
}

// defaultDataModelRevision is the BasicInformation DataModelRevision the
// root advertises by default (cluster/core NewBasicInformation: 21, matter.js
// Specification.ts DATA_MODEL_REVISION for 1.6.x).
const defaultDataModelRevision uint16 = 21

// PeerSessionParams returns the SessionParameters the initiator stated in the
// Sigma1 of the adapter's handshake, or nil when it stated none or there was
// none yet. The bridge paces the Sigma2 / Sigma2_Resume retransmissions by them
// (matter.js CaseServer.ts:145-155 at effbe2151, #adoptPeerTimingParameters).
func (a *CaseAdapter) PeerSessionParams() *sessionparams.Parameters {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.stepPeer == nil {
		return nil
	}
	own := *a.stepPeer
	return &own
}

// install hands est to the host as the session a step established, and reports
// whether one was installed. The value is the one the responder built in the
// step, never read back off the responder, which another message may have
// renewed since (R5-sec-5101, R5-sec-5102). One nobody installs — the host
// refused it, or takes none — is dropped with its copy of the shared secret
// cleared, as an installed one is handed to the record
// (BD-chip-HandshakeSecretsOverwritten; decision 658, G641-1).
func (a *CaseAdapter) install(est *sigma.Established) (installed bool, err error) {
	if a.cfg.OnEstablished != nil {
		if err = a.cfg.OnEstablished(*est); err == nil {
			return true, nil
		}
	}
	clear(est.SharedSecret)
	return false, err
}

// ProcessSigma1 hands the wire payload to [sigma.Responder.ProcessSigma1].
// When the Sigma1 carries a valid resumptionId + initiatorResumeMic pair AND the
// responder has a ResumptionStore wired, the fast Sigma2_Resume path is taken:
// the reply uses opcode SCOpcodeSigma2Resume and the session is established
// immediately — no Sigma3 is expected. Otherwise Full Sigma runs as before.
//
// Mirrors matter.js packages/protocol/src/session/case/CaseServer.ts::#handleSigma1.
func (a *CaseAdapter) ProcessSigma1(payload []byte) (reply mrp.HandshakeReply, err error) {
	res, err := a.processSigma1(payload)
	return res.reply, err
}

// step implements [caseStepper].
func (a *CaseAdapter) step(stage caseStage, payload []byte) (res stepResult, err error) {
	if stage == caseAwaitSigma1 {
		res, err = a.processSigma1(payload)
	} else {
		res, err = a.processSigma3(payload)
	}
	res.adapter = a
	return res, err
}

// processSigma1 is [CaseAdapter.ProcessSigma1] with what this one call took.
// The initiator's SessionParameters are the ones this Sigma1 states, and
// only once the responder accepted it: a refused Sigma1's report is paced by
// the defaults, as in matter.js, whose #adoptPeerTimingParameters
// (packages/protocol/src/session/case/CaseServer.ts:145-155 at effbe2151) runs
// after the resume MIC verified (CaseServer.ts:181) and after the destination
// id named a fabric (CaseServer.ts:246-247).
func (a *CaseAdapter) processSigma1(payload []byte) (stepResult, error) {
	s, err := a.takeSigma1(payload)
	if err != nil {
		// chip CASESession.cpp sends a SecureChannel StatusReport on every
		// Sigma failure so the commissioner learns the round was actively
		// rejected and stops MRP-retransmitting. Without this report Apple
		// retries for ~30 s before logging a timeout. A Sigma1 addressing
		// a fabric this node does not hold earns NoSharedTrustRoots;
		// everything else is InvalidParameter — matter.js CaseServer.ts:90-96
		// at effbe2151 (FabricNotFoundError → NoSharedTrustRoots, else
		// InvalidParam).
		body := secureChannelReport(mrp.GeneralStatusFailure, caseFailureProtocolCode(err))
		// A refused Sigma1 changes nothing of the responder
		// ([sigma.Responder.ProcessSigma1] commits only a
		// Sigma1 it accepts), so it ends no handshake of this adapter:
		// an adapter whose handshake is in progress or established its
		// session stays with its provider, and the handshake's record
		// with it (review II, R2-P4-rr-sec-04, R2-P4-fr-sec-03). An
		// adapter without a handshake was made for this Sigma1 and goes.
		if !a.hasBegun() {
			a.handshakeFailed()
		}
		return stepResult{reply: mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: body}}, nil //nolint:nilerr // Sigma1 failure is converted to a StatusReport wire frame; the caller receives nil err by design
	}
	if s.step != nil {
		installed, err := a.install(s.est)
		if err != nil {
			// No session was installed — the host's stake was lost
			// (operational.ErrStakeLost) or its table refused it: the
			// resume began nothing, and the host gave the claim back
			// ([sigma.Sigma1ProcessResult].Claim). The adapter's state goes
			// back to what it was, and an adapter whose handshake had not
			// begun ends as a failed Sigma1 ends it — it leaves its
			// provider and returns its staked id — rather than wait
			// for the reaper (review II, R2-P6-sec-0301). A Sigma1
			// that ran on the adapter meanwhile keeps it: the state is
			// that handshake's, and so is the id the responder
			// announces.
			a.stepRefused(s.step)
			if !a.hasBegun() {
				a.handshakeFailed()
			}
			return stepResult{peer: s.res.peer}, fmt.Errorf("bridge: CASE resume session pickup: %w", err)
		}
		if !installed {
			// Nobody replaces the record this resume presented: the claim
			// goes back (review II, R2-P6-sec-3320, decision 243).
			s.claim.Release()
		}
		a.stepInstalled(s.step)
		// The installed session travels with this step, not in a slot
		// of the adapter a resume that lands meanwhile overwrites
		// (R5-sec-5103).
		s.res.resumed = installed
	}
	if a.place != nil && s.res.outcome != stepRefused {
		// Answered with a Sigma2 or a Sigma2_Resume: the adapter gets its
		// place now (review II, R2-P6-sec-0301).
		a.place.began()
	}
	return s.res, nil
}

// sigma1Step is an accepted Sigma1 as the adapter noted it.
type sigma1Step struct {
	res stepResult
	// step is the establishment of a resumed session the host is still to
	// install, est that session and claim the responder's of the record it
	// resumes; nil for a Sigma1 that establishes none.
	step  *establishStep
	est   *sigma.Established
	claim *sigma.ResumeClaim
}

// takeSigma1 runs the Sigma1 payload on the responder and notes what it began.
// An error is the responder's refusal, which changed nothing. One whose
// handshake the router ended by then, before the responder's step or during it,
// begins nothing.
func (a *CaseAdapter) takeSigma1(payload []byte) (sigma1Step, error) {
	a.steps.Lock()
	defer a.steps.Unlock()
	if a.handshakeEnded() {
		return sigma1Step{res: endedRefusal(nil)}, nil
	}
	result, err := a.responder.ProcessSigma1(payload)
	if err != nil {
		return sigma1Step{}, err
	}
	s := sigma1Step{res: stepResult{peer: statedSigma1Params(payload), fabric: result.FabricIndex}}
	var id datatype.SessionID // what this Sigma1's reply announces
	if resume := result.Sigma2Resume; resume != nil {
		id = resume.ResponderSessionID
		s.res.reply = mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2Resume, Payload: sigma.MarshalSigma2Resume(*resume)}
		s.res.outcome, s.res.session = stepEstablished, id
	} else {
		id = result.Sigma2.ResponderSessionID
		s.res.reply = mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2, Payload: result.Sigma2.Marshal()}
		s.res.outcome = stepAdvanced
	}

	a.mu.Lock()
	ended := a.stage == caseEnded
	switch {
	case ended:
	case result.IsResume():
		s.step = a.resumeLocked(id, s.res.peer)
	default:
		a.restartLocked(id, s.res.reply.Payload, s.res.peer)
	}
	a.mu.Unlock()

	if ended {
		// The router ended the handshake while the responder ran. The end
		// returned the id staked before it; the one of this step goes back
		// here, unless it is a session's. The host's hook releases only its
		// handshake's own stake, so a second release of one id is a no-op.
		s.res = endedRefusal(s.res.peer)
		if !a.establishedUnder(id) {
			a.unfinished(id)
		}
	}
	switch {
	case !result.IsResume():
	case s.step == nil:
		// Nobody installs the session of a resume that repeats one, or that
		// came after the end.
		result.Claim.Release()
		clear(result.Established.SharedSecret)
	default:
		s.est, s.claim = result.Established, result.Claim
	}
	return s, nil
}

// restartLocked notes a Sigma1 answered with sigma2, which announces id. Only
// one that restarted the handshake counts: while a handshake is in progress the
// responder answers an MRP retransmission of its Sigma1 with its cached Sigma2
// (secure/sigma/protocol.go processSigma1Locked; the cache is this module's
// own), and reopening the gate there would let the Sigma3 retransmission that
// follows register the session again and displace the live one. Once the
// handshake finished, the same Sigma1 gets a fresh Sigma2 and reopens the gate;
// the finished handshake's Sigma3 then fails against it (review II,
// R2-P4-fr-sec-01). Caller holds a.mu.
func (a *CaseAdapter) restartLocked(id datatype.SessionID, sigma2 []byte, peer *sessionparams.Parameters) {
	a.staked = id
	if bytes.Equal(sigma2, a.lastSigma2) {
		return
	}
	a.stage, a.session, a.last = caseAwaitSigma3, 0, nil
	a.lastSigma2, a.stepPeer = sigma2, peer
}

// pendingOnFabric reports whether the adapter's handshake resolved
// fabricIndex and has not established its session
// ([Bridge.abortFabricHandshakes]).
func (a *CaseAdapter) pendingOnFabric(fabricIndex datatype.FabricIndex) bool {
	fi, ok := a.responder.Fabric()
	if !ok || fi != fabricIndex {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.session == 0
}

// caseFailureProtocolCode maps a CASE handshake failure to the
// Secure-Channel protocol code the StatusReport carries: a Sigma1 that
// addresses no fabric this node holds is NoSharedTrustRoots, any other
// failure InvalidParameter (matter.js CaseServer.ts:90-96 at effbe2151).
func caseFailureProtocolCode(err error) mrp.SecureChannelStatusCode {
	if errors.Is(err, sigma.ErrNoSharedTrustRoots) {
		return mrp.SecureChannelStatusNoSharedTrustRoots
	}
	return mrp.SecureChannelStatusInvalidParam
}

// ProcessSigma3 hands the wire payload to [sigma.Responder.ProcessSigma3].
// On success the optional [CaseConfig.OnEstablished]
// callback fires with the established session ([sigma.Established]) and the
// adapter returns a Secure-Channel StatusReport(Success/Success)
// for the caller to ship — Apple Home (and matter.js by extension)
// only starts operational reads on the freshly-established CASE
// session AFTER receiving this success report. Without it Apple
// retransmits Sigma1 every ~30s and the pairing UI hangs at
// "verbinden …".
//
// Once the handshake established its session, a Sigma3 — the bytes that
// established it included — is not answered: it is acknowledged, as the
// router acknowledges a Sigma3 of a completed handshake, and it neither
// reaches the responder nor changes the session (review II,
// R2-P3-rr-dev-01, R2-P4-nv-03, R2-P4-nw-01; phase 7, decisions 284, 286;
// [Bridge.dispatchSigma3]).
func (a *CaseAdapter) ProcessSigma3(payload []byte) (reply mrp.HandshakeReply, err error) {
	res, err := a.processSigma3(payload)
	return res.reply, err
}

// processSigma3 is [CaseAdapter.ProcessSigma3] with what this one call did:
// the initiator's SessionParameters are those of the handshake it ran in.
func (a *CaseAdapter) processSigma3(payload []byte) (stepResult, error) {
	res, est, step, err := a.takeSigma3(payload)
	switch {
	case errors.Is(err, sigma.ErrSigma3Retransmitted):
		// The responder's acceptance of the finishing Sigma3's
		// retransmission builds no session value — a handshake whose
		// session was not installed, or a responder that finished before:
		// the step establishes nothing, with or without a callback, and the
		// adapter is not marked established (R5-sec-5101, follow-up N1 of its
		// Fable diff read).
		a.handshakeFailed()
		return res, fmt.Errorf("bridge: Sigma3 step established no session: %w", err)
	case err != nil:
		// Emit StatusReport(FAILURE, InvalidParameter) so the commissioner
		// terminates the CASE exchange immediately instead of retransmitting
		// Sigma3. Mirrors chip CASESession.cpp error-exit pattern.
		a.handshakeFailed()
		res.reply = mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: caseSigma3Refusal()}
		return res, nil //nolint:nilerr // Sigma3 failure is converted to a StatusReport wire frame; the caller receives nil err by design
	case step == nil:
		return res, nil
	}
	// A host that installs establishing (node) installs the session
	// establishing here, before the Success is sent; it is established at
	// the Success's first transmission ([Bridge.handleCase],
	// [CaseAdapter.completeEstablishment]). Mirrors matter.js
	// packages/protocol/src/session/case/CaseServer.ts:324-341 at effbe2151.
	if _, err := a.install(est); err != nil {
		// The adapter no longer reads established — a later Sigma3 is not
		// taken for one of a completed handshake — and it ends as a failed
		// Sigma3 ends it (review II, R2-C2-fsm-0401; R2-P6-sec-0301), unless
		// a resume took it over meanwhile.
		if a.stepRefused(step) {
			a.handshakeFailed()
		}
		return res, fmt.Errorf("bridge: CASE session pickup: %w", err)
	}
	a.stepInstalled(step)
	res.outcome, res.session = stepEstablished, est.SessionID
	res.reply = mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: caseEstablishedReport()}
	return res, nil
}

// takeSigma3 runs the Sigma3 payload on the responder and notes the session it
// established, est, for the host to install: step is its establishment. Both
// are nil for a Sigma3 the handshake does not take: one that established its
// session already, or that the router ended, before the responder's step or
// during it.
func (a *CaseAdapter) takeSigma3(payload []byte) (res stepResult, est *sigma.Established, step *establishStep, err error) {
	a.steps.Lock()
	defer a.steps.Unlock()
	a.mu.RLock()
	stage := a.stage
	res.peer = a.stepPeer
	a.mu.RUnlock()
	switch stage {
	case caseEnded:
		// It establishes nothing and is acknowledged and not answered, as a
		// Sigma3 after the record's end is ([Bridge.dispatchSigma3]).
		res.outcome = stepOfEnded
		return res, nil, nil, nil
	case caseEstablished:
		// Every Sigma3 after establishment is acknowledged and not
		// answered, the bytes that established the session included
		// (review II, phase 7, decision 286): matter.js's CASE server reads
		// one Sigma3 per handshake
		// (packages/protocol/src/session/case/CaseServer.ts:283-287 at
		// effbe2151), and a repeat on its exchange is a duplicate that does
		// not reach it (packages/protocol/src/protocol/MessageExchange.ts:514-524).
		// So the host installs a session once.
		res.outcome = stepOfCompleted
		return res, nil, nil, nil
	default:
	}
	est, err = a.responder.ProcessSigma3(payload)
	if err != nil {
		return res, nil, nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stage == caseEnded {
		clear(est.SharedSecret)
		res.outcome = stepOfEnded
		return res, nil, nil, nil
	}
	return res, est, a.establishLocked(est.SessionID, a.stepPeer), nil
}

// caseEstablishedReport is the StatusReport(Success, SessionEstablishmentSuccess)
// that answers the Sigma3 establishing a CASE session. Per Matter Core
// §4.14.2.3 + matter.js's CaseServer.#generateSigma2: after Sigma3
// verifies, the responder ships it so the commissioner knows the CASE
// session is live and operational reads may begin. Without this reply
// Apple Home keeps retransmitting Sigma1 and never sends a single packet
// on the freshly-allocated session.
func caseEstablishedReport() []byte {
	return secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)
}

// caseSigma3Refusal is the StatusReport(FAILURE, InvalidParameter) that
// refuses a Sigma3.
func caseSigma3Refusal() []byte {
	return secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
}

// ProcessSigma2Resume handles an inbound Sigma2_Resume (opcode 0x33)
// which would arrive only if the bridge were acting as CASE initiator
// resuming a prior session. The bridge is always a CASE responder, so
// in practice this path is never reached — the bridge SENDS opcode 0x33
// (via ProcessSigma1 on the resume fast path) and does NOT receive it.
// Implemented as a stub that rejects with an error; the commissioner
// (if it ever sends 0x33 in error) falls back to a fresh Sigma1.
func (a *CaseAdapter) ProcessSigma2Resume(_ []byte) (reply mrp.HandshakeReply, err error) {
	return mrp.HandshakeReply{}, errors.New("bridge: inbound Sigma2_Resume not supported (bridge is CASE responder)")
}
