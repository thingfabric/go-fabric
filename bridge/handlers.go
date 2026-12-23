// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/im"

	"thingfabric.dev/go-fabric/secure/channel"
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
	// established is set once the host installed the session, releasedStaked
	// once the staked id went back ([PaseConfig.OnUnfinished]).
	established    bool
	releasedStaked bool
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

	// random is ResponderRandom's source, nil for crypto/rand, and
	// verifierClosed observes each verifier the adapter closed: the tests'.
	random         func() [spake2.PBKDFRandomSize]byte
	verifierClosed func(*spake2.Verifier)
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
	return &PaseAdapter{cfg: cfg}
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
	release := !a.established && !a.releasedStaked
	a.releasedStaked = a.releasedStaked || release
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
	source := a.cfg.random
	if source == nil {
		source = randPBKDFRandom
	}
	respRand := source()
	resp := spake2.PBKDFParamResponse{
		InitiatorRandom:        req.InitiatorRandom,
		ResponderRandom:        respRand[:],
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

// randPBKDFRandom is the production random source for ResponderRandom.
// crypto/rand.Read panics on extreme failure modes (entropy pool
// drained beyond recovery); we propagate via a zero-fill to keep the
// adapter signature error-free, and let the commissioner reject the
// downstream session if the response somehow lands with all-zero
// bytes. In practice crypto/rand.Read on Linux never fails.
func randPBKDFRandom() [spake2.PBKDFRandomSize]byte {
	var out [spake2.PBKDFRandomSize]byte
	_, _ = rand.Read(out[:])
	return out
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
	v := a.verifier
	a.verifier = nil
	if v == nil {
		return
	}
	v.Close()
	if a.cfg.verifierClosed != nil {
		a.cfg.verifierClosed(v)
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
		a.established = true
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
	responder *sigma.Responder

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
	// (R4-sec-4401). The responder's step runs before, without mu: of two
	// Sigma1s that race on one adapter the one recorded last wins, though
	// the responder may have taken the other last, and a resume that rolls
	// back restores the value it saw. A Sigma3 may then take the other
	// Sigma1's parameters; what that moves is the pacing of one reply,
	// clamped to the unauthenticated bounds ([handshakePeerTimingOf];
	// R5-conc-5104).
	stepPeer *sessionparams.Parameters
	// staked is the session id the host set aside for the adapter's handshake:
	// the one the responder was built with, then the one each accepted Sigma1
	// is answered with.
	staked datatype.SessionID
	// releasedStaked is set once the staked id went back
	// ([CaseConfig.OnUnfinished]).
	releasedStaked bool
	// detach, set by the [PerExchangeCaseProvider] that built the adapter,
	// drops the adapter from the provider once its handshake failed
	// (evict: the provider's eviction hook runs, ending the router's
	// record) or the router ended it (not evict: the router's record is
	// gone already, [CaseAdapter.endHandshake]).
	detach func(evict bool)
	// left marks an adapter its provider let go ([CaseAdapter.markLeft]).
	left bool
	// onBegun, set by the [PerExchangeCaseProvider] that built the
	// adapter, is told that a Sigma1 began a handshake on it
	// ([CaseAdapter.sigma1BeganHandshake]).
	onBegun func()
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

	// dropped is handed each session value the adapter drops: the tests'.
	dropped func(*sigma.Established)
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

// bindProvider hands the adapter the hooks of the provider that made it:
// detach drops it from the provider, begun is told of a Sigma1 that began a
// handshake on it ([PerExchangeCaseProvider.Resolve]).
func (a *CaseAdapter) bindProvider(detach func(evict bool), begun func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.detach, a.onBegun = detach, begun
}

// sigma1BeganHandshake follows a Sigma1 the responder accepted — answered
// with a Sigma2 or a Sigma2_Resume: the provider that built the adapter
// gives it its place now (review II, R2-P6-sec-0301).
func (a *CaseAdapter) sigma1BeganHandshake() {
	a.mu.RLock()
	fn := a.onBegun
	a.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// establishedUnderLocked reports whether the handshake established its
// session under id. Caller holds a.mu.
func (a *CaseAdapter) establishedUnderLocked(id datatype.SessionID) bool {
	return a.session != 0 && a.session == id
}

// begunLocked reports whether a handshake is in progress or established on
// the adapter. Caller holds a.mu.
func (a *CaseAdapter) begunLocked() bool { return a.session != 0 || a.lastSigma2 != nil }

// stakeLocked notes id, which the reply to an accepted Sigma1 announces, as the
// one to return to the host if no session comes of it. Caller holds a.mu.
func (a *CaseAdapter) stakeLocked(id datatype.SessionID) {
	if id != a.staked {
		a.staked, a.releasedStaked = id, false
	}
}

// releaseStakedID calls [CaseConfig.OnUnfinished] with the
// staked session id, unless a session was established
// under it or the id was returned already.
func (a *CaseAdapter) releaseStakedID() {
	a.mu.Lock()
	id := a.staked
	release := a.cfg.OnUnfinished != nil && !a.releasedStaked && !a.establishedUnderLocked(id)
	a.releasedStaked = a.releasedStaked || release
	a.mu.Unlock()
	if release {
		a.cfg.OnUnfinished(id)
	}
}

// handshakeFailed ends a failed handshake on an adapter its provider
// manages: the adapter leaves the provider (a later message of the same
// initiator and exchange meets a fresh one) and returns its staked id. An
// adapter without a provider's detach hook keeps its id: whoever holds it
// may run the next handshake on it, under that id.
func (a *CaseAdapter) handshakeFailed() {
	a.mu.RLock()
	detach := a.detach
	a.mu.RUnlock()
	if detach == nil {
		return
	}
	a.releaseStakedID()
	detach(true)
}

// endHandshake ends the handshake of an adapter its provider manages, at
// the end of the router's record of it ([Bridge.endSigma1Record]): the
// adapter is marked ended, returns its staked id unless its handshake
// completed (completed) or a session was established under the id, and
// leaves its provider through its detach hook, so a later Sigma1 of the
// same initiator and exchange meets a fresh adapter. An adapter without
// the hook — one a custom provider returns, perhaps for several keys — is
// left as it is: the end of one key's record ends no other key's
// handshake.
func (a *CaseAdapter) endHandshake(completed bool) {
	a.mu.Lock()
	detach := a.detach
	if detach == nil || a.stage == caseEnded {
		a.mu.Unlock()
		return
	}
	a.stage = caseEnded
	id := a.staked
	release := !completed && a.cfg.OnUnfinished != nil && !a.releasedStaked && !a.establishedUnderLocked(id)
	a.releasedStaked = a.releasedStaked || release
	a.mu.Unlock()
	if release {
		a.cfg.OnUnfinished(id)
	}
	// The router ended the record already, so leaving the provider runs
	// no eviction hook: a by-key forget would reach a record a fresh
	// adapter of the same key began meanwhile ([Bridge.ForgetSigma1Replied]).
	detach(false)
}

// markLeft records that the adapter's provider let it go, before the
// provider's eviction hook runs ([PerExchangeCaseProvider.OnEvict]).
func (a *CaseAdapter) markLeft() {
	a.mu.Lock()
	a.left = true
	a.mu.Unlock()
}

// heldByProvider reports whether a provider manages the adapter and has not
// let it go: a record of such an adapter is the handshake of the adapter
// its provider answers now, not of one the provider evicted
// ([Bridge.ForgetSigma1Replied]).
func (a *CaseAdapter) heldByProvider() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.detach != nil && !a.left
}

// endedDuringStepLocked reports whether the router ended the adapter's
// handshake during a Sigma1's responder step — the check before the step
// and [CaseAdapter.endHandshake] are not one step, the commit after it and
// the end are, under a.mu. The caller holds a.mu; on true it is released,
// and id, the session id the step staked, goes back unless a session was
// established under it: [CaseAdapter.endHandshake] returned the id staked
// before the step. The host's hook releases only its handshake's own stake, so
// a second release of one id, when the step kept it, is a no-op.
func (a *CaseAdapter) endedDuringStepLocked(id datatype.SessionID) bool {
	if a.stage != caseEnded {
		return false
	}
	keep := a.establishedUnderLocked(id)
	a.mu.Unlock()
	if a.cfg.OnUnfinished != nil && !keep {
		a.cfg.OnUnfinished(id)
	}
	return true
}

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

// dropEstablished drops a step's session value that nobody holds: its
// copy of the shared secret is cleared, as an installed one is handed to
// the record (BD-chip-HandshakeSecretsOverwritten; decision 658, G641-1).
func (a *CaseAdapter) dropEstablished(est *sigma.Established) {
	clear(est.SharedSecret)
	if hook := a.cfg.dropped; hook != nil {
		hook(est)
	}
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
	if a.handshakeEnded() {
		// The router ended this adapter's handshake while the Sigma1 was
		// on its way to it: refused without a responder step. An end
		// during the step is caught where the step commits, under a.mu.
		return endedRefusal(nil), nil
	}
	result, err := a.responder.ProcessSigma1(payload)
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
		a.mu.RLock()
		begun := a.begunLocked()
		a.mu.RUnlock()
		if !begun {
			a.handshakeFailed()
		}
		return stepResult{reply: mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: body}}, nil //nolint:nilerr // Sigma1 failure is converted to a StatusReport wire frame; the caller receives nil err by design
	}

	peer := statedSigma1Params(payload)
	if result.IsResume() {
		// Sigma2_Resume fast path: the session is installed, the host told
		// and the resumption record replaced before the reply is sent; the
		// record is consumed at its acceptance, where the responder claims
		// its id. A host that installs establishing (node) installs the
		// session establishing, as matter.js creates it before its
		// Sigma2_Resume (packages/protocol/src/session/case/CaseServer.ts:186-199
		// at effbe2151); it is established once the initiator's Success
		// arrives (:213-215, [Bridge.settleAwaitedResume]) and closed when
		// the initiator reports a failure instead (:216-219). matter.js
		// saves the record after that Success (:225-226); the host saves it
		// at the establishment too (node caseEstablishment.complete). A
		// session whose Sigma2_Resume is not acknowledged is closed — by
		// entry for a host that installs establishing
		// ([Bridge.endAwaitedResume]), by id otherwise
		// ([Bridge.closeUnacknowledgedResume]; review II, R2-P6-sec-3320).
		out := sigma.MarshalSigma2Resume(*result.Sigma2Resume)

		// Every resume that yields a session id the adapter has not
		// registered installs its keys: the first one on a fresh adapter,
		// and any later one for which the responder took a fresh id (a
		// resume on a finished handshake). A resume re-announcing the id
		// already established is the MRP replay case and stays quiet. The
		// id is the one this call's Sigma2_Resume announces — the responder
		// set it in the step that built the reply — not read back from the
		// responder, which another Sigma1 may have renewed since.
		sessionID := result.Sigma2Resume.ResponderSessionID
		a.mu.Lock()
		if a.endedDuringStepLocked(sessionID) {
			// The resume installs nothing: its claim goes back and its
			// session value is dropped.
			result.Claim.Release()
			a.dropEstablished(result.Established)
			return endedRefusal(peer), nil
		}
		a.stakeLocked(sessionID)
		install, step := a.resumeLocked(sessionID, peer)
		a.mu.Unlock()
		resumed := false
		if !install || a.cfg.OnEstablished == nil {
			// No session is installed for this resume, so nobody replaces
			// the record it presented: the claim goes back (review II,
			// R2-P6-sec-3320, decision 243). Nobody takes the step's session
			// value either: its copy of the shared secret is cleared here,
			// as an installed one is handed to the record
			// (BD-chip-HandshakeSecretsOverwritten; decision 658, G641-1).
			result.Claim.Release()
			a.dropEstablished(result.Established)
		}
		if install && a.cfg.OnEstablished != nil {
			// The session is the one this resume established, as the
			// responder built it in the step that accepted it
			// (result.Established), never read back off the responder,
			// which a Sigma1 landing meanwhile renews (R5-sec-5101,
			// R5-sec-5102). Its PeerSessionID is the PEER's session id
			// (Sigma1.initiatorSessionID) — the id the initiator expects
			// stamped into Header.SessionID of every outbound packet.
			// matter.js CaseServer.ts:191 at effbe2151 `peerSessionId: cx.peerSessionId`.
			// Passing our own ResponderSessionID here registered the
			// resumed session under a peer id the initiator never
			// allocated, so it dropped every reply.
			if err := a.cfg.OnEstablished(*result.Established); err != nil {
				// No session was installed — the host's stake was lost
				// (operational.ErrStakeLost) or its table refused it: the
				// resume began nothing. The adapter's state goes back to
				// what it was, and an adapter whose handshake had not
				// begun ends as a failed Sigma1 ends it — it leaves its
				// provider and returns its staked id — rather than wait
				// for the reaper (review II, R2-P6-sec-0301). A Sigma1
				// that ran on the adapter meanwhile keeps it: the state is
				// that handshake's, and so is the id the responder
				// announces. The value no host installed is dropped with
				// its secret cleared.
				a.dropEstablished(result.Established)
				if !a.stepRefused(step) {
					a.handshakeFailed()
				}
				return stepResult{peer: peer}, fmt.Errorf("bridge: CASE resume session pickup: %w", err)
			}
			// The installed session travels with this step, not in a slot
			// of the adapter a resume that lands meanwhile overwrites
			// (R5-sec-5103).
			resumed = true
		}
		a.stepInstalled(step)
		a.sigma1BeganHandshake()
		return stepResult{
			reply:   mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2Resume, Payload: out},
			outcome: stepEstablished, session: sessionID, resumed: resumed,
			peer: peer, fabric: result.FabricIndex,
		}, nil
	}

	// Full Sigma path — reset established so the Sigma3 completion
	// fires a.cfg.OnEstablished correctly even if a prior handshake or resume
	// on this adapter had already set it to true. Only a Sigma1 that
	// restarted the handshake counts: while the handshake is in progress
	// the responder answers an MRP retransmit of the same Sigma1 with its
	// cached Sigma2 (secure/sigma/protocol.go processSigma1Locked; the
	// cache is this module's own), and reopening the gate there would let
	// the Sigma3 retransmit that follows re-register the session and
	// displace the live one. Once the handshake finished, the same Sigma1
	// gets a fresh Sigma2 and reopens the gate; the finished handshake's
	// Sigma3 then fails against it (review II, R2-P4-fr-sec-01).
	out := result.Sigma2.Marshal()
	a.mu.Lock()
	if a.endedDuringStepLocked(result.Sigma2.ResponderSessionID) {
		// No Sigma2 goes out.
		return endedRefusal(peer), nil
	}
	a.stakeLocked(result.Sigma2.ResponderSessionID)
	if !bytes.Equal(out, a.lastSigma2) {
		a.stage, a.session = caseAwaitSigma3, 0
		a.last = nil
		a.lastSigma2 = out
		a.stepPeer = peer
	}
	a.mu.Unlock()
	a.sigma1BeganHandshake()
	return stepResult{
		reply:   mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2, Payload: out},
		outcome: stepAdvanced, peer: peer, fabric: result.FabricIndex,
	}, nil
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
func (a *CaseAdapter) processSigma3(payload []byte) (res stepResult, err error) {
	// Held across the responder's step so the check of an established
	// handshake and the establishment itself are one step for concurrent
	// Sigma3 datagrams; released before the callbacks.
	a.mu.Lock()
	res.peer = a.stepPeer
	if a.stage == caseEnded {
		// The router ended the handshake ([CaseAdapter.endHandshake]) while
		// this Sigma3 was in dispatch: it establishes nothing and is
		// acknowledged and not answered, as a Sigma3 after the record's end
		// is ([Bridge.dispatchSigma3]).
		a.mu.Unlock()
		res.outcome = stepOfEnded
		return res, nil
	}
	if a.stage == caseEstablished {
		// Every Sigma3 after establishment is acknowledged and not
		// answered, the bytes that established the session included
		// (review II, phase 7, decision 286): matter.js's CASE server reads
		// one Sigma3 per handshake
		// (packages/protocol/src/session/case/CaseServer.ts:283-287 at
		// effbe2151), and a repeat on its exchange is a duplicate that does
		// not reach it (packages/protocol/src/protocol/MessageExchange.ts:514-524).
		a.mu.Unlock()
		res.outcome = stepOfCompleted
		return res, nil
	}
	est, err := a.responder.ProcessSigma3(payload)
	if errors.Is(err, sigma.ErrSigma3Retransmitted) {
		// The responder's acceptance of the finishing Sigma3's
		// retransmission builds no session value — a handshake whose
		// session was not installed ([CaseAdapter.sigma3PickupFailed]), or a
		// responder that finished before:
		// the step establishes nothing, with or without a callback, and the
		// adapter is not marked established (R5-sec-5101, follow-up N1 of its
		// Fable diff read).
		a.mu.Unlock()
		a.handshakeFailed()
		return res, fmt.Errorf("bridge: Sigma3 step established no session: %w", err)
	}
	if err != nil {
		a.mu.Unlock()
		// Emit StatusReport(FAILURE, InvalidParameter) so the commissioner
		// terminates the CASE exchange immediately instead of retransmitting
		// Sigma3. Mirrors chip CASESession.cpp error-exit pattern.
		a.handshakeFailed()
		res.reply = mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: caseSigma3Refusal()}
		return res, nil //nolint:nilerr // Sigma3 failure is converted to a StatusReport wire frame; the caller receives nil err by design
	}
	// a.cfg.OnEstablished must fire EXACTLY ONCE per CASE handshake. Apple's
	// MRP-layer retransmits Sigma3 when our StatusReport ACK is
	// in-flight; such a retransmission meets the established branch
	// above and does not re-register the operational session — that
	// double-registers the same session-id in opMgr and confuses Apple's
	// session table.
	sessionID := est.SessionID
	step := a.establishLocked(sessionID, a.stepPeer)
	a.mu.Unlock()
	// A host that installs establishing (node) installs the session
	// establishing here, before the Success is sent; it is established at
	// the Success's first transmission ([Bridge.handleCase],
	// [CaseAdapter.completeEstablishment]). Mirrors matter.js
	// packages/protocol/src/session/case/CaseServer.ts:324-341 at effbe2151.
	//
	// The session is the value this Sigma3's step built under the
	// responder's lock, never read back off the responder once a.mu is
	// released: a resume Sigma1 accepted on the same responder in between
	// replaces its keys and identity (R5-sec-5101).
	//
	// A value no host installed — the callback refused it, or there is
	// none — is dropped with its secret cleared ([CaseAdapter.dropEstablished]).
	if a.cfg.OnEstablished == nil {
		a.dropEstablished(est)
	} else if err := a.cfg.OnEstablished(*est); err != nil {
		a.dropEstablished(est)
		a.sigma3PickupFailed(step)
		return res, fmt.Errorf("bridge: CASE session pickup: %w", err)
	}
	a.stepInstalled(step)
	res.outcome, res.session = stepEstablished, sessionID
	res.reply = mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: caseEstablishedReport()}
	return res, nil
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

