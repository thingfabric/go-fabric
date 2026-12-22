// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// The ends of a handshake span that carry no error value of their own
// ([handshakeTrace.end]): the handshake was not established, and the span
// fails with the sentinel that names why (concept v16 §E, the handshake
// rule).
var (
	// errPASEExpired ends the span of a PASE handshake whose claim ran
	// past [pasePairingTimeout] without its Pake3.
	errPASEExpired = errors.New("bridge: the PASE handshake ran past its pairing timeout")
	// errPASEEnded ends the span of a PASE handshake whose claim was
	// released before a Pake3 established its session: the peer's failure
	// report, a failure report of the handler, a new PASE acceptor.
	errPASEEnded = errors.New("bridge: the PASE handshake ended before its session was established")
	// errPASERepeated ends the span of a PASE handshake a further
	// PBKDFParamRequest ended ([Bridge.endRepeatedPairing]).
	errPASERepeated = errors.New("bridge: a further PBKDFParamRequest ended the PASE handshake")
	// errHandshakeRefused ends the span of a handshake step the handler
	// answered with a failure StatusReport and no error.
	errHandshakeRefused = errors.New("bridge: the handshake step was answered with a failure report")
	// errCASETimeout ends the span of a CASE handshake whose wait for its
	// Sigma3 ran out ([Bridge.sigma1DeadlineExpired],
	// [Bridge.unsecuredReplyGivenUp]).
	errCASETimeout = errors.New("bridge: the CASE handshake's wait for Sigma3 ran out")
	// errCASEFabricUpdated ends the span of a CASE handshake aborted for
	// an update of its fabric ([Bridge.abortFabricHandshakes]).
	errCASEFabricUpdated = errors.New("bridge: the CASE handshake was aborted by an update of its fabric")
	// errCASEReplaced ends the span of a CASE handshake whose record a new
	// Sigma1 on its key replaced ([Bridge.sigma1BeganHandshake]).
	errCASEReplaced = errors.New("bridge: a new Sigma1 on the key replaced the CASE handshake")
	// errCASEEnded ends the span of a CASE handshake in progress whose
	// record ended by another path.
	errCASEEnded = errors.New("bridge: the CASE handshake ended before a Sigma3 established it")
	// errHandshakeEvicted ends the span of a handshake whose state lost
	// its place: past [maxCaseHandshakes], or let go by its provider.
	errHandshakeEvicted = errors.New("bridge: the handshake's state was evicted")
	// errHandshakeStopped ends the span of a handshake in progress at
	// [Bridge.Stop].
	errHandshakeStopped = errors.New("bridge: the bridge stopped during the handshake")
)

// handshakeTrace is the span of one PASE or CASE handshake this node
// answers, held in the handshake's state — the PASE claim, the CASE
// record — across the datagrams of the handshake, with the context the
// span began under (concept v16 §E, the first hint). A nil
// *handshakeTrace is the handshake of a bridge without a tracer: every
// method does nothing, so the state carries a nil pointer and nothing
// else (rule T5).
//
// mu serialises the calls into the span, which the datagrams of one
// handshake, its deadline and Stop make from several goroutines, and
// makes end the last of them: a call after end does nothing. It is a leaf
// lock: it is taken alone or under the router's ([scRouter]), and nothing
// is called under it but the span and the expiry timer's Stop.
type handshakeTrace struct {
	// ctx is the context the span began under; read without the lock, it
	// is never written after the start.
	ctx  context.Context
	span tracing.Span

	mu    sync.Mutex
	ended bool
	// steps counts the handshake steps running on the span
	// ([handshakeTrace.beginStep]); an end while one runs waits for it
	// (pending, pendingErr).
	steps      int
	pending    bool
	pendingErr error
	// timer ends a PASE span at its claim's expiry
	// ([scRouter.setPaseTrace]); nil for CASE.
	timer clock.Timer
}

// beginHandshakeTrace begins the server span name of a handshake this node
// answers, with its first event, under the run's values (the handshake has
// no datagram context): nil when no tracer is attached.
func (b *Bridge) beginHandshakeTrace(name, sessionType, firstEvent string) *handshakeTrace {
	p := b.trace()
	if !p.Enabled() {
		return nil
	}
	ctx, sp := p.Start(b.runValues(), name, contract.SpanServer)
	if sp.Recording() {
		sp.SetAttributes(slog.String(contract.TraceSessionType, sessionType))
		sp.AddEvent(firstEvent)
	}
	return &handshakeTrace{ctx: ctx, span: sp}
}

