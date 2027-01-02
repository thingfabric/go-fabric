// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/interactionseam"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// InvokeOptions configures [Interaction.Invoke] — the options of matter.js
// Invoke.Definition and ClientInvoke a client sets.
type InvokeOptions struct {
	// ExpectedProcessingTime is the peer's processing time of the command;
	// 0 is the default (ClientInteraction.ts:538-546).
	ExpectedProcessingTime time.Duration
	// ExtendedFailSafeTimeout is useExtendedFailSafeMessageResponseTimeout:
	// without an ExpectedProcessingTime the command's processing time is
	// [DefaultMinimumResponseTimeoutWithFailsafe]
	// (ClientInteraction.ts:538-546 at 2fc8945be).
	ExtendedFailSafeTimeout bool
	// Timed sends a TimedRequest first (ClientInteraction.ts:510-512) and marks the invoke as
	// timed. A command [schema.VersionProfile.IsTimedInvoke] names is timed without it
	// (Invoke.ts:140-143).
	Timed bool
	// TimedOff sends the invoke untimed even when a command's model is
	// timed-required — matter.js `options.timed === false`, which Invoke()
	// respects "even if we know it better" (Invoke.ts:140-143); a
	// TimedTimeout still makes it timed (`timedRequest`, :118). The command
	// joins a batch as any other. A test of the device's
	// NEEDS_TIMED_INTERACTION answer needs it.
	TimedOff bool
	// TimedTimeout is the TimedRequest's timeout; 0 is
	// [DefaultTimedRequestTimeout] (ClientInteraction.ts:511). A negative one
	// makes a timed invoke fail with [ErrMalformedRequest].
	TimedTimeout time.Duration
	// SuppressResponse asks the peer for no InvokeResponse: the send
	// expects an acknowledgement only and Invoke returns the zero Result.
	SuppressResponse bool
	// OmitFalseFlags leaves a false SuppressResponse and TimedRequest out of
	// the InvokeRequest, whatever the revisions; without it they are left
	// out only when this node and the peer are both at Interaction Model
	// revision 14 or later ([im.RequestFlagsForSending]). A command with the option goes
	// on its own, never in a batch. Mirrors matter.js
	// RequestFlagsOptions.omitFalseFlags
	// (packages/protocol/src/action/client/RequestFlagsOptions.ts:10-22 at
	// 2fc8945be) on ClientInvoke (Invoke.ts:65) and its batch key
	// (ClientInteraction.ts:223).
	OmitFalseFlags bool
	// BatchDuration is how long a single command waits for others to
	// share its InvokeRequest — matter.js Invoke.batchDuration
	// (packages/protocol/src/action/request/Invoke.ts:51 at 2fc8945be);
	// 0 is matter.js's default, Instant (ClientInteraction.ts:806): the
	// commands invoked concurrently. A queued batch flushes at the
	// earliest deadline of its commands. Only [Interaction.Invoke] batches.
	BatchDuration time.Duration
	// NoBatch sends the command on its own — batchDuration false
	// (ClientInteraction.ts:214).
	NoBatch bool
	// InteractionModelRevision is the InvokeRequest's
	// InteractionModelRevision — matter.js Invoke.Definition
	// .interactionModelRevision (packages/protocol/src/action/request/Invoke.ts:181
	// at 2fc8945be); 0 is our own, the Matter version's.
	// Any other revision sends the command on its own, as the batch
	// request carries the default (ClientInteraction.ts:215-217).
	InteractionModelRevision datatype.InteractionModelRevision
	// DelayReportData asks the peer to report late what the commands change
	// to those who subscribed to their endpoints — matter.js
	// Invoke.Definition.delayReportData (Invoke.ts:192-195), written under
	// the InvokeRequest's tag 3; nil sends none. A command that carries one
	// goes on its own (ClientInteraction.ts:222). matter.js refuses it
	// unless the delay-report-data forward feature is on (Invoke.ts:113-117);
	// this module has no such switch (BD-Matter-DelayReportData).
	DelayReportData *im.DelayReportData
	// ResponseArrived is called with each entry of each InvokeResponse the
	// invoke's exchange queues, in arrival order, as the [Result] Invoke
	// returns, just before Invoke can read the message
	// ([exchange.Exchange.SetQueueNotifier]): a caller that must act on the
	// response at its arrival — before the handler of a message the peer
	// sends after it runs — learns it here. A message that does not decode
	// is skipped; Invoke reports it. It runs on the receive path: it must
	// not block and must not call back into the node, the exchange or the
	// manager synchronously. A command that sets it goes on its own, never
	// in a batch; an InvokeBatch split over several exchanges calls it
	// from each exchange's receive path, so concurrently. Go only:
	// matter.js's runtime finishes a response's continuation before it
	// decodes the next datagram, so it needs no such hook (issue 464).
	// ctx is the invoke's context without its cancellation: the response
	// arrived, so the caller's deadline no longer governs what fn does
	// with it.
	ResponseArrived func(ctx context.Context, r Result)
	// ClientRequest names the invoke exchange's network profile and margin.
	ClientRequest
}