// OperationalSessionLookup wraps a session-lookup function from the
// `secure/operational` layer in the [SessionLookup] port the
// receive pipeline depends on. Decouples bridge from the concrete
// `*operational.Manager` type so tests can substitute a fake.
//
// The function shape mirrors [operational.Manager.Get] — passing
// `manager.Get` directly would fail because Get returns
// `(*Entry, error)`. The adapter unwraps to `(*channel.Session, bool)`.
//
// The [SessionDescriptorResolver] [Bridge.Start] requires is a
// constructor argument ([NewOperationalSessionLookup]); the optional
// capabilities are the [SessionResolvers] it is built with, and each
// answers ok false (or does nothing) when its closure is absent (review
// #27).
type OperationalSessionLookup struct {
	get           func(sessionID datatype.SessionID) (*channel.Session, bool)
	descriptorFor func(sessionID datatype.SessionID) (SessionDescriptor, bool)
	opt           SessionResolvers
}

// SessionResolvers are the optional capabilities of an
// [OperationalSessionLookup]. Each field may be nil: the capability then
// answers ok false — the bridge falls back as the capability's interface
// describes — or, for the activity markers, does nothing.
type SessionResolvers struct {
	// RetransmitInterval answers [SessionRetransmitIntervalResolver]: the
	// peer-appropriate MRP base interval of a known session (typically
	// [operational.Entry.RetransmitBaseInterval]), (0, false) for an
	// unknown one.
	RetransmitInterval func(sessionID datatype.SessionID, now time.Time) (time.Duration, bool)
	// Transport answers [SessionTransportResolver]: the peer's
	// SupportedTransports bitmap and MaxTcpMessageSize
	// ([operational.Entry.PeerTransportParameters]).
	Transport func(sessionID datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool)
	// PeerSchedule answers [SessionPeerScheduleResolver]: a known
	// session's peer MRP schedule ([operational.Entry.PeerMRPSchedule]).
	PeerSchedule func(sessionID datatype.SessionID) (idle, active, threshold time.Duration, peerActive, ok bool)
	// MarkActiveRx and MarkActiveTx are [SessionActivityMarker]: they
	// resolve the operational entry and call its MarkActiveRx /
	// MarkActiveTx (an unknown session is a no-op).
	MarkActiveRx func(sessionID datatype.SessionID)
	MarkActiveTx func(sessionID datatype.SessionID)
}

