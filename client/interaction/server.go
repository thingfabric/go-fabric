// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/reportchunk"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/internal/valueenc"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/route"
)

// ServerConfig is what a [Server] serves: the endpoints, the codecs of
// their clusters and the request context of the role.
type ServerConfig struct {
	// Dispatcher serves the endpoints: endpoint.NewTopologyDispatcher
	// over the role's tree, with its ACL lister set. It is also the
	// [im.ACLChecker] the handlers consult.
	Dispatcher im.Dispatcher
	// Qualities answers the wildcard-read path flags for the served
	// clusters; nil skips no Diagnostics cluster and knows no Fixed
	// attribute beyond the globals.
	Qualities im.ElementQualities
	// MaxPathsPerInvoke bounds the invokes of one InvokeRequest
	// (InteractionServer.ts:1022-1027); 0 is 1, the Matter default.
	MaxPathsPerInvoke int
	// FieldsReader, FieldsWriter and ValueWriter are the codecs of the
	// served clusters; nil is the application codec of the generated
	// definitions ([wire.CommandFieldsReader], [wire.CommandFieldsWriter],
	// [wire.AttributeValueWriter]) — every generated server encodes through
	// it.
	FieldsReader im.CommandFieldsReader
	FieldsWriter im.CommandFieldsWriter
	ValueWriter  im.AttributeValueWriter
	// ValueReader decodes a written value; nil is [wire.AttributeValueReader].
	ValueReader im.AttributeValueReader
	// Dispatch, when set, returns the dispatcher of each request in place of
	// Dispatcher: a role whose endpoint tree is re-assembled serves the tree
	// of the moment (a node's bridge, whose dispatcher each assembly
	// replaces). A nil answer — no tree yet — answers the request Failure.
	Dispatch func() im.Dispatcher
	// RequestContext, when set, adds the role's own facts of the session to
	// each request's context — what the role's own server stamps for a
	// session of its own — on top of the server's fabric, subject, node id
	// and qualities; the timed and Large Message stamps follow it.
	RequestContext func(ctx context.Context, s *exchange.Session) context.Context
	// Serve, when set, serves a request a peer opens an exchange with on one
	// of the sessions: opcode and payload are its first message, as it
	// arrived on x. It decodes it, answers on x — a refusal included — reads
	// what else the interaction has on x, and returns once it is over; the
	// server closes x then. Its error is logged and answered with nothing
	// more. The server has refused a session without a CASE subject before
	// the call, as for every request. A node hands its bridge's server in;
	// nil leaves the requests to the handlers below, over Dispatcher, and
	// answers a SubscribeRequest InvalidAction: the role's endpoints publish
	// no subscription.
	Serve func(ctx context.Context, x *exchange.Exchange, opcode uint8, payload []byte) error
}

// Server is the Interaction Model server the client stack serves on
// endpoints of its own — matter.js's one InteractionServer on a node that
// is also a controller. There Peers installs a ClientSubscriptionHandler
// through the server's clientHandler setter (Peers.ts:594-595,
// InteractionServer.ts:302-304 at effbe2151). Its onNewExchange hands a
// first ReportData to that client handler when one is installed and
// keeps every other first message (InteractionServer.ts:246-250). Here
// the client handler is the [Subscriptions] the server is built over,
// and [NewServer] refuses to build one without it, so a first ReportData
// never stays with the server.
//
// Who serves a request is the role's. A node has a bridge, whose server
// serves the requests of the sessions the bridge keeps; it hands in the same
// server for the sessions the node opened ([ServerConfig].Serve), so a
// request is served alike whichever side opened the session, as matter.js's
// onNewExchange keeps it on every session (InteractionServer.ts:240-268). A
// controller has no bridge: its few endpoints are served by the handlers of
// this type, which know Read, Write, Invoke and Timed. A SubscribeRequest
// goes to the registry there with every other first message the server does
// not serve, answered InvalidAction, the status matter.js gives a message
// type it does not know (InteractionMessenger.ts:429-433).
//
// The controller role composes the
// endpoints (a camera controller's WebRtcTransportRequestor, an OTA
// provider), builds the server over its registry with [NewServer] and
// installs it in place of the registry's report-only handler with
// [Server.Register]; a camera then reaches the requestor over the
// session the controller opened, as chip's camera-app attaches to the
// live session its peer used last (OperationalSessionSetup.cpp:75-96
// at 043d5633). It is safe for concurrent use.
type Server struct {
	cfg     ServerConfig
	reports *Subscriptions
	log     *slog.Logger
	clk     clock.Clock
}