// Result is the peer's answer to the command — the "cmd-response" or
// "cmd-status" entry of matter.js's decoded invoke result.
type Result struct {
	// Command is the response command id; HasFields reports whether the
	// answer carried a response command, Fields its fields.
	Command   datatype.CommandID
	HasFields bool
	Fields    spec.Node
	// Status is the command's status: Success with fields, or the
	// CommandStatusIB's.
	Status contract.Status
	// ClusterStatus is the cluster-specific status, nil when absent.
	ClusterStatus *uint8
	// Path is the path of the entry that answered, as the peer stated it
	// — an entry that names no endpoint reads as endpoint 0 ([im]
	// responsePath): for a response command its endpoint, cluster and response command
	// id, for a status the command's endpoint, cluster and command id. The
	// answer is matched to its command by position, or by CommandRef in a
	// batch, never by this path, so a caller that must know the answer is
	// the command's own compares it with the request's. connectedhomeip
	// hands the response's path to its caller
	// (src/app/CommandSender.cpp:526-530 at 043d5633), as matter.js copies
	// it into its result (ClientInteraction.ts:596-600 at 2fc8945be).
	Path im.ConcreteCommandPath
	// Received is set when the peer answered the command, with a status or
	// with a response command. It is clear on the
	// [contract.StatusNoCommandResponse] of a command the peer left
	// unanswered, which this side makes. Mirrors matter.js
	// packages/protocol/src/action/client/ClientInteraction.ts:623-634
	// at 2fc8945be (received beside clusterStatus on the peer's status) and
	// :656-666 (none beside its own NoCommandResponse); a response command,
	// which carries no status there, is the peer's too.
	Received bool
	// Err is set on a Result of [Interaction.InvokeBatch] whose command
	// went in a batch that failed: the batch's error, and no answer — its
	// Status and fields mean nothing.
	Err error
}

// Invoke invokes one command on endpoint ep of the peer and returns the
// peer's answer; a status other than Success is a *StatusError. req is the
// request — a generated <Command>Request, or a [spec.CustomRequest] — and
// names the cluster and the command; the path is derived from it and ep
// ([CommandRequest.Path]), so path and payload cannot disagree. A nil req
// is [ErrNoCommands], and one whose fields hold a character string with U+001F is
// [im.ErrUnencodableValue] before anything is sent ([spec.CheckRequest]).
// Mirrors matter.js ClientInteraction.#invokeSingle
// (ClientInteraction.ts:506-672) with InteractionClientMessenger
// .sendInvokeCommand (interaction/InteractionMessenger.ts:1275-1323) at
// 2fc8945be:
//
//   - a timed invoke first sends a TimedRequest and waits for its Success
//     StatusResponse (ClientInteraction.ts:510-512,
//     InteractionMessenger.ts:1553-1565);
//   - the single command goes without a commandRef (ClientInteraction.ts:529-536);
//   - the processing time is ExpectedProcessingTime, else 30 s with the
//     extended failsafe timeout, else the exchange's default
//     (ClientInteraction.ts:538-546), for the send's final wait and the wait for the response;
//   - a chunked InvokeResponse is acknowledged with a StatusResponse
//     Success after every chunk with more to come and its entries are
//     accumulated (InteractionMessenger.ts:1293-1320);
//   - the first entry is the answer, as the flow's #invokeCommand reads it
//     through InvokeResult.responseOfSingleCommand
//     (ControllerCommissioningFlow.ts:541-547, AdministratorCommands.ts:27-36,
//     action/response/InvokeResult.ts:56-72): a CommandStatusIB other than
//     Success is a *StatusError.
//
// A single command for an endpoint other than 0 without per-request
// options joins the batch of its network when the peer's MaxPathsPerInvoke
// is above 1: the commands invoked within [InvokeOptions.BatchDuration]
// go as one InvokeRequest (see invokeBatched). The order on the wire can
// then differ from the call order (ClientInteraction.ts:712-723).
//
// Errors of the exchange layer pass through unchanged.
//
// With a tracer the invoke is a matter.im.invoke client span; a batched
// one leaves the exchange's attributes off, as its exchange carries other
// callers' commands too.
func (c *Interaction) Invoke(ctx context.Context, ep datatype.EndpointNumber, req spec.RequestPayload, opts InvokeOptions) (_ Result, err error) {
	ctx, sp := c.trace().Start(ctx, contract.SpanIMInvoke, contract.SpanClient)
	defer func() { endClient(sp, err) }()
	if req == nil {
		return Result{}, ErrNoCommands
	}
	if err := spec.CheckRequest(req); err != nil {
		return Result{}, err
	}
	cmd := CommandRequest{Endpoint: ep, Request: req}
	path := cmd.Path()
	opts = opts.inferLargeMessage(c.PeerVersion(), path)
	if sp.Recording() {
		sp.SetAttributes(
			slog.Int(contract.TracePaths, 1),
			slog.Bool(contract.TraceSuppressResponse, opts.SuppressResponse),
		)
		traceCommandPath(sp, path)
	}
	// Batching buys nothing when the peer takes one path per invoke
	// (ClientInteraction.ts:731-739).
	if c.maxPathsPerInvoke() > 1 && batchable(c.PeerVersion(), path, opts, c.provider.Manager().InteractionModelRevision()) {
		res, answered, err := c.invokeBatched(ctx, cmd, opts)
		switch {
		case err != nil:
			return Result{}, err
		case !answered:
			return Result{}, ErrNoResponse
		case res.Status != contract.StatusSuccess:
			return res, &StatusError{Status: res.Status, ClusterStatus: res.ClusterStatus, Received: res.Received}
		}
		return res, nil
	}
	entries, err := c.exchangeInvoke(ctx, sp, []im.CommandInvocation{{Path: path, Fields: req}}, opts)
	if err != nil || opts.SuppressResponse {
		return Result{}, err
	}
	if len(entries) == 0 {
		return Result{}, ErrNoResponse
	}
	res := resultOf(entries[0])
	if res.Status != contract.StatusSuccess {
		return res, &StatusError{Status: res.Status, ClusterStatus: res.ClusterStatus, Received: res.Received}
	}
	return res, nil
}

