// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync/atomic"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/transport/message"
)

// imTrace is the outcome of one traced Interaction Model span the bridge
// began — a request it serves, a report it pushes — gathered on the way
// and set on the span when it ends ([imTrace.finish]). The places that
// learn a part of the outcome deep in the request (the subject, the
// status answered, the reports sent) note it here instead of building
// attributes: a plain store, and nothing at all without a tracer, as
// they find no imTrace then ([Bridge.imTraceOf]). One goroutine — the
// request's or the report's — writes it: a run that begins on a context
// carrying another's imTrace without a span of its own shadows it
// ([Bridge.withoutIMTrace]).
type imTrace struct {
	span tracing.Span
	// live is the bridge's count of IM spans begun and not finished
	// (observationPorts.tracedIM), decremented once by finish.
	live     *atomic.Int64
	finished bool
	// served marks a request served: one that returned no error and
	// noted no status answered Success.
	served bool

	status    contract.Status
	hasStatus bool
	// requesterErr marks the error the arm returns as one meant for the
	// requester — a request that did not decode — which fails no span.
	requesterErr bool
	// err is a failure noted on the way: the node could not serve.
	err error

	subject    contract.Subject
	hasSubject bool

	sessionID               datatype.SessionID
	exchangeID              datatype.ExchangeID
	hasSession, hasExchange bool

	attributeReports, eventReports int
	hasReports                     bool
	chunks                         int
	hasChunks                      bool

	subscriptionID           uint32
	minInterval, maxInterval uint16
	hasSubscription          bool
}

// imTraceKey carries a request's [imTrace] on its context.
type imTraceKey struct{}

// ModuleRequestKey marks imTraceKey as a module-owned context key
// (internal/hostcall.RequestKey): a host neither sees nor replaces it.
func (imTraceKey) ModuleRequestKey() {}

// imTraceOf returns the imTrace ctx carries, nil when it carries none.
// It looks only while a traced IM span is under way anywhere on the
// bridge (observationPorts.tracedIM), so without one — always without a
// tracer — it costs an atomic load. It does not ask whether a tracer is
// attached now: a request begun with one keeps noting its outcome when
// the tracer is detached meanwhile ([Bridge.AttachTracer]), as its own
// span counts until it finishes. Every method of a nil imTrace does
// nothing.
func (b *Bridge) imTraceOf(ctx context.Context) *imTrace {
	if b.obs.tracedIM.Load() == 0 || ctx == nil {
		return nil
	}
	t, _ := ctx.Value(imTraceKey{}).(*imTrace)
	return t
}

// withoutIMTrace returns ctx for a run that begins no span of its own —
// a report or a request served after the tracer was detached — with any
// imTrace ctx carries shadowed, so the run notes nothing into the span of
// the request it was started from: a flush a request triggers
// (RemoveFabric's FlushFabric) runs one report per subscription
// concurrently with it. ctx itself, without an allocation, when it
// carries none.
func (b *Bridge) withoutIMTrace(ctx context.Context) context.Context {
	if b.imTraceOf(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, imTraceKey{}, (*imTrace)(nil))
}

// beginIMTrace begins the span name of kind on ctx and returns the
// context the work continues under — the span's, with the imTrace on it
// — and the imTrace. Without a tracer it returns ctx and nil.
func (b *Bridge) beginIMTrace(ctx context.Context, name string, kind contract.SpanKind, links ...context.Context) (context.Context, *imTrace) {
	tr := b.trace()
	if !tr.Enabled() {
		return ctx, nil
	}
	ctx, sp := tr.Start(ctx, name, kind, links...)
	t := &imTrace{span: sp, live: &b.obs.tracedIM}
	t.live.Add(1)
	return context.WithValue(ctx, imTraceKey{}, t), t
}

// noteStatus records the status the request was answered with (or, for
// a suppressed response, would have been).
func (t *imTrace) noteStatus(s contract.Status) {
	if t != nil {
		t.status, t.hasStatus = s, true
	}
}

// noteDecodeError records a request that did not decode: answered with
// the status of decodeErr ([decodeErrorStatus]), an outcome meant for the
// requester, so the error the arm returns fails no span.
func (t *imTrace) noteDecodeError(decodeErr error) {
	t.noteDecodeErrorStatus(decodeErrorStatus(decodeErr))
}

// noteDecodeErrorStatus is [imTrace.noteDecodeError] with the status a
// suppressed response would have carried.
func (t *imTrace) noteDecodeErrorStatus(s contract.Status) {
	if t != nil {
		t.status, t.hasStatus, t.requesterErr = s, true, true
	}
}

// noteSubject records the accessing subject once it is resolved: the
// session's type, its fabric and the peer's node id.
func (t *imTrace) noteSubject(s contract.Subject) {
	if t != nil {
		t.subject, t.hasSubject = s, true
	}
}

// noteFail records that the node could not serve, with err.
func (t *imTrace) noteFail(err error) {
	if t != nil && err != nil && t.err == nil {
		t.err = err
	}
}

