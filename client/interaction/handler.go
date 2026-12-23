// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/action/client/subscription/ClientSubscriptionHandler.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// Register installs the registry's handler of the reports peers push on
// mgr: the first message of every IM exchange a peer opens on a secure
// session reaches [Subscriptions.HandleExchange] — matter.js
// ClientSubscriptionHandler (requiresSecureSession, ClientSubscriptionHandler.ts:23-31)
// as Peers.#configureInteractionServer installs it into the node's
// InteractionServer through its clientHandler setter
// (packages/node/src/node/client/Peers.ts:576-596,
// packages/node/src/node/server/InteractionServer.ts:302-304 at effbe2151).
// A role that serves endpoints of its own installs a [Server] over the
// registry instead ([Server.Register]), which hands the reports on.
func (r *Subscriptions) Register(mgr *exchange.Manager) {
	mgr.SetProtocolHandler(im.InteractionModelProtocolID, r.HandleExchange)
}

// HandleExchange handles an IM exchange a peer opened with first. Mirrors
// matter.js ClientSubscriptionHandler (ClientSubscriptionHandler.ts:33-60,
// #handleExchange :62-160) at effbe2151:
//
//   - a first message other than a ReportData is not a client operation:
//     the registry serves no Interaction Model request ([Server] does), so
//     it is answered InvalidAction. That is go-fabric's own answer —
//     matter.js installs the handler only into an InteractionServer
//     (Peers.ts:594-595), which keeps every such message — with the
//     status InteractionServerMessenger gives a message type it does not
//     know (the `default` case of handleRequest,
//     InteractionMessenger.ts:429-433);
//   - while the registry is blocked a report is answered
//     InvalidSubscription (ClientSubscriptionHandler.ts:33-43);
//   - a report without a subscription id is answered InvalidSubscription
//     (:76-86), one for an unknown (peer, id) logged and answered
//     InvalidSubscription (:88-104);
//   - otherwise the subscription is reading and ReportStarted runs (:108-114);
//     an empty report is a keepalive — KeepaliveReceived, then the report's
//     acknowledgement, further chunks read over (:116-130); a report with
//     data is assembled and handed to Updated, a later chunk naming no or
//     another subscription answered InvalidSubscription and ending it
//     (:131-140, processReports from :170);
//   - whatever became of the report of a known subscription, its liveness
//     deadline restarts (:146-149).
//
// The chunks are acknowledged as readDataReports does
// (readDataReports, InteractionMessenger.ts:1038-1075).
func (r *Subscriptions) HandleExchange(x *exchange.Exchange, first *exchange.Message) {
	m := &messenger{x: x, maxReport: r.maxReport}
	ctx := r.readingCtx
	if first.Opcode != im.OpcodeReportData {
		r.log.DebugContext(ctx, "matter.controller.interaction.unsupported_message", slog.Int("opcode", int(first.Opcode)))
		r.sendStatus(ctx, m, contract.StatusInvalidAction)
		return
	}
	done, ok := r.beginReading()
	if !ok {
		r.sendStatus(ctx, m, contract.StatusInvalidSubscription)
		return
	}
	defer done()
	if err := r.handleReport(ctx, m, first); err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			r.log.DebugContext(ctx, "matter.controller.interaction.report_aborted")
			return
		}
		r.log.InfoContext(ctx, "matter.controller.interaction.report_failed", slog.Any("err", err))
	}
}

// sendStatus answers with a StatusResponse — messenger.sendInvalidSubscription
// (ClientSubscriptionHandler.ts:38, :81, :99 at effbe2151) and the
// InvalidAction answer.
func (r *Subscriptions) sendStatus(ctx context.Context, m *messenger, status contract.Status) {
	if err := m.sendStatus(context.WithoutCancel(ctx), status); err != nil {
		r.log.DebugContext(ctx, "matter.controller.interaction.status_failed", slog.Any("err", err))
	}
}

