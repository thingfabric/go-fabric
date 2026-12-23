// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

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
// session it repeats. Any other installs its keys, the first on a fresh adapter
// and one for which the responder took a fresh id on a finished handshake. The
// caller holds a.mu.
func (a *CaseAdapter) resumeLocked(sessionID datatype.SessionID, peer *sessionparams.Parameters) *establishStep {
	if a.session != 0 && a.session == sessionID {
		a.stepPeer = peer
		return nil
	}
	a.staked = sessionID
	return a.establishLocked(sessionID, peer)
}

// stepInstalled ends step with its session installed, or none to install:
// nothing before it is ever given back.
func (a *CaseAdapter) stepInstalled(step *establishStep) {
	a.mu.Lock()
	step.prev = nil
	a.mu.Unlock()
}

// stepRefused gives the state before step back, and that before every
// refused step it uncovers, unless another handshake marked the adapter
// since: then it reports false. One the router ended meanwhile stays ended.
func (a *CaseAdapter) stepRefused(step *establishStep) (last bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	step.refused = true
	last = a.last == step
	for s := a.last; s != nil && s.refused; s = a.last {
		if a.stage != caseEnded {
			a.stage = s.stage
		}
		a.session, a.stepPeer, a.last = s.session, s.peer, s.prev
	}
	return last
}