// NewServer returns the server of cfg over reports, the registry its
// reports go to: from [Server.Register] on, a ReadRequest, WriteRequest,
// InvokeRequest or TimedRequest that opens an exchange is served by cfg's
// dispatcher, a SubscribeRequest InvalidAction, unless cfg has a Serve. It logs and keeps time with reports' logger and clock. A nil reports,
// or a cfg with neither Dispatcher nor Dispatch, is an error.
func NewServer(reports *Subscriptions, cfg ServerConfig) (*Server, error) {
	if reports == nil {
		return nil, errors.New("interaction: NewServer needs the Subscriptions its reports go to")
	}
	if cfg.Dispatcher == nil && cfg.Dispatch == nil {
		return nil, errors.New("interaction: ServerConfig needs a Dispatcher or Dispatch")
	}
	if cfg.MaxPathsPerInvoke <= 0 {
		cfg.MaxPathsPerInvoke = 1
	}
	if cfg.FieldsReader == nil {
		cfg.FieldsReader = wire.CommandFieldsReader
	}
	if cfg.FieldsWriter == nil {
		cfg.FieldsWriter = wire.CommandFieldsWriter
	}
	if cfg.ValueWriter == nil {
		cfg.ValueWriter = wire.AttributeValueWriter
	}
	if cfg.ValueReader == nil {
		cfg.ValueReader = wire.AttributeValueReader
	}
	return &Server{cfg: cfg, reports: reports, log: reports.log, clk: reports.clock}, nil
}

// Register installs the server as mgr's Interaction Model protocol
// handler, in place of whatever handled the protocol before — the
// registry's report-only handler ([Subscriptions.Register]), which takes
// the protocol back when it registers again.
func (s *Server) Register(mgr *exchange.Manager) {
	mgr.SetProtocolHandler(im.InteractionModelProtocolID, s.HandleExchange)
}

// serves reports whether the server serves a request that opens an
// exchange with opcode.
func (s *Server) serves(opcode uint8) bool {
	switch opcode {
	case im.OpcodeReadRequest, im.OpcodeWriteRequest, im.OpcodeInvokeRequest, im.OpcodeTimedRequest:
		return true
	case im.OpcodeSubscribeRequest:
		return s.cfg.Serve != nil
	}
	return false
}

// handsOver reports whether the role's own server ([ServerConfig].Serve)
// serves a request with opcode.
func (s *Server) handsOver(opcode uint8) bool {
	return s.cfg.Serve != nil && (opcode == im.OpcodeSubscribeRequest || opcode == im.OpcodeReadRequest || opcode == im.OpcodeWriteRequest)
}

// HandleExchange handles an IM exchange a peer opened with first. A first
// ReportData goes to the client handler, the server's [Subscriptions]
// (InteractionServer.ts:246-250 at effbe2151). So does a first message the
// server does not serve — go-fabric's own cut, matter.js's server keeps
// those — which the registry answers InvalidAction. A request the server
// serves is served.
func (s *Server) HandleExchange(x *exchange.Exchange, first *exchange.Message) {
	if !s.serves(first.Opcode) {
		s.reports.HandleExchange(x, first)
		return
	}
	r := s.reports
	ctx := r.readingCtx
	// Once new activity is blocked, matter.js's InteractionServer ignores
	// anything newly incoming (InteractionServer.ts:241-244 at effbe2151),
	// and an exchange it serves is tracked as node activity (:257-260), so
	// the request is closed unanswered here and counted with the report
	// reads BlockNewActivity waits for (review II, R2-P1-net-04).
	done, ok := r.beginReading()
	if !ok {
		s.log.DebugContext(ctx, "matter.controller.interaction.served_request_blocked", slog.Int("opcode", int(first.Opcode)))
		x.Close()
		return
	}
	defer done()
	// Only a CASE session carries the fabric and subject the request
	// context is built from (Server.requestContext): a request on any
	// other — a commissionee's PASE session, which has no fabric — is
	// refused before it is decoded or dispatched, as the access check
	// would refuse it for want of an accessing fabric (review II,
	// R2-P6-acl-2108) — and a request on a session that names no peer
	// node, which has no CASE subject either (provider.go's
	// PeerAddress asks the same).
	if x.Session().FabricIndex() == 0 || x.Session().PeerNodeID() == 0 {
		s.log.DebugContext(ctx, "matter.controller.interaction.served_request_without_case_subject", slog.Int("opcode", int(first.Opcode)))
		r.sendStatus(ctx, &messenger{x: x, maxReport: r.maxReport}, contract.StatusUnsupportedAccess)
		x.Close()
		return
	}
	s.handle(ctx, x, first)
}