// inferLargeMessage returns opts with LargeMessage set when the caller left
// it nil and any of paths names a request command carrying the matter.js
// Large Message quality ("L", [schema.VersionProfile.CommandLargeMessage]). An explicit
// value — false included — stands. opts is a copy and the caller's
// LargeMessage pointer is never written through, so the caller's options
// stay as they were.
//
// Mirrors matter.js ClientInteraction.invoke (ClientInteraction.ts:726-729
// at 2fc8945be, which copies the request too) with inferLargeMessage
// (ClientInteraction.ts:130-146), which probes each command's schema for
// effectiveQuality.largeMessage. matter.js skips a legacy command request,
// which carries no model; here every command is named by its path, and a
// path the snapshot does not model (a custom cluster) infers nothing.
func (o InvokeOptions) inferLargeMessage(peer *schema.VersionProfile, paths ...im.ConcreteCommandPath) InvokeOptions {
	if o.LargeMessage != nil {
		return o
	}
	for _, p := range paths {
		if commandModel(peer, p.Cluster, p.Command).CommandLargeMessage(p.Cluster, p.Command) {
			large := true
			o.LargeMessage = &large
			return o
		}
	}
	return o
}

// timedFor reports whether an invoke of invokes with o is timed: the
// caller asked for it (Timed or a TimedTimeout), or any command is
// timed-required in the snapshot ([schema.VersionProfile.IsTimedInvoke]) — matter.js
// Invoke.ts:118, :140-143, :229. A path the snapshot does not model (a
// custom cluster) infers nothing.
func (o InvokeOptions) timedFor(peer *schema.VersionProfile, invokes ...im.CommandInvocation) bool {
	if o.TimedOff {
		return o.TimedTimeout > 0
	}
	if o.Timed || o.TimedTimeout > 0 {
		return true
	}
	for _, inv := range invokes {
		if commandModel(peer, inv.Path.ClusterID(), inv.Path.CommandID()).IsTimedInvoke(inv.Path.ClusterID(), inv.Path.CommandID()) {
			return true
		}
	}
	return false
}

