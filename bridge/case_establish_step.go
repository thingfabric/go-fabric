// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// sigma3PickupFailed ends a handshake whose Sigma3 the responder verified
// but whose session was not installed (no keys, or the host refused it):
// the adapter no longer reads established — a later Sigma3 is not taken
// for one of a completed handshake — and, as a failed Sigma3 ends it, it
// leaves its provider and returns its staked id. The resume arm of
// [CaseAdapter.ProcessSigma1] rolls back the same way (review II,
// R2-C2-fsm-0401; R2-P6-sec-0301). A resume that took the adapter over
// meanwhile keeps it.
func (a *CaseAdapter) sigma3PickupFailed(step *establishStep) {
	a.mu.Lock()
	step.refused = true
	mine := a.last == step
	if mine {
		a.goBackLocked(caseAwaitSigma3, 0, a.stepPeer, nil)
	}
	a.mu.Unlock()
	if mine {
		a.handshakeFailed()
	}
}

// establishStep is what the adapter was before a step marked it
// established, for the step to give back when the host refuses its
// session. The host is asked without a.mu, so a second Sigma1 may mark the
// adapter meanwhile; prev links the steps in the order they did, and a
// refused step gives the state back only while it is still the last.
type establishStep struct {
	stage   caseStage
	session datatype.SessionID
	peer    *sessionparams.Parameters
	prev    *establishStep
	refused bool
}

// establishLocked marks the adapter established under sessionID, by a
// handshake whose Sigma1 stated peer, and returns the step that did, for
// [CaseAdapter.stepInstalled] or [CaseAdapter.stepRefused]. The caller holds
// a.mu and checked that the handshake has not ended.
func (a *CaseAdapter) establishLocked(sessionID datatype.SessionID, peer *sessionparams.Parameters) *establishStep {
	step := &establishStep{stage: a.stage, session: a.session, peer: a.stepPeer, prev: a.last}
	a.stage, a.session, a.stepPeer, a.last = caseEstablished, sessionID, peer, step
	return step
}

// resumeLocked is establishLocked for a resume that announces sessionID. One
// that repeats the session the adapter is established under is a replay: it
// installs nothing and makes no step, since the host may still refuse the
// session it repeats. The caller holds a.mu.
func (a *CaseAdapter) resumeLocked(sessionID datatype.SessionID, peer *sessionparams.Parameters) (install bool, step *establishStep) {
	if a.establishedUnderLocked(sessionID) {
		a.stepPeer = peer
		return false, nil
	}
	return true, a.establishLocked(sessionID, peer)
}

// stepInstalled ends step with its session installed, or none to install:
// nothing before it is ever given back. nil, a replay's, ends nothing.
func (a *CaseAdapter) stepInstalled(step *establishStep) {
	if step == nil {
		return
	}
	a.mu.Lock()
	step.prev = nil
	a.mu.Unlock()
}

// stepRefused gives the state before step back, and that before every
// refused step it uncovers, unless another handshake marked the adapter
// since. It reports whether a handshake is in progress or established on the
// adapter afterwards.
func (a *CaseAdapter) stepRefused(step *establishStep) (begun bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	step.refused = true
	for a.last != nil && a.last.refused {
		s := a.last
		a.goBackLocked(s.stage, s.session, s.peer, s.prev)
	}
	return a.begunLocked()
}

// goBackLocked gives a handshake the state it had before a refused step. One
// the router ended meanwhile stays ended. The caller holds a.mu.
func (a *CaseAdapter) goBackLocked(stage caseStage, session datatype.SessionID, peer *sessionparams.Parameters, last *establishStep) {
	if a.stage != caseEnded {
		a.stage = stage
	}
	a.session, a.stepPeer, a.last = session, peer, last
}