// noteReports records the attribute and event reports sent.
func (t *imTrace) noteReports(attributes, events int) {
	if t != nil {
		t.attributeReports, t.eventReports, t.hasReports = attributes, events, true
	}
}

// noteAttributeReports records the attribute reports sent, keeping the
// event reports noted.
func (t *imTrace) noteAttributeReports(n int) {
	if t != nil {
		t.attributeReports, t.hasReports = n, true
	}
}

// noteEventReports records the event reports sent, keeping the attribute
// reports noted.
func (t *imTrace) noteEventReports(n int) {
	if t != nil {
		t.eventReports, t.hasReports = n, true
	}
}

// noteChunks records the number of report chunks.
func (t *imTrace) noteChunks(n int) {
	if t != nil {
		t.chunks, t.hasChunks = n, true
	}
}

// noteExchange records the session and exchange a pushed report went out
// on.
func (t *imTrace) noteExchange(session datatype.SessionID, exchange datatype.ExchangeID) {
	if t != nil {
		t.sessionID, t.exchangeID, t.hasSession, t.hasExchange = session, exchange, true, true
	}
}

// noteSubscription records the established subscription.
func (t *imTrace) noteSubscription(id uint32, minInterval, maxInterval uint16) {
	if t != nil {
		t.subscriptionID, t.minInterval, t.maxInterval, t.hasSubscription = id, minInterval, maxInterval, true
	}
}

// statusFailsServer reports whether status says the node could not serve
// the request — FAILURE, BUSY or RESOURCE_EXHAUSTED — rather than refused
// it for a reason of the requester's (concept v16 §E, the server rule).
func statusFailsServer(s contract.Status) bool {
	return s == contract.StatusFailure || s == contract.StatusBusy || s == contract.StatusResourceExhausted
}

// errIMPanic fails the span of a request whose handling panicked; the
// panic goes on unchanged.
var errIMPanic = errors.New("bridge: interaction panicked")

// finish sets the outcome on the span, fails it by the rule of its kind
// and ends it. err is what the work returned. A server span fails only
// when the node could not serve: a failure noted on the way, an error
// returned that is not the requester's (a send that failed, a chunk the
// peer never answered), or a status of [statusFailsServer]; a status
// meant for the requester is matter.status alone, as is every status of a
// request that did not decode (concept v16 §E: a decode error is the
// requester's). A served request that
// returned no error and noted no status answered Success.
func (t *imTrace) finish(err error) {
	if t == nil || t.finished {
		return
	}
	t.finished = true
	if t.live != nil {
		defer t.live.Add(-1)
	}
	sp := t.span
	if t.served && !t.hasStatus && err == nil && t.err == nil {
		t.status, t.hasStatus = contract.StatusSuccess, true
	}
	if sp.Recording() {
		sp.SetAttributes(t.attrs()...)
	}
	switch {
	case t.err != nil:
		sp.Fail(t.err)
	case t.requesterErr:
		// A request that did not decode: whatever status answers it
		// (FAILURE for an error of no status of its own), the fault is
		// the request's.
	case err != nil:
		sp.Fail(err)
	case t.hasStatus && statusFailsServer(t.status):
		sp.Fail(contract.StatusError{Status: t.status})
	}
	sp.End()
}

// attrs are the outcome's span attributes, built only for a recording
// span.
func (t *imTrace) attrs() []slog.Attr {
	attrs := make([]slog.Attr, 0, 12)
	if t.hasSession {
		attrs = append(attrs, slog.Int(contract.TraceSessionID, int(t.sessionID)))
	}
	if t.hasExchange {
		attrs = append(attrs, slog.Int(contract.TraceExchangeID, int(t.exchangeID)))
	}
	if t.hasSubject {
		if st, ok := sessionTypeOf(t.subject.AuthMode); ok {
			attrs = append(attrs, slog.String(contract.TraceSessionType, st))
		}
		attrs = append(attrs, slog.Int(contract.TraceFabricIndex, int(t.subject.Fabric)))
		if t.subject.AuthMode == datatype.AuthModeCASE {
			attrs = append(attrs, slog.Uint64(contract.TraceNodeID, uint64(t.subject.NodeID)))
		}
	}
	if t.hasStatus {
		attrs = append(attrs, slog.String(contract.TraceStatus, t.status.String()))
	}
	if t.hasReports {
		attrs = append(attrs,
			slog.Int(contract.TraceAttributeReports, t.attributeReports),
			slog.Int(contract.TraceEventReports, t.eventReports))
	}
	if t.hasChunks {
		attrs = append(attrs, slog.Int(contract.TraceChunks, t.chunks))
	}
	if t.hasSubscription {
		attrs = append(attrs,
			slog.Uint64(contract.TraceSubscriptionID, uint64(t.subscriptionID)),
			slog.Int(contract.TraceMinInterval, int(t.minInterval)),
			slog.Int(contract.TraceMaxInterval, int(t.maxInterval)))
	}
	return attrs
}

// sessionTypeOf names an auth mode as [contract.TraceSessionType] does.
func sessionTypeOf(m datatype.AuthMode) (string, bool) {
	switch m {
	case datatype.AuthModePASE:
		return "pase", true
	case datatype.AuthModeCASE:
		return "case", true
	case datatype.AuthModeGroup:
		return "group", true
	default:
		return "", false
	}
}