// exchangeInvoke sends one InvokeRequest of invokes on a fresh exchange —
// the TimedRequest first for a timed invoke, the commands with their
// fields (each invocation's Fields a spec.Encodable, nil for an empty
// payload) — and returns the entries of every InvokeResponse chunk, none
// for a suppressed response. It is the exchange of [Interaction.Invoke]
// and of each batch of [Interaction.InvokeBatch]: matter.js
// ClientInteraction.#invokeSingle (ClientInteraction.ts:506-672 at
// 2fc8945be) up to the decoding of its entries.
//
// sp is the span of the request the exchange serves alone, which takes
// the exchange's attributes and the timed flag; the zero Span for an
// exchange shared or one of several.
func (c *Interaction) exchangeInvoke(ctx context.Context, sp tracing.Span, invokes []im.CommandInvocation, opts InvokeOptions) ([]im.InvokeResponseEntry, error) {
	m, ctx, err := c.begin(ctx, opts.exchangeOptions())
	if err != nil {
		return nil, err
	}
	defer m.close()
	traceExchange(sp, m.x)
	if arrived := opts.ResponseArrived; arrived != nil {
		arrivedCtx := context.WithoutCancel(ctx)
		m.x.SetQueueNotifier(func(msg *exchange.Message) {
			if msg.ProtocolID != im.InteractionModelProtocolID || msg.Opcode != im.OpcodeInvokeResponse {
				return
			}
			resp, err := im.UnmarshalInvokeResponseTLV(tlv.NewDecoder(msg.Payload), readFields(spec.DefinitionsOf(c.PeerVersion())))
			if err != nil {
				return // the read below reports it
			}
			for _, e := range resp.Responses {
				arrived(arrivedCtx, resultOf(e))
			}
		})
		// Runs before m.close: no arrival is heard once Invoke returns,
		// though one already being delivered may still finish.
		defer m.x.SetQueueNotifier(nil)
	}
	// A timeout alone marks the invoke timed, as a write's does, and so
	// does a command whose model carries the timed quality. Mirrors
	// matter.js packages/protocol/src/action/request/Invoke.ts:118
	// (timedRequest = !!options.timed || !!timeout) and :140-143
	// (timedRequest ||= !!cmdData.timed, cmdData.timed from
	// effectiveAccess.timed, :229).
	timed := opts.timedFor(c.PeerVersion(), invokes...)
	if sp.Recording() {
		sp.SetAttributes(slog.Bool(contract.TraceTimed, timed))
	}
	if timed {
		timeout := opts.TimedTimeout
		if timeout == 0 {
			timeout = DefaultTimedRequestTimeout
		}
		if err := m.timed(ctx, timeout); err != nil {
			return nil, err
		}
	}
	ept := opts.ExpectedProcessingTime
	if ept == 0 && opts.ExtendedFailSafeTimeout {
		ept = DefaultMinimumResponseTimeoutWithFailsafe
	}
	rev := opts.InteractionModelRevision
	if rev == 0 {
		rev = m.x.InteractionModelRevision()
	}
	enc := tlv.NewEncoder()
	// The flags go as the sender's rule says, decided before the send
	// (requestFlagsForSending, InteractionMessenger.ts:1279 at 2fc8945be).
	im.MarshalInvokeRequestTLVWith(enc, rev, im.InvokeRequest{
		SuppressResponse: opts.SuppressResponse, TimedRequest: timed, Invokes: invokes,
		DelayReportData: opts.DelayReportData,
	},
		func(e *tlv.Encoder, tag tlv.Tag, v any) {
			fields, _ := v.(spec.Encodable)
			if fields == nil {
				e.StartStruct(tag)
				_ = e.EndContainer()
				return
			}
			fields.EncodeTLV(e, tag)
		}, m.requestEncoding(opts.OmitFalseFlags))
	req, err := enc.Bytes()
	if err != nil {
		return nil, err
	}
	c.logInvokes(ctx, m.x, invokes)
	sent := interactionseam.InvokeSentOf(ctx)
	if opts.SuppressResponse {
		// A suppressed invoke expects an acknowledgement only; a message in
		// its place is tolerated unless it is a StatusResponse with an
		// error, and there is no result. Mirrors matter.js
		// packages/protocol/src/interaction/InteractionMessenger.ts:1279-1288
		// with requestWithSuppressedResponse (:1567-1591) and
		// packages/protocol/src/action/client/ClientInteraction.ts:547.
		err := m.x.Send(ctx, im.OpcodeInvokeRequest, req, exchange.SendOptions{ExpectAckOnly: true, ExpectedProcessingTime: ept, OnTransmitted: sent})
		var unexpected *exchange.UnexpectedMessageError
		if errors.As(err, &unexpected) {
			err = statusOf(unexpected.Message)
			c.logInvokeRefused(ctx, m.x, err)
		}
		return nil, err
	}
	if err := m.x.Send(ctx, im.OpcodeInvokeRequest, req, exchange.SendOptions{ExpectedProcessingTime: ept, OnTransmitted: sent}); err != nil {
		return nil, err
	}
	var entries []im.InvokeResponseEntry
	held := 0
	defer func() { releaseAssembly(m.x.Session(), held) }()
	for {
		msg, err := m.next(ctx, im.OpcodeInvokeResponse, ept)
		if err != nil {
			c.logInvokeRefused(ctx, m.x, err)
			return nil, err
		}
		resp, err := im.UnmarshalInvokeResponseTLV(tlv.NewDecoder(msg.Payload), readFields(spec.DefinitionsOf(c.PeerVersion())))
		if err != nil {
			return nil, fmt.Errorf("%w: InvokeResponse: %w", ErrUnexpectedMessage, err)
		}
		c.logInvokeResponses(ctx, m.x, resp)
		if err := m.holdChunk(ctx, &held, invokeCharge(msg.Payload, &resp)); err != nil {
			return nil, err
		}
		entries = append(entries, resp.Responses...)
		if !resp.MoreChunkedMessages {
			return entries, nil
		}
		if err := m.sendStatus(ctx, contract.StatusSuccess); err != nil {
			return nil, err
		}
	}
}