// handle serves one exchange a peer opened with first — matter.js
// InteractionServerMessenger.handleRequest: the message is decoded and
// dispatched by type, and a request that fails is answered with the status
// its error carries, FAILURE otherwise
// (packages/protocol/src/interaction/InteractionMessenger.ts:358, :445-449 at
// effbe2151), sent unless the request asked to suppress its response
// (:472-474, :331-336; the flag read from a request whose other fields do
// not decode, :347-356, :167-176); the exchange is closed afterwards. The
// bridge answers an undecodable request the same way
// (bridge.replyDecodeError); review II, R2-P6-par-0701.
//
// With a tracer the served Read, Write or Invoke is a server span
// ([served]); a TimedRequest's is the span of the Write or Invoke it
// announces.
func (s *Server) handle(ctx context.Context, x *exchange.Exchange, first *exchange.Message) {
	defer x.Close()
	if s.handsOver(first.Opcode) {
		// The role's server answers it, a request that does not decode
		// included, under a span of its own.
		if err := s.cfg.Serve(ctx, x, first.Opcode, first.Payload); err != nil {
			s.log.DebugContext(ctx, "matter.controller.interaction.server.serve", slog.Int("opcode", int(first.Opcode)), slog.Any("err", err))
		}
		return
	}
	tr := served{ctx: ctx}
	defer tr.abandon()
	status := s.serve(ctx, x, first, false, &tr)
	if status != contract.StatusSuccess {
		s.sendStatus(tr.ctx, x, status, &tr) //nolint:contextcheck // ctx with the request span's values over it (concept v16 T2)
	}
	tr.end(status)
}

// served is the span of one request the server serves — matter.im.read,
// .write or .invoke, a server span (concept v16 §E) — begun once the
// request's opcode is known, and the context the request runs under.
type served struct {
	ctx context.Context
	sp  tracing.Span
	// sendErr is the first send of the answer that failed: the node could
	// not serve.
	sendErr error
	// ended marks the span ended by [served.end]; [served.abandon] ends it
	// otherwise.
	ended bool
}

// abandon ends a span [served.end] did not — the handling panicked — as
// failed; deferred by [Server.handle], it recovers nothing.
func (t *served) abandon() {
	if t.ended || !t.sp.Active() {
		return
	}
	t.ended = true
	t.sp.Fail(tracing.ErrPanicked)
	t.sp.End()
}

// begin begins the span name of the request on x and returns the
// context the request runs under.
func (t *served) begin(ctx context.Context, x *exchange.Exchange, name string) context.Context {
	t.ctx, t.sp = exchangeTracer(x).Start(ctx, name, contract.SpanServer)
	traceExchange(t.sp, x)
	return t.ctx
}

// sendFailed records a failed send of the answer.
func (t *served) sendFailed(err error) {
	if t != nil && t.sendErr == nil {
		t.sendErr = err
	}
}

// end ends the span with the status the request was answered with: a
// failure when the answer could not be sent or the status is one by
// which the node could not serve; any other status is the requester's
// (concept v16 §E, the server rule).
func (t *served) end(status contract.Status) {
	if t.ended || !t.sp.Active() {
		return
	}
	t.ended = true
	traceStatus(t.sp, status)
	switch {
	case t.sendErr != nil:
		t.sp.Fail(t.sendErr)
	case failsServer(status):
		t.sp.Fail(contract.StatusError{Status: status})
	}
	t.sp.End()
}

