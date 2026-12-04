// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

// The singleton PASE and CASE handler slots: a bridge without a provider
// answers every handshake with the noop handler New installs, and only
// these tests wire a handler there. They drive the singleton path's
// bookkeeping (the handshake records a replaced handler ends) as the
// removed AttachPaseHandler and AttachCaseHandler did.

import "time"

// attachPaseHandler wires the PASE port. Pass nil to revert to noop.
// Calling this twice replaces the previous handler.
//
// The handler is shared across every PASE exchange. The bridge admits
// one PASE handshake at a time ([Bridge.claimPase]), so commissioners
// pair one after another; a handler scoped to one handshake — its
// initiator and exchange — comes from [Bridge.AttachPaseHandlerProvider]
// instead, and when a provider is wired the singleton handler is
// ignored.

func (b *Bridge) attachPaseHandler(h PaseHandler) {
	// A fresh acceptor marks a commissioning-window boundary; give the new
	// window its own PASE brute-force budget and a free
	// single-active-PASE slot.
	b.resetPaseFailures()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.paseInFlight = HandshakeKey{}
	b.paseInFlightSince = time.Time{}
	if h == nil {
		b.paseHandler = noopPaseHandler{}
		return
	}
	b.paseHandler = h
}

// attachCaseHandler wires the CASE port. Pass nil to revert to noop. The
// records of the handshakes the handler it replaces began end with it
// ([Bridge.sigma3Handled]): a completed one's success report is still
// retransmitted until it is acknowledged; one that did not complete ends as
// an evicted one does ([Bridge.boundSigma1Records]) — its Sigma2 is no
// longer retransmitted, and its Sigma3 is acknowledged and not answered, as
// one no Sigma1 began, instead of reaching a handler that never saw its
// Sigma1 (review II, R2-P4-rr-sec-02).

func (b *Bridge) attachCaseHandler(h CaseHandler) {
	var unfinished []HandshakeKey
	b.mu.Lock()
	for key, rec := range b.sigma1Replied {
		switch {
		case rec.completed != nil:
			if rec.completed.bySingleton {
				delete(b.sigma1Replied, key)
			}
		case rec.bySingleton:
			delete(b.sigma1Replied, key)
			unfinished = append(unfinished, key)
		}
	}
	if h == nil {
		b.caseHandler = noopCaseHandler{}
	} else {
		b.caseHandler = h
	}
	b.caseHandlerGen++
	b.mu.Unlock()
	for _, key := range unfinished {
		b.releaseCASEHandshakeEverywhere(key)
		b.abandonHandshakeReplies(key)
	}
}