// imServerSpanName is the span of a request opcode the bridge serves; a
// TimedRequest has none of its own (its Write or Invoke carries
// matter.timed).
func imServerSpanName(opcode uint8) (string, bool) {
	switch opcode {
	case im.OpcodeReadRequest:
		return contract.SpanIMRead, true
	case im.OpcodeWriteRequest:
		return contract.SpanIMWrite, true
	case im.OpcodeInvokeRequest:
		return contract.SpanIMInvoke, true
	case im.OpcodeSubscribeRequest:
		return contract.SpanIMSubscribe, true
	default:
		return "", false
	}
}

// serveIMTraced is [Bridge.serveIMRequest] under the server span of its
// opcode (concept v16 §E): begun before the decode, ended when the arm
// returns — a chunked read or invoke response holds the handler until its
// last chunk is answered, so the span covers every chunk — and on a panic,
// which goes on.
func (b *Bridge) serveIMTraced(ctx context.Context, name string, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, payload []byte, dispatcher im.Dispatcher) error {
	ctx, t := b.beginIMTrace(ctx, name, contract.SpanServer)
	if t == nil { // detached meanwhile
		return b.serveIMRequest(b.withoutIMTrace(ctx), src, requestHdr, proto, payload, dispatcher)
	}
	t.served = true
	t.sessionID, t.hasSession = requestHdr.SessionID, true
	t.exchangeID, t.hasExchange = proto.ExchangeID, true
	ended := false
	defer func() {
		if !ended {
			t.noteFail(errIMPanic)
			t.finish(nil)
		}
	}()
	err := b.serveIMRequest(ctx, src, requestHdr, proto, payload, dispatcher)
	ended = true
	t.finish(err)
	return err
}

// recording reports whether t's span records attributes: the decoded
// request's own (its path counts and flags) are built only then.
func (t *imTrace) recording() bool { return t != nil && t.span.Recording() }

// sendSubscriptionReportTraced is [Bridge.sendSubscriptionReport] under a
// [contract.SpanIMReport] span (concept v16 §E): a client span — the node
// pushes the report — begun on the subscription's run context and linked
// to the changes that marked its paths dirty (r.Links), ended when the
// report is settled, and on a panic, which goes on.
func (b *Bridge) sendSubscriptionReportTraced(ctx context.Context, sub *subscription.Subscription, r subscription.Report) {
	ctx, t := b.beginIMTrace(ctx, contract.SpanIMReport, contract.SpanClient, r.Links...)
	if t == nil { // detached meanwhile
		b.dispatchSubscriptionReport(b.withoutIMTrace(ctx), sub, r)
		return
	}
	if t.recording() && sub != nil {
		t.span.SetAttributes(slog.Uint64(contract.TraceSubscriptionID, uint64(sub.ID)))
	}
	ended := false
	defer func() {
		if !ended {
			t.noteFail(errIMPanic)
			t.finish(nil)
		}
	}()
	b.dispatchSubscriptionReport(ctx, sub, r)
	ended = true
	t.finish(nil)
}

// serveGroupTraced is [Bridge.serveGroupRequest] under the server span of
// its opcode: the group's fabric and id, the request's counts and flags,
// and the status it ended with, which nothing sends (a group request is
// never answered). A request that does not decode is InvalidAction and
// fails no span.
func (b *Bridge) serveGroupTraced(ctx context.Context, msg *groups.Message, proto message.ProtocolHeader, bodyOffset int, srcIP net.IP, src *net.UDPAddr, port GroupMessaging, dispatcher im.GroupDispatcher, subject contract.Subject) error {
	name := contract.SpanIMInvoke
	if proto.Opcode == im.OpcodeWriteRequest {
		name = contract.SpanIMWrite
	}
	ctx, t := b.beginIMTrace(ctx, name, contract.SpanServer)
	if t == nil { // detached meanwhile
		return b.serveGroupRequest(b.withoutIMTrace(ctx), msg, proto, bodyOffset, srcIP, src, port, dispatcher, subject)
	}
	t.noteSubject(subject)
	if t.recording() {
		t.span.SetAttributes(slog.Int(contract.TraceGroupID, int(msg.GroupID)))
	}
	ended := false
	defer func() {
		if !ended {
			t.noteFail(errIMPanic)
			t.finish(nil)
		}
	}()
	err := b.serveGroupRequest(ctx, msg, proto, bodyOffset, srcIP, src, port, dispatcher, subject)
	ended = true
	t.finish(err)
	return err
}

// propagateTracer hands t to the dispatcher being served, for its cluster
// spans (endpoint.TopologyDispatcher.SetTracer). Under b.mu, as the
// assembly's swap sets the bridge's tracer on the dispatcher it serves:
// whichever runs second leaves the dispatcher with the tracer attached
// last.
func (b *Bridge) propagateTracer(t contract.Tracer) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	b.dispatcher.SetTracer(t) // nil-safe: no dispatcher before Start
}