// serve dispatches one request message. timed says the message arrived
// inside a timed interaction this exchange opened. A non-Success result is
// the StatusResponse the caller sends. tr takes the request's span.
func (s *Server) serve(ctx context.Context, x *exchange.Exchange, msg *exchange.Message, timed bool, tr *served) contract.Status {
	dec := tlv.NewDecoder(msg.Payload)
	switch msg.Opcode {
	case im.OpcodeReadRequest:
		ctx = tr.begin(ctx, x, contract.SpanIMRead)
		req, err := im.UnmarshalReadRequestTLV(dec)
		if err != nil {
			s.log.DebugContext(ctx, "matter.controller.interaction.server.read_decode", slog.Any("err", err))
			return decodeFailure(err)
		}
		if tr.sp.Recording() {
			tr.sp.SetAttributes(
				slog.Int(contract.TracePaths, len(req.AttributeRequests)+len(req.EventRequests)),
				slog.Bool(contract.TraceFabricFiltered, req.FabricFiltered),
			)
		}
		return s.read(ctx, x, req, tr)
	case im.OpcodeWriteRequest:
		ctx = tr.begin(ctx, x, contract.SpanIMWrite)
		req, err := im.UnmarshalWriteRequestTLV(dec, s.cfg.ValueReader)
		if err != nil {
			s.log.DebugContext(ctx, "matter.controller.interaction.server.write_decode", slog.Any("err", err))
			return decodeFailureOf(msg.Payload, err)
		}
		if tr.sp.Recording() {
			tr.sp.SetAttributes(
				slog.Int(contract.TracePaths, len(req.Writes)),
				slog.Bool(contract.TraceTimed, timed),
				slog.Bool(contract.TraceSuppressResponse, req.SuppressResponse),
			)
		}
		return s.write(ctx, x, req, timed, tr)
	case im.OpcodeInvokeRequest:
		ctx = tr.begin(ctx, x, contract.SpanIMInvoke)
		req, err := im.UnmarshalInvokeRequestTLV(dec, s.cfg.FieldsReader)
		if err != nil {
			s.log.DebugContext(ctx, "matter.controller.interaction.server.invoke_decode", slog.Any("err", err))
			return decodeFailureOf(msg.Payload, err)
		}
		if tr.sp.Recording() {
			tr.sp.SetAttributes(
				slog.Int(contract.TracePaths, len(req.Invokes)),
				slog.Bool(contract.TraceTimed, timed),
				slog.Bool(contract.TraceSuppressResponse, req.SuppressResponse),
			)
		}
		return s.invoke(ctx, x, req, timed, tr)
	case im.OpcodeTimedRequest:
		req, err := im.UnmarshalTimedRequestTLV(dec)
		if err != nil {
			s.log.DebugContext(ctx, "matter.controller.interaction.server.timed_decode", slog.Any("err", err))
			return decodeFailure(err)
		}
		return s.timedInteraction(ctx, x, req, tr)
	}
	return contract.StatusInvalidAction
}

// decodeFailure is the status a request that does not decode is answered
// with: the one its error carries ([im.StatusCodeError]), FAILURE
// otherwise ([Server.handle]).
func decodeFailure(err error) contract.Status {
	var sce im.StatusCodeError
	if errors.As(err, &sce) {
		return sce.MatterStatusCode()
	}
	return contract.StatusFailure
}

// decodeFailureOf is [decodeFailure] for a Write or Invoke request, whose
// SuppressResponse is read from payload on its own
// ([im.SuppressResponseOf]): a suppressed request is answered with nothing
// (Success: [Server.handle] sends no status).
func decodeFailureOf(payload []byte, err error) contract.Status {
	if im.SuppressResponseOf(payload) {
		return contract.StatusSuccess
	}
	return decodeFailure(err)
}

// dispatcher is the dispatcher a request is served by
// ([ServerConfig].Dispatch, else Dispatcher); nil when the role has no tree.
func (s *Server) dispatcher() im.Dispatcher {
	if s.cfg.Dispatch != nil {
		return s.cfg.Dispatch()
	}
	return s.cfg.Dispatcher
}

// requestSubject is the subject a served request acts for, as the
// device-side bridge states it (bridge/receive_dispatch.go): only a CASE
// session reaches it (HandleExchange refuses any other), so the CASE auth
// mode with the session's fabric, peer node and CATs; our node id on the
// session's fabric, so a path that names another node is answered as the
// device side answers it (UnsupportedNode for a concrete path, nothing for
// a wildcard; review II, R2-P3-ctl-dev-03; matter.js
// AttributeReadResponse.ts:160-162 and :205-208 at effbe2151); the
// session's largest payload; whether the session carries Large Messages —
// exactly when it is bound to a TCP channel; and the request's
// FabricFiltered flag and timed interaction.
func requestSubject(x *exchange.Exchange, fabricFiltered, timed bool) contract.Subject {
	sess := x.Session()
	return contract.Subject{
		AuthMode:       datatype.AuthModeCASE,
		Fabric:         sess.FabricIndex(),
		NodeID:         sess.PeerNodeID(),
		CATs:           sess.CaseAuthenticatedTags(),
		LocalNodeID:    sess.NodeID(),
		FabricFiltered: fabricFiltered,
		Timed:          timed,
		LargeMessage:   sess.Transport() == route.TransportTCP,
		MaxPayload:     sess.MaxPayloadSize(),
	}
}

