// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// stepOutcome is what one message did to its handshake.
type stepOutcome uint8

const (
	// stepRefused: the message ended its handshake without a session, or a
	// Sigma1 began none.
	stepRefused stepOutcome = iota
	// stepAdvanced: the handshake goes on.
	stepAdvanced
	// stepEstablished: the message established the session.
	stepEstablished
	// stepOfCompleted: the handshake had established its session before;
	// the message changed nothing and is not answered.
	stepOfCompleted
	// stepOfEnded: the router had ended the handshake
	// ([CaseAdapter.endHandshake]); the message changed nothing and is not
	// answered.
	stepOfEnded
)

// stepResult is one message's step as the step itself left it. The router
// settles the message by this value and never asks the handler again: on a
// handler its provider shares between keys another initiator's message may
// have run since (R3-sec-3404, R4-sec-4401, R4-sec-4402).
type stepResult struct {
	reply   mrp.HandshakeReply
	outcome stepOutcome
	// session is the session the step established, zero when it established
	// or named none.
	session datatype.SessionID
	// resumed is set when the step installed session by resumption: the
	// session waits for the initiator's Success ([Bridge.handleCase];
	// R5-sec-5103). A repeated resumption installs none.
	resumed bool
	// peer is the initiator's SessionParameters as it stated them, nil for
	// none; the reply is paced by them ([handshakePeerTimingOf]).
	peer *sessionparams.Parameters
	// fabric is the fabric a Sigma1's destination identifier resolved to,
	// zero for none: the reachability record names it.
	fabric datatype.FabricIndex
	// adapter is the [CaseAdapter] a CASE step ran on, nil for a host's own
	// handler.
	adapter *CaseAdapter
	// span is the span of the PASE pairing the step ended, for the router to
	// end with the outcome; nil without a tracer.
	span *handshakeTrace
}

// began reports whether the step left a handshake in progress or
// established. A host's CASE handler that refuses a repeated Sigma1 for its
// state ([sigma.ErrSessionState]) leaves the one it runs.
func (r stepResult) began(err error) bool {
	return r.outcome == stepAdvanced || r.outcome == stepEstablished || errors.Is(err, sigma.ErrSessionState)
}

// String names the message the stage takes, as the logs and the pairing
// report write it.
func (s paseStage) String() string {
	switch s {
	case paseAwaitRequest:
		return "pbkdf_param_req"
	case paseAwaitPake1:
		return "pake1"
	case paseAwaitPake3:
		return "pake3"
	default:
		return "busy"
	}
}

// failureCause is the pairing report's name for a refused message of the
// stage: a PBKDFParamRequest that could not be read or named another
// passcode id, a Pake3 whose key confirmation did not verify.
func (s paseStage) failureCause() string {
	switch s {
	case paseAwaitRequest:
		return "malformed"
	case paseAwaitPake3:
		return "confirmation"
	default:
		return "invalid"
	}
}

// caseStage is the message a CASE handshake takes next, or how it ended.
type caseStage uint8

const (
	// caseAwaitSigma1: no handshake is in progress.
	caseAwaitSigma1 caseStage = iota
	// caseAwaitSigma3: the Sigma1 was answered with a Sigma2.
	caseAwaitSigma3
	// caseEstablished: a Sigma3 or a resumption established the session. A
	// Sigma3 changes nothing any more; a Sigma1 may begin another handshake.
	caseEstablished
	// caseEnded: the router ended the handshake by its own events
	// ([CaseAdapter.endHandshake]). A Sigma1 or Sigma3 that was in dispatch
	// then begins and establishes nothing. It is set in the critical section
	// that decides whether the staked id goes back, so no session is
	// established under an id the adapter returned.
	caseEnded
)

// String names the message the stage takes, as the logs write it.
func (s caseStage) String() string {
	switch s {
	case caseAwaitSigma1:
		return "sigma1"
	case caseAwaitSigma3:
		return "sigma3"
	case caseEstablished:
		return "established"
	default:
		return "ended"
	}
}

// paseStepper takes the message of one PASE stage. The module's
// [PaseAdapter] is one; a host's own handler is made one by
// [paseStepperOf].
type paseStepper interface {
	step(stage paseStage, payload []byte) (stepResult, error)
}

// caseStepper takes the message of one CASE stage ([CaseAdapter],
// [caseStepperOf]).
type caseStepper interface {
	step(stage caseStage, payload []byte) (stepResult, error)
}

func paseStepperOf(h PaseHandler) paseStepper {
	if s, ok := h.(paseStepper); ok {
		return s
	}
	return hostPaseHandler{h}
}

func caseStepperOf(h CaseHandler) caseStepper {
	if s, ok := h.(caseStepper); ok {
		return s
	}
	return hostCaseHandler{h}
}

// hostPaseHandler reads a step's result off a host's own handler: from the
// reply, and from what the handler can name besides, asked once at once
// after the step.
type hostPaseHandler struct{ PaseHandler }

func (h hostPaseHandler) step(stage paseStage, payload []byte) (res stepResult, err error) {
	switch stage {
	case paseAwaitRequest:
		res.reply, err = h.ProcessPBKDFParamRequest(payload)
	case paseAwaitPake1:
		res.reply, err = h.ProcessPake1(payload)
	default:
		res.reply, err = h.ProcessPake3(payload)
	}
	res.peer = statedParams(h.PaseHandler)
	switch {
	case err != nil || failureReport(res.reply):
	case stage == paseAwaitPake3:
		res.outcome, res.session = stepEstablished, namedSession(h.PaseHandler)
	default:
		res.outcome = stepAdvanced
	}
	return res, err
}

// hostCaseHandler is [hostPaseHandler] for CASE. A Sigma3 that is not
// answered with a success report ended the handshake: a refusal comes back
// as a failure report, not as an error.
type hostCaseHandler struct{ CaseHandler }

func (h hostCaseHandler) step(stage caseStage, payload []byte) (res stepResult, err error) {
	if stage == caseAwaitSigma1 {
		res.reply, err = h.ProcessSigma1(payload)
	} else {
		res.reply, err = h.ProcessSigma3(payload)
	}
	res.peer = statedParams(h.CaseHandler)
	switch {
	case err != nil:
	case establishedBy(res.reply):
		res.outcome, res.session = stepEstablished, namedSession(h.CaseHandler)
	case stage == caseAwaitSigma1 && res.reply.Opcode != mrp.SCOpcodeStatusReport:
		res.outcome = stepAdvanced
	}
	return res, err
}

// establishedSessionReporter is what a handler of this package other than
// the adapters names its established session with.
type establishedSessionReporter interface {
	establishedSession() (sessionID datatype.SessionID, ok bool)
}

func namedSession(handler any) datatype.SessionID {
	if r, ok := handler.(establishedSessionReporter); ok {
		if id, established := r.establishedSession(); established {
			return id
		}
	}
	return 0
}

func statedParams(handler any) *sessionparams.Parameters {
	if s, ok := handler.(PeerSessionParamsSource); ok {
		return s.PeerSessionParams()
	}
	return nil
}