// SessionRetransmitIntervalResolver is an optional capability a
// [SessionLookup] can implement so the outbound-reliable tracker can
// size its retransmission backoff to the peer's advertised MRP
// session parameters (active/idle interval selected by peer
// activity — matter.js MRP.ts:181 in retransmissionIntervalOf,
// :162-190 at effbe2151). Sessions
// the resolver does not know (session 0 / PASE) return (_, false)
// and the tracker falls back to the spec idle default.
type SessionRetransmitIntervalResolver interface {
	RetransmitBaseInterval(sessionID datatype.SessionID, now time.Time) (time.Duration, bool)
}

// SessionActivityMarker is an optional capability a [SessionLookup] can
// implement so the wire paths can refresh a session's activity
// timestamps: MarkActiveRx after every successfully decrypted and
// authenticated inbound message, MarkActiveTx after every outbound
// secure send. The operational manager's idle reaper reads the
// timestamp to evict dead sessions; the Rx half additionally feeds the
// MRP peer-active determination. Mirrors matter.js
// packages/protocol/src/session/Session.ts:142-148
// notifyActivity(messageReceived) — `timestamp` refreshes in both
// directions, `activeTimestamp` (peer activity) only on receive —
// invoked from ExchangeManager.ts:363 (receive, duplicates included) and
// MessageExchange.ts:430 (sends) at effbe2151.
type SessionActivityMarker interface {
	MarkActiveRx(sessionID datatype.SessionID)
	MarkActiveTx(sessionID datatype.SessionID)
}