// requestContext is the context a served request runs under: the
// wildcard-read qualities when configured and the role's own facts of the
// session ([ServerConfig.RequestContext]).
func (s *Server) requestContext(ctx context.Context, x *exchange.Exchange) context.Context {
	sess := x.Session()
	if s.cfg.Qualities != nil {
		ctx = im.WithElementQualities(ctx, s.cfg.Qualities)
	}
	if s.cfg.RequestContext != nil {
		ctx = s.cfg.RequestContext(ctx, sess)
	}
	return ctx
}

// read is InteractionServer.handleReadRequest (InteractionServer.ts:335-390):
// the paths validated (a wildcard cluster is InvalidAction, :133), the
// report generated and sent as sendDataReport sends it
// (InteractionMessenger.ts:484-811 at effbe2151): chunk by chunk in the session's
// payload size, every chunk but the last answered by the peer's
// StatusResponse before the next is generated — the reports pulled from
// [im.NewReadReports] through the chunker the device side uses
// ([reportchunk.Chunker]; review II, decision 44, R2-P5-write-08). The
// served endpoints log no events, so an event request reports none.
func (s *Server) read(ctx context.Context, x *exchange.Exchange, req im.ReadRequest, tr *served) contract.Status {
	if status := im.ValidateReadPaths(req.AttributeRequests, req.EventRequests); status != contract.StatusSuccess {
		return status
	}
	d := s.dispatcher()
	if d == nil {
		return contract.StatusFailure
	}
	rctx := s.requestContext(ctx, x)
	budget := x.Session().MaxPayloadSize()
	write := reportchunk.Writer(s.cfg.ValueWriter)
	chunker := reportchunk.New(im.ReportData{SuppressResponse: true}, budget, budget, write, reportchunk.Reads(im.NewReadReports(rctx, d, requestSubject(x, req.FabricFiltered, false), req)), nil, s.encodeFailed)
	for {
		chunk, ok, err := chunker.Next()
		if err == nil && !ok {
			return contract.StatusSuccess
		}
		var body []byte
		if err == nil {
			body, err = reportchunk.Encode(chunk, write)
		}
		if err != nil {
			s.log.DebugContext(rctx, "matter.controller.interaction.server.report_encode", slog.Any("err", err))
			return contract.StatusFailure
		}
		last := !chunk.MoreChunkedMessages
		if err := x.Send(ctx, im.OpcodeReportData, body, exchange.SendOptions{ExpectAckOnly: last}); err != nil {
			s.log.DebugContext(rctx, "matter.controller.interaction.server.report_send", slog.Any("err", err))
			tr.sendFailed(err)
			return contract.StatusSuccess
		}
		if last || !s.awaitChunkStatus(ctx, x) {
			return contract.StatusSuccess
		}
	}
}

// awaitChunkStatus reads the StatusResponse a peer owes for a chunk that
// announced more (`sendAndResetReport`, InteractionMessenger.ts:523-530 at
// effbe2151: each chunk goes out through `sendDataReportMessage`, which
// reads the status, :813-860); a status other than Success, or anything
// else, ends the report.
func (s *Server) awaitChunkStatus(ctx context.Context, x *exchange.Exchange) bool {
	msg, err := x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil || msg.Opcode != im.OpcodeStatusResponse {
		return false
	}
	st, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(msg.Payload))
	return err == nil && st.Status == contract.StatusSuccess
}