// resultOf is one entry of an InvokeResponse as a [Result]: the response
// command and its fields, or the status and cluster status.
func resultOf(e im.InvokeResponseEntry) Result {
	if e.IsStatus {
		res := Result{Status: e.Status.Status, Path: e.Path, Received: true}
		if e.Status.HasClusterStatus {
			cs := e.Status.ClusterStatus
			res.ClusterStatus = &cs
		}
		return res
	}
	res := Result{Command: e.Path.Command, Status: contract.StatusSuccess, Path: e.Path, Received: true}
	if n, ok := e.Response.(spec.Node); ok {
		res.HasFields, res.Fields = true, n
	}
	return res
}

// readFields keeps a response command's fields as a node tree, for the caller to
// decode, marked as the peer's ([spec.InResponse]): no decoder holds them to the
// model. A response without CommandFields, which reach a reader as an empty
// structure without a tag ([im.CommandFieldsReader]), is refused when the
// cluster's registered definition has the response command: it is no answer
// ([im.UnmarshalInvokeResponseTLV]). Without a definition it stands as the peer
// sent it. CommandFields that lack a mandatory field stand too: the typed decoder
// refuses them. Mirrors matter.js
// packages/protocol/src/action/client/ClientInteraction.ts:573-580 at 2fc8945be;
// its decodeTlv leaves a missing field undefined
// (packages/types/src/tlv/TlvObject.ts:205-251, decodeTlvInternalValue).
func readFields(defs *spec.Definitions) im.CommandFieldsReader {
	return func(path im.CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
		if !el.IsContainer {
			return spec.Received(spec.Node{El: el}, spec.InResponse), nil
		}
		n, err := spec.InResponse.ReadContainer(dec, el)
		if err != nil {
			return nil, err
		}
		if el.Tag.Kind == tlv.TagKindAnonymous {
			if def := defs.Cluster(path.ClusterID()); def != nil {
				if cmd := def.Command(path.CommandID(), spec.Response); cmd != nil {
					return nil, &spec.FieldError{Status: contract.StatusInvalidCommand, Msg: fmt.Sprintf("%s.%s: no CommandFields", def.Name, cmd.Name)}
				}
			}
		}
		return n, nil
	}
}

// timed sends a TimedRequest and waits for its Success — matter.js
// InteractionClientMessenger.sendTimedRequest
// (InteractionMessenger.ts:1553-1565, TlvTimedRequest: [0] timeout in
// milliseconds, [255] InteractionModelRevision).
//
// A negative timeout is [ErrMalformedRequest] before anything is sent: the
// TimedRequest's field is unsigned, and the conversion would wrap it to a
// window of about a minute. Every timed write and invoke comes through
// here.
func (m *messenger) timed(ctx context.Context, timeout time.Duration) error {
	if timeout < 0 {
		return fmt.Errorf("%w: TimedTimeout %v is negative", ErrMalformedRequest, timeout)
	}
	enc := tlv.NewEncoder()
	im.TimedRequest{TimeoutMs: uint16(min(timeout.Milliseconds(), 0xFFFF))}.MarshalTLV(enc, m.x.InteractionModelRevision()) //nolint:gosec // bounded to uint16
	req, err := enc.Bytes()
	if err != nil {
		return err
	}
	if err := m.send(ctx, im.OpcodeTimedRequest, req); err != nil {
		return err
	}
	_, err = m.next(ctx, im.OpcodeStatusResponse, 0)
	return err
}