// NewOperationalSessionLookup builds the adapter. get turns a session id
// into its session, typically over [operational.Manager.Get]; descriptorFor
// is the [SessionDescriptorResolver] [Bridge.Start] requires — it answers a
// known session's [SessionDescriptor] from one read of its operational
// entry and (SessionDescriptor{}, false) for an unknown one. Both are
// required: a nil get is an error wrapping [ErrSessionLookupMissing], a
// nil descriptorFor one wrapping [ErrSessionDescriptorResolverMissing].
// opt carries the optional capabilities.
//
//	lookup, err := NewOperationalSessionLookup(func(id datatype.SessionID) (*channel.Session, bool) {
//	    e, err := mgr.Get(id)
//	    if err != nil {
//	        return nil, false
//	    }
//	    return e.Session, true
//	}, describe, bridge.SessionResolvers{Transport: transportsOf})
func NewOperationalSessionLookup(
	get func(sessionID datatype.SessionID) (*channel.Session, bool),
	descriptorFor func(sessionID datatype.SessionID) (SessionDescriptor, bool),
	opt SessionResolvers,
) (*OperationalSessionLookup, error) {
	if get == nil {
		return nil, fmt.Errorf("bridge: NewOperationalSessionLookup without a session getter: %w", ErrSessionLookupMissing)
	}
	if descriptorFor == nil {
		return nil, fmt.Errorf("bridge: NewOperationalSessionLookup without a descriptor resolver: %w", ErrSessionDescriptorResolverMissing)
	}
	return &OperationalSessionLookup{get: get, descriptorFor: descriptorFor, opt: opt}, nil
}