// context returns the context of the handshake's span, def when there is
// none: the handshake's logs and records run under it.
func (t *handshakeTrace) context(def context.Context) context.Context {
	if t == nil {
		return def
	}
	return t.ctx
}

// hold takes the trace's lock when its span still records, and reports
// whether it did; the caller sets its attributes and calls release.
func (t *handshakeTrace) hold() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	if t.ended || !t.span.Recording() {
		t.mu.Unlock()
		return false
	}
	return true
}

// release drops the lock [handshakeTrace.hold] took.
func (t *handshakeTrace) release() { t.mu.Unlock() }

// event records the handshake message name on the span.
func (t *handshakeTrace) event(name string) {
	if t.hold() {
		t.span.AddEvent(name)
		t.release()
	}
}

// beginStep marks a step of the handshake — a Sigma1 or Sigma3 in its
// handler — as running on the span: an end the step itself causes on
// another path (the handler's adapter leaves its provider on a failure,
// whose eviction ends the record) waits for the step's own outcome
// ([handshakeTrace.endStep]), so the span fails with the step's error.
func (t *handshakeTrace) beginStep() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.steps++
	t.mu.Unlock()
}

// endStep ends the step [handshakeTrace.beginStep] began. An end that
// arrived while it ran ends the span now, failed with err — the step's
// failure — when err is set, with the end's own error otherwise. Without
// one the span stays for the caller to end.
func (t *handshakeTrace) endStep(err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.steps--
	if t.steps > 0 || !t.pending || t.ended {
		return
	}
	t.finishLocked(errOr(err, t.pendingErr))
}

// end ends the span, once: a nil err for an established handshake, the
// error that ended it otherwise. While a step runs the end waits for it
// ([handshakeTrace.endStep]).
func (t *handshakeTrace) end(err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return
	}
	if t.steps > 0 {
		if !t.pending {
			t.pending, t.pendingErr = true, err
		}
		return
	}
	t.finishLocked(err)
}

// finishLocked ends the span with err; the caller holds mu.
func (t *handshakeTrace) finishLocked(err error) {
	t.ended = true
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	t.span.Fail(err)
	t.span.End()
}

// errOr is err, or def when err is nil: the error a handshake span fails
// with when the step that ended the handshake returned none.
func errOr(err, def error) error {
	if err != nil {
		return err
	}
	return def
}

// endPaseTrace ends the span of the PASE handshake key names: established
// when err is nil, failed with err otherwise. The claim stays as it is.
func (b *Bridge) endPaseTrace(key HandshakeKey, err error) {
	b.sc.takePaseTrace(key).end(err)
}

// paseTraceOf returns the span of the PASE handshake key names, nil when
// none is held.
func (b *Bridge) paseTraceOf(key HandshakeKey) *handshakeTrace {
	return b.sc.paseTraceOf(key)
}

// caseTraceOf returns the span of the CASE handshake key's record holds,
// nil when none is held.
func (b *Bridge) caseTraceOf(key HandshakeKey) *handshakeTrace {
	rec, ok := b.sc.record(key)
	if !ok {
		return nil
	}
	return rec.trace
}

// caseTraceSigma1 sets on a CASE span what its Sigma1 resolved: the fabric
// the destination named (zero: none) and whether the Sigma1 resumed a
// session.
func caseTraceSigma1(t *handshakeTrace, fabric datatype.FabricIndex, resumed bool) {
	if !t.hold() {
		return
	}
	if fabric != 0 {
		t.span.SetAttributes(slog.Int(contract.TraceFabricIndex, int(fabric)))
	}
	t.span.SetAttributes(slog.Bool(contract.TraceResumed, resumed))
	t.release()
}

// endCaseTraceEstablished ends a CASE span whose handshake established the
// session sid (zero: not named), with the session, its fabric and the
// peer's operational node id as the session's descriptor states them.
// The descriptor is read only for a recording span.
func (b *Bridge) endCaseTraceEstablished(t *handshakeTrace, sid datatype.SessionID) {
	if t == nil {
		return
	}
	var (
		d  SessionDescriptor
		ok bool
	)
	if sid != 0 && t.hold() {
		t.release()
		d, ok = b.describeSession(sid)
	}
	if t.hold() {
		if sid != 0 {
			t.span.SetAttributes(slog.Int(contract.TraceSessionID, int(sid)))
		}
		if ok {
			if d.Fabric != 0 {
				t.span.SetAttributes(slog.Int(contract.TraceFabricIndex, int(d.Fabric)))
			}
			if d.PeerNodeID != 0 {
				t.span.SetAttributes(slog.Uint64(contract.TraceNodeID, uint64(d.PeerNodeID)))
			}
		}
		t.release()
	}
	t.end(nil)
}
