// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// stepOf is a step the router takes that answers as process does, with what
// handler names of its session and its initiator.
func stepOf(process func([]byte) (mrp.HandshakeReply, error), handler any) func([]byte) (stepResult, error) {
	return func(payload []byte) (stepResult, error) {
		reply, err := process(payload)
		return resultOf(reply, err, handler), err
	}
}

// resultOf is the result of a step that answered with reply and err.
func resultOf(reply mrp.HandshakeReply, err error, handler any) stepResult {
	res := stepResult{reply: reply, peer: statedParams(handler)}
	switch {
	case err != nil || failureReport(reply):
	case establishedBy(reply):
		res.outcome, res.session = stepEstablished, namedSession(handler)
	default:
		res.outcome = stepAdvanced
	}
	return res
}

// establishedSession names the session the adapter's last handshake
// established.
func (a *CaseAdapter) establishedSession() (datatype.SessionID, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.session, a.session != 0
}

// The tests set an adapter's callbacks after it was made, before its first
// message, where a callback names the adapter itself.

func (a *CaseAdapter) setOnEstablished(cb CaseEstablished) { a.cfg.OnEstablished = cb }

func (a *CaseAdapter) setOnUnfinished(fn func(datatype.SessionID)) { a.cfg.OnUnfinished = fn }

func (a *CaseAdapter) setOnCompletion(fn func(datatype.SessionID, bool) bool) {
	a.cfg.OnCompletion = fn
}

func (a *PaseAdapter) setOnEstablished(cb PaseSessionEstablished) { a.cfg.OnEstablished = cb }

func (a *PaseAdapter) setOnUnfinished(fn func(datatype.SessionID)) { a.cfg.OnUnfinished = fn }

func (a *PaseAdapter) setPBKDFParams(iterations uint32, salt []byte, sessionID datatype.SessionID) {
	a.cfg.Iterations, a.cfg.Salt, a.cfg.SessionID = iterations, salt, sessionID
}

// newPaseAdapterOn is an adapter whose pairings all run on v.
func newPaseAdapterOn(v *spake2.Verifier) *PaseAdapter {
	return NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Verifier: func([]byte) *spake2.Verifier { return v }})
}

// establishedSessionReporter is a test's handler that names the session it
// established.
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

// namingCaseStep is a host's CASE step whose handler names its session.
func namingCaseStep(h CaseHandler, stage caseStage, payload []byte) (stepResult, error) {
	res, err := hostCaseHandler{h}.step(stage, payload)
	if res.outcome == stepEstablished {
		res.session = namedSession(h)
	}
	return res, err
}

// Active reports how many adapters the provider holds.
func (p *PerExchangeCaseProvider) Active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// Active reports how many adapters the provider holds.
func (p *PerExchangePaseProvider) Active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// fixedRandom is a [PaseAdapter] random source that yields the same ResponderRandom every
// time.
type fixedRandom [spake2.PBKDFRandomSize]byte

func (r fixedRandom) Read(b []byte) (int, error) { return copy(b, r[:]), nil }

// closedVerifier reports whether v was closed ([spake2.Verifier.Close]).
func closedVerifier(v *spake2.Verifier) bool {
	err := v.ProcessPake3(nil)
	return errors.Is(err, spake2.ErrSessionState) && strings.Contains(err.Error(), "closed")
}

// watchedResponder keeps the session values its responder built.
type watchedResponder struct {
	caseResponder
	built []*sigma.Established
}

// watchResponder keeps the session values a's responder builds from now on.
func watchResponder(a *CaseAdapter) *watchedResponder {
	w := &watchedResponder{caseResponder: a.responder}
	a.responder = w
	return w
}

func (w *watchedResponder) ProcessSigma1(payload []byte) (sigma.Sigma1ProcessResult, error) {
	res, err := w.caseResponder.ProcessSigma1(payload)
	if res.Established != nil {
		w.built = append(w.built, res.Established)
	}
	return res, err
}

func (w *watchedResponder) ProcessSigma3(payload []byte) (*sigma.Established, error) {
	est, err := w.caseResponder.ProcessSigma3(payload)
	if est != nil {
		w.built = append(w.built, est)
	}
	return est, err
}

// handlePase runs a PASE message through the router with step for its handler.
func (b *Bridge) handlePase(src peerRoute, hdr *message.Header, proto message.ProtocolHeader, payload []byte, stage paseStage, step func([]byte) (stepResult, error)) error {
	m := b.paseReceived(inbound{src: src, hdr: hdr, proto: proto}, stage)
	res, err := step(payload)
	return b.answerPase(m, stage, res, err)
}

// handleCase runs a CASE message through the router with step for its handler.
func (b *Bridge) handleCase(src peerRoute, hdr *message.Header, proto message.ProtocolHeader, payload []byte, stage caseStage, step func([]byte) (stepResult, error)) error {
	m := b.handshakeRequestOf(inbound{src: src, hdr: hdr, proto: proto})
	res, err := step(payload)
	return b.answerCase(m, stage, res, err)
}

// ownParameters are the session parameters a responder of the test version
// advertises.
func ownParameters() *sessionparams.Parameters {
	p := DefaultSessionParameters(versiontest.Profile())
	return &p
}