// Lookup implements [SessionLookup].
func (l *OperationalSessionLookup) Lookup(sessionID datatype.SessionID) (*channel.Session, bool) {
	if l == nil || l.get == nil {
		return nil, false
	}
	return l.get(sessionID)
}

// TransportParametersFor implements [SessionTransportResolver]. Returns
// (0, 0, false) when the adapter was built without
// [SessionResolvers.Transport] or the session is unknown.
func (l *OperationalSessionLookup) TransportParametersFor(sessionID datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	if l == nil || l.opt.Transport == nil {
		return 0, 0, false
	}
	return l.opt.Transport(sessionID)
}

// SessionPeerScheduleResolver is an optional capability a [SessionLookup]
// can implement so a wait for the peer's answer can be bounded by the
// peer's whole MRP schedule: its idle and active intervals, its active
// threshold and whether it is active now (typically
// [operational.Entry.PeerMRPSchedule]). The bound of a chunk's
// StatusResponse wait sums the peer's retransmissions on it, switching
// from the active to the idle interval past the threshold, as matter.js's
// maxResponseTimeOf does (review II, F-db021da0-13). Sessions the
// resolver does not know answer ok false; the bound then sums one base
// interval ([SessionRetransmitIntervalResolver]).
type SessionPeerScheduleResolver interface {
	PeerMRPSchedule(sessionID datatype.SessionID) (idle, active, threshold time.Duration, peerActive, ok bool)
}