// handleReport is ClientSubscriptionHandler.#handleExchange
// (ClientSubscriptionHandler.ts:62-160 at effbe2151).
//
// An interrupted report — our status the peer never acknowledged, or a
// continuation chunk it never sent — is handed to the subscription once
// the report ends, unless the registry is blocked (shutdown); an
// interruption after a chunk (chunk-unacknowledged, chunk-missing), which
// ends the report, is no failure of it, whatever the error. Mirrors
// matter.js ClientSubscriptionHandler.ts:106 and :141-158 at effbe2151.
//
// With a tracer the report is a matter.im.report server span
// ([endReportSpan]; concept v16 §E).
func (r *Subscriptions) handleReport(ctx context.Context, m *messenger, first *exchange.Message) (err error) {
	ctx, sp := exchangeTracer(m.x).Start(ctx, contract.SpanIMReport, contract.SpanServer)
	// raw is the error before an interruption after a chunk is forgiven
	// below; the span judges it (registered first, the span ends last).
	var raw error
	var a *assembler
	defer func() { endReportSpan(sp, a, raw, err) }()
	traceExchange(sp, m.x)
	initial, err := decodeReport(first.Payload)
	if err != nil {
		return err
	}
	if sp.Recording() && initial.HasSubscription {
		sp.SetAttributes(slog.Uint64(contract.TraceSubscriptionID, uint64(initial.SubscriptionID)))
	}
	if !initial.HasSubscription {
		r.log.DebugContext(ctx, "matter.controller.interaction.report_without_subscription")
		r.sendStatus(ctx, m, contract.StatusInvalidSubscription)
		traceStatus(sp, contract.StatusInvalidSubscription)
		return nil
	}
	session := m.x.Session()
	peer := exchange.PeerAddress{FabricIndex: session.FabricIndex(), NodeID: session.PeerNodeID()}
	sub := r.getPeer(peer, initial.SubscriptionID)
	if sub == nil {
		r.log.InfoContext(ctx, "matter.controller.interaction.report_for_unknown_subscription", slog.Uint64("subscription_id", uint64(initial.SubscriptionID)))
		r.sendStatus(ctx, m, contract.StatusInvalidSubscription)
		traceStatus(sp, contract.StatusInvalidSubscription)
		return nil
	}
	reportNumber := sub.nextReportNumber()
	r.startReading(sub)
	defer func() {
		raw = err
		if err != nil && (m.reportInterruption == reportChunkUnacknowledged || m.reportInterruption == reportChunkMissing) {
			err = nil
		}
		r.endReading(sub)
		if interruption := m.reportInterruption; interruption != "" {
			if r.isBlocked() {
				r.log.DebugContext(ctx, "matter.controller.interaction.report_interrupted_during_shutdown",
					slog.Uint64("subscription_id", uint64(initial.SubscriptionID)), slog.String("interruption", string(interruption)))
			} else {
				sub.reportInterrupted(reportNumber, interruption)
			}
		}
	}()
	r.announceReport(session)
	if len(initial.Reports) == 0 && len(initial.EventReports) == 0 {
		if sub.request.KeepaliveReceived != nil {
			sub.request.KeepaliveReceived(r.BaseContext()) //nolint:contextcheck // the handler base, not the exchange's ctx (concept v15 §D, A6)
		}
		chunk := 0
		return readDataReports(ctx, r.log, m, initial, first.Payload, func(*im.ReportData) error {
			chunk++
			if chunk > 1 {
				r.log.WarnContext(ctx, "matter.controller.interaction.data_after_keepalive", slog.Uint64("subscription_id", uint64(initial.SubscriptionID)))
			}
			return nil
		})
	}
	a = newAssembler(r.log)
	a.report.Session = session
	return readDataReports(ctx, r.log, m, initial, first.Payload, func(rd *im.ReportData) error {
		if rd != initial && (!rd.HasSubscription || rd.SubscriptionID != initial.SubscriptionID) {
			r.log.DebugContext(ctx, "matter.controller.interaction.report_for_another_subscription", slog.Uint64("subscription_id", uint64(rd.SubscriptionID)))
			r.sendStatus(ctx, m, contract.StatusInvalidSubscription)
			traceStatus(sp, contract.StatusInvalidSubscription)
			return errStopReports
		}
		a.add(rd)
		if !rd.MoreChunkedMessages && sub.request.Updated != nil {
			// A failure of the consumer leaves the report unanswered and
			// ends its exchange — matter.js's subscription handler lets
			// updated's rejection out (ClientSubscriptionHandler.ts:132-133
			// at effbe2151).
			return sub.request.Updated(r.BaseContext(), a.report) //nolint:contextcheck // the handler base, not the exchange's ctx (concept v15 §D, A6)
		}
		return nil
	})
}

// endReportSpan ends a received report's server span: the counts of the
// report read (a keepalive's are none), and a failure when this node could
// not serve it — any error but one in the peer's own message (a report or
// a status it sent that did not decode, a StatusResponse in place of a
// chunk), a chunk interruption included, which the handler forgives as no
// failure of the report but which is the peer not answering (concept v16
// §E, the server rule). raw is the error before that forgiveness, err the
// one handleReport returns.
func endReportSpan(sp tracing.Span, a *assembler, raw, err error) {
	cause := raw
	if cause == nil {
		cause = err
	}
	if a != nil {
		traceReport(sp, a.report, a.chunks)
	}
	var se *StatusError
	if cause != nil && !errors.Is(cause, ErrUnexpectedMessage) && !errors.As(cause, &se) {
		sp.Fail(cause)
	}
	sp.End()
}

// traceStatus sets the status a server span's request was answered with.
func traceStatus(sp tracing.Span, status contract.Status) {
	if sp.Recording() {
		sp.SetAttributes(slog.String(contract.TraceStatus, status.String()))
	}
}

// announceReport runs ReportStarted; a panic in it is logged and
// contained, so a broken observer does not abort the report being read.
// Mirrors matter.js
// packages/protocol/src/action/client/subscription/ClientSubscriptions.ts:156-158
// (the Observable's error handler logs the observer's error).
//
//nolint:contextcheck // the callbacks get the handler base, not a caller's ctx (concept v15 §D, A6)
func (r *Subscriptions) announceReport(session *exchange.Session) {
	if r.reportStarted == nil {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			r.log.Warn("matter.controller.interaction.report_started_panic", slog.String("panic", fmt.Sprint(p)))
		}
	}()
	r.reportStarted(r.BaseContext(), session)
}

// beginReading tracks an in-flight report read or served request; it
// fails once the registry is blocked, the check and the tracking under one lock
// (ClientSubscriptionHandler.ts:35-46 at effbe2151: the isBlocked check, then
// beginReading).
func (r *Subscriptions) beginReading() (done func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.blocked {
		return nil, false
	}
	r.inFlight++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.inFlight--
		if r.inFlight == 0 && r.drained != nil {
			close(r.drained)
			r.drained = nil
		}
	}, true
}