// write is InteractionServer.handleWriteRequest (InteractionServer.ts:392-611
// at effbe2151): the timed flag must match the exchange's timed interaction
// (TimedRequestMismatch, :436-441), then the writes run and the response goes
// back unless suppressed. An interaction that ended at a data element
// ([im.WriteResponse.Status]) is answered with that status in a
// StatusResponse instead, unless suppressed: matter.js throws it out of
// AttributeWriteResponse.process
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:62-96) and the
// messenger answers it
// (packages/protocol/src/interaction/InteractionMessenger.ts:472-474), sending
// no status for a request that suppressed its response (:331-336).
//
// A chunked write (MoreChunkedMessages) is refused whole with FAILURE
// before any of it is applied: this server answers one WriteRequest per
// exchange and would apply the first chunk alone — an ACL replace would
// leave the list at its first chunk. It fails closed until ADR 0032's
// single session layer serves these sessions with the bridge's server
// (review II, decision 242; F-effbe2151-6).
func (s *Server) write(ctx context.Context, x *exchange.Exchange, req im.WriteRequest, timed bool, tr *served) contract.Status {
	if req.TimedRequest != timed {
		return contract.StatusTimedRequestMismatch
	}
	if req.MoreChunkedMessages {
		return contract.StatusFailure
	}
	d := s.dispatcher()
	if d == nil {
		return contract.StatusFailure
	}
	wctx := s.requestContext(ctx, x)
	resp := im.HandleWrite(wctx, d, requestSubject(x, false, timed), req).Response
	if !resp.Status.IsSuccess() && !req.SuppressResponse {
		return resp.Status
	}
	if req.SuppressResponse {
		return contract.StatusSuccess
	}
	enc := tlv.NewEncoder()
	resp.MarshalTLV(enc)
	body, err := enc.Bytes()
	if err != nil {
		return contract.StatusFailure
	}
	if err := x.Send(ctx, im.OpcodeWriteResponse, body, exchange.SendOptions{ExpectAckOnly: true}); err != nil {
		s.log.DebugContext(wctx, "matter.controller.interaction.server.write_send", slog.Any("err", err))
		tr.sendFailed(err)
	}
	return contract.StatusSuccess
}

// invoke is InteractionServer.handleInvokeRequest (InteractionServer.ts:975-1205):
// the timed flag must match the exchange's timed interaction
// (TimedRequestMismatch, :1004-1008), the batch is bounded by
// maxPathsPerInvoke (InvalidAction, :1022-1027), the invokes run, each
// response names its own command, and the response goes back in chunks of
// the session's payload size unless suppressed; a response alone in its
// message may exceed it ([reportchunk.SplitInvoke]).
func (s *Server) invoke(ctx context.Context, x *exchange.Exchange, req im.InvokeRequest, timed bool, tr *served) contract.Status {
	if req.TimedRequest != timed {
		return contract.StatusTimedRequestMismatch
	}
	if status := im.ValidateInvokeBatch(req, s.cfg.MaxPathsPerInvoke); status != contract.StatusSuccess {
		return status
	}
	ictx := s.requestContext(ctx, x)
	after := &im.AfterResponse{}
	defer after.Run()
	ictx = im.WithAfterResponse(ictx, after)
	d := s.dispatcher()
	if d == nil {
		return contract.StatusFailure
	}
	resp := im.HandleInvokeRequest(ictx, d, requestSubject(x, false, timed), req)
	for i := range resp.Responses {
		wire.ResponseCommandOf(&resp.Responses[i])
	}
	if req.SuppressResponse {
		return contract.StatusSuccess
	}
	// Every response is resolved once, in isolation: one that cannot be
	// encoded answers FAILURE for its command (#625).
	resp = reportchunk.ResolveInvoke(req, resp, s.cfg.FieldsWriter, s.invokeEncodeFailed)
	write := reportchunk.CommandWriter(s.cfg.FieldsWriter)
	budget := x.Session().MaxPayloadSize()
	hardCap := budget
	if x.Session().Channel() == nil {
		hardCap = reportchunk.UDPHardCap
	}
	chunks, err := reportchunk.SplitInvoke(resp, budget, hardCap, write)
	if err != nil {
		s.log.DebugContext(ictx, "matter.controller.interaction.server.invoke_encode", slog.Any("err", err))
		return contract.StatusFailure
	}
	for i, chunk := range chunks {
		last := i == len(chunks)-1
		enc := tlv.NewEncoder()
		chunk.MarshalTLV(enc, write)
		body, err := enc.Bytes()
		if err != nil {
			s.log.DebugContext(ictx, "matter.controller.interaction.server.invoke_encode", slog.Any("err", err))
			return contract.StatusFailure
		}
		if err := x.Send(ctx, im.OpcodeInvokeResponse, body, exchange.SendOptions{ExpectAckOnly: last}); err != nil {
			s.log.DebugContext(ictx, "matter.controller.interaction.server.invoke_send", slog.Any("err", err))
			tr.sendFailed(err)
			return contract.StatusSuccess
		}
		if !last && !s.awaitChunkStatus(ctx, x) {
			return contract.StatusSuccess
		}
	}
	return contract.StatusSuccess
}