// PeerMRPSchedule implements [SessionPeerScheduleResolver]. ok is false
// when the adapter was built without [SessionResolvers.PeerSchedule] or
// the session is unknown.
func (l *OperationalSessionLookup) PeerMRPSchedule(sessionID datatype.SessionID) (idle, active, threshold time.Duration, peerActive, ok bool) {
	if l == nil || l.opt.PeerSchedule == nil {
		return 0, 0, 0, false, false
	}
	return l.opt.PeerSchedule(sessionID)
}

// RetransmitBaseInterval implements [SessionRetransmitIntervalResolver].
// Returns (0, false) when the adapter was built without
// [SessionResolvers.RetransmitInterval].
func (l *OperationalSessionLookup) RetransmitBaseInterval(sessionID datatype.SessionID, now time.Time) (time.Duration, bool) {
	if l == nil || l.opt.RetransmitInterval == nil {
		return 0, false
	}
	return l.opt.RetransmitInterval(sessionID, now)
}

// MarkActiveRx implements [SessionActivityMarker]. No-op when the
// adapter was built without [SessionResolvers.MarkActiveRx].
func (l *OperationalSessionLookup) MarkActiveRx(sessionID datatype.SessionID) {
	if l == nil || l.opt.MarkActiveRx == nil {
		return
	}
	l.opt.MarkActiveRx(sessionID)
}

// MarkActiveTx implements [SessionActivityMarker]. No-op when the
// adapter was built without [SessionResolvers.MarkActiveTx].
func (l *OperationalSessionLookup) MarkActiveTx(sessionID datatype.SessionID) {
	if l == nil || l.opt.MarkActiveTx == nil {
		return
	}
	l.opt.MarkActiveTx(sessionID)
}