// timedInteraction is handleTimedRequest as the messenger runs it
// (InteractionMessenger.ts:414-428 at effbe2151): the request is answered
// Success and the exchange waits for the write or invoke it announces, which
// must arrive before the timeout — a message after it is answered Timeout, as
// an expired timed interaction is (InteractionServer.ts:999-1002) — and
// must carry the timed flag (:1004-1009, checked by invoke and write).
func (s *Server) timedInteraction(ctx context.Context, x *exchange.Exchange, req im.TimedRequest, tr *served) contract.Status {
	s.sendStatus(ctx, x, contract.StatusSuccess, nil)
	window := time.Duration(req.TimeoutMs) * time.Millisecond
	deadline := s.clk.Now().Add(window)
	msg, err := x.Next(ctx, exchange.ReceiveOptions{Timeout: window})
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.log.DebugContext(ctx, "matter.controller.interaction.server.timed_wait", slog.Any("err", err))
		}
		return contract.StatusSuccess
	}
	if s.clk.Now().After(deadline) {
		return contract.StatusTimeout
	}
	switch msg.Opcode {
	case im.OpcodeWriteRequest, im.OpcodeInvokeRequest:
		return s.serve(ctx, x, msg, true, tr)
	}
	return contract.StatusInvalidAction
}

// sendStatus sends a StatusResponse; a failed send is recorded on tr, nil
// for one that answers no traced request.
func (s *Server) sendStatus(ctx context.Context, x *exchange.Exchange, status contract.Status, tr *served) {
	enc := tlv.NewEncoder()
	im.StatusResponse{Status: status}.MarshalTLV(enc)
	body, err := enc.Bytes()
	if err != nil {
		return
	}
	if err := x.Send(ctx, im.OpcodeStatusResponse, body, exchange.SendOptions{ExpectAckOnly: true}); err != nil {
		s.log.DebugContext(ctx, "matter.controller.interaction.server.status_send", slog.Any("err", err))
		tr.sendFailed(err)
	}
}

// encodeFailed logs a value the chunker could not encode: its path answers
// FAILURE and the rest of the read goes out ([reportchunk.EncodeFailure];
// #625). The error at ERROR, a panic's stack at DEBUG ([s.logEncodeFailure]).
func (s *Server) encodeFailed(f reportchunk.EncodeFailure) {
	if f.IsEvent {
		s.logEncodeFailure("matter.controller.interaction.server.encode_failed", f.Err,
			slog.Int("endpoint", int(f.EventPath.Endpoint)),
			slog.Uint64("cluster", uint64(f.EventPath.Cluster)),
			slog.Uint64("event", uint64(f.EventPath.Event)))
		return
	}
	s.logEncodeFailure("matter.controller.interaction.server.encode_failed", f.Err,
		slog.Int("endpoint", int(f.AttributePath.Endpoint)),
		slog.Uint64("cluster", uint64(f.AttributePath.Cluster)),
		slog.Uint64("attribute", uint64(f.AttributePath.Attribute)))
}

// logEncodeFailure logs the path and the error at ERROR and, for a panic,
// its stack at DEBUG: a value that fails on every read puts no stack into
// the log at the default level, and the error names a panic value's type,
// never the value ([valueenc.PanicError]).
func (s *Server) logEncodeFailure(msg string, err error, path ...slog.Attr) {
	args := make([]any, 0, len(path)+1)
	for _, a := range path {
		args = append(args, a)
	}
	s.log.Error(msg, append(args, slog.Any("err", err))...)
	if stack := valueenc.PanicStack(err); stack != nil {
		s.log.Debug(msg, append(args[:len(path):len(path)], slog.String("stack", string(stack)))...)
	}
}

// invokeEncodeFailed logs a command response that could not be encoded:
// the command answers FAILURE ([reportchunk.ResolveInvoke]; #625).
func (s *Server) invokeEncodeFailed(f reportchunk.InvokeFailure) {
	s.logEncodeFailure("matter.controller.interaction.server.invoke_encode_failed", f.Err,
		slog.Int("endpoint", int(f.Path.Endpoint)),
		slog.Uint64("cluster", uint64(f.Path.Cluster)),
		slog.Uint64("command", uint64(f.Path.Command)))
}
