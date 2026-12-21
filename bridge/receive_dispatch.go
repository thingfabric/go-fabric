// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/reportchunk"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// errChunkRejected is returned by a chunk loop when the peer answered a
// ReportData chunk with an error StatusResponse; the interaction is
// abandoned, exactly as matter.js's waitForSuccess throws
// (packages/protocol/src/interaction/InteractionMessenger.ts:222-228 at db91886c).
var errChunkRejected = errors.New("bridge: peer rejected ReportData chunk")

// errChunkUnanswered is returned by a chunk loop when the peer never
// answered a ReportData chunk within the exchange timeout. matter.js
// aborts the interaction on that timeout (MessageExchange.ts:894-920 at db91886c,
// PeerMessageMissingError); continuing would stream every remaining
// chunk to a peer that is not listening, holding the dispatch slot for
// the whole report.
var errChunkUnanswered = errors.New("bridge: peer did not answer ReportData chunk")

// errChunkAnswerUndecodable is returned by a chunk loop when the peer
// answered a ReportData chunk with a StatusResponse whose Status could not
// be decoded: no status of the peer's, so no refusal either (review II,
// R2-P6-wire-0503, owner decision 176). matter.js decodes the Status
// strictly and the decode error is not a StatusResponseError (fable-6a-w3
// H2: packages/types/src/tlv/TlvNumber.ts:124-131,
// packages/general/src/MatterError.ts:188 at db91886c): on the request's
// own exchange the interaction answers FAILURE and closes the exchange
// (packages/protocol/src/interaction/InteractionMessenger.ts:432,
// :459-464); on a subscription update it is a failed send that is retried
// (packages/node/src/node/server/ServerSubscription.ts:976-982, :563-610).
var errChunkAnswerUndecodable = errors.New("bridge: peer's answer to a ReportData chunk is undecodable")

// errChunkWaitDisarmed ends a chunk wait disarmed by another hand: the
// close of its session. It is an [errChunkWaitAborted] too.
var errChunkWaitDisarmed = errors.New("bridge: chunk wait disarmed")

// chunkRejectedError is [errChunkRejected] with the status the peer
// answered.
type chunkRejectedError struct{ status contract.Status }

func (e *chunkRejectedError) Error() string {
	return errChunkRejected.Error() + ": " + e.status.String()
}

func (e *chunkRejectedError) Is(target error) bool { return target == errChunkRejected }

// absorbStatusResponse handles an inbound StatusResponse opcode.
// StatusResponse is the spec-mandated ACK for a ReportData /
// SubscribeResponse / Invoke / Write reply we sent earlier (Matter
// §8.6.2). Apple Home, Google Home, and chip-tool all emit it
// after consuming our reply; silently absorbing it satisfies the
// MRP / Reliable Messaging contract without making the dispatcher
// see a bogus "request". Without this branch the commissioner
// retransmits its previous request indefinitely after pairing,
// which Apple eventually surfaces as "device added" → immediate
// disconnect.
func (b *Bridge) absorbStatusResponse(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, payload []byte) error {
	// Decode the carried status: the peer's answer is only a go-ahead
	// when it is Success. matter.js reads it on every inbound
	// StatusResponse (InteractionMessenger.ts:260-273 at db91886c,
	// throwIfErrorStatusMessage) and throws on anything else; an
	// undecodable one is treated as Failure so the waiting interaction
	// stops rather than carries on blind.
	status, undecodable := contract.StatusFailure, false
	if sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(payload)); err != nil {
		undecodable = true
		b.logger.Warn("matter.rx.im.status_decode",
			slog.String("src", srcString(src)),
			slog.Int("exchange_id", int(proto.ExchangeID)),
			slog.Any("err", err))
	} else {
		status = sr.Status
	}
	// Do NOT call dischargeOwedAck here. The previous code did
	// — the rationale "we just piggyback-acked on an outbound reply"
	// is correct for *request* opcodes that immediately produce a
	// reply, but a StatusResponse is itself the peer's IM-level
	// reply; there is no outbound on which to piggyback. Cancelling
	// the obligation that `owedInboundAck` (line ~147) registered a
	// moment earlier leaves the inbound StatusResponse silently
	// un-ACKed at the MRP layer, and chip-tool's ReliableMessaging
	// retransmits it 4 times before giving up (symptom:
	// `Dropping message without piggyback ack when we are waiting
	// for an ack`, then `CHIP Error 0x32 Timeout`). Let the ack pump
	// fire the synthesised StandaloneAck so the peer's MRP layer can
	// advance to receive subsequent retransmits / new exchanges — at
	// once when the StatusResponse ends our exchange (below), else at
	// its normal cadence.
	//
	// Subscribe-Initial chunk-streaming loop in subscribe.go blocks
	// on this signal between chunks to mirror matter.js's
	// `sendDataReportMessage(_, waitForAck=true)` round-trip
	// pattern. Apple's ReadClient emits one IM:StatusResponse per
	// inbound ReportData chunk; without per-chunk sync our burst
	// fires past Apple's state-machine and
	// `ProcessSubscribeResponse` never triggers (Run 19 of the
	// Apple-pair-diagnose cycle).
	// An undecodable one reaches the waiter as such: the waiter decides —
	// a failed send of a subscription update, FAILURE on the request's
	// own exchange (owner decision 176; [errChunkAnswerUndecodable]).
	var waited bool
	if undecodable {
		waited = b.signalUndecodableStatusResponseRX(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	} else {
		waited = b.signalStatusResponseRX(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator, status)
	}
	// A StatusResponse that opens an exchange — the peer speaks as the
	// initiator and no exchange of ours waits for it — is no answer to
	// anything: it is answered like any other unsupported opcode.
	// matter.js InteractionMessenger.ts:347-419 has no case for it in the
	// request switch, so it reaches the default arm (InvalidAction).
	if !waited && proto.Initiator {
		return b.rejectUnsupportedOpcode(src, requestHdr, proto)
	}
	// A StatusResponse no chunk loop waits for, on an exchange we
	// initiated (the peer speaks as the responder), is the last message of
	// a report exchange: nothing of ours follows to piggyback its ack on,
	// so the exchange closes and the ack goes out now. Mirrors matter.js
	// packages/protocol/src/protocol/MessageExchange.ts:1172-1181 at
	// db91886c (close sends the standalone ack of the last received
	// message at once, not after STANDALONE_ACK_TIMEOUT). Left to the ack
	// pump's cadence, the peer's MRP layer holds the exchange open for the
	// grace window and retransmits past it.
	if !waited && !proto.Initiator {
		b.expediteDuplicateAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
		b.runAckPumpOnce(b.clk().Now())
	}
	// An error status answering an ongoing subscription report — a
	// bridge-initiated exchange, so the peer speaks as the responder —
	// means the peer no longer honours the subscription
	// (InvalidSubscription) or could not process the report (Failure).
	// matter.js ServerSubscription.ts:976-988 at db91886c closes the
	// subscription on either, as on any other error status (:985);
	// nothing else ever would, because the report itself was
	// MRP-acked and the reply refreshes the session's activity.
	// A reporter that waits for this answer got it and ends the
	// subscription itself (closeRefusedSubscription): only an answer nobody
	// waits for ends it here, once (review II, DR5b-c1-04). An undecodable
	// answer is no refusal and ends nothing (owner decision 176).
	if !waited && !undecodable && !status.IsSuccess() && !proto.Initiator {
		b.closeSubscriptionByExchange(requestHdr.SessionID, proto.ExchangeID, status)
	}
	b.logger.Debug("matter.rx.im.status_ack",
		slog.String("src", srcString(src)),
		slog.Int("exchange_id", int(proto.ExchangeID)),
		slog.String("status", status.String()))
	return nil
}

// rejectUnsupportedOpcode handles any opcode that is not a request opcode,
// and a StatusResponse that opens an exchange. As the first message of an
// exchange on a unicast session it is answered StatusResponse(InvalidAction)
// and the owed ack discharged, so the peer's exchange closes at once
// instead of timing out. Mirrors
// matter.js packages/protocol/src/interaction/InteractionMessenger.ts
// :415-419 (the default arm throws StatusResponseError InvalidAction) and
// :431-461 (sendStatus unless the session is a group session); chip
// src/app/InteractionModelEngine.cpp:1095-1099 ("Msg type %d not
// supported", InvalidAction) and :1112-1115 (StatusResponse::Send for a
// non-group exchange). A responder-role message no exchange waits for,
// and any such message on a group session, is dropped with
// ErrUnsupportedOpcode.
func (b *Bridge) rejectUnsupportedOpcode(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader) error {
	err := fmt.Errorf("%w: opcode=0x%02X", ErrUnsupportedOpcode, proto.Opcode)
	b.logger.Debug("matter.rx.im.unsupported",
		slog.String("src", srcString(src)),
		slog.Int("opcode", int(proto.Opcode)),
		slog.Any("err", err))
	if !proto.Initiator || requestHdr.SessionType == message.SessionGroup {
		return err
	}
	body, encErr := EncodeStatusResponse(im.StatusResponse{Status: contract.StatusInvalidAction})
	if encErr != nil {
		debugReplyError(b.logger, "encode_unsupported_reject", src, encErr)
		return encErr
	}
	if sendErr := b.sendReply(src, requestHdr, proto, im.OpcodeStatusResponse, body); sendErr != nil {
		debugReplyError(b.logger, "send_unsupported_reject", src, sendErr)
		return sendErr
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	return nil
}

// dispatchReadRequest handles a decoded ReadRequest. The TLV decode and
// dispatcher nil-check are done by the caller (handleIMOpcode); this method
// receives the already-decoded req and runs fabric-context stamping, event
// merging, chunked report encoding, and the per-chunk IM:StatusResponse wait.
func (b *Bridge) dispatchReadRequest(ctx context.Context, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, dispatcher im.Dispatcher, req im.ReadRequest) error {
	// Diagnostic: dump every requested attribute path so we can
	// identify which spec-conformance probe Apple Home runs
	// post-CommissioningComplete. The 27/28-byte read requests
	// that immediately precede RemoveFabric carry one
	// AttributePath each — logging endpoint/cluster/attribute
	// triples reveals exactly what Apple's iCloud-Heim sync is
	// reading and rejecting.
	for _, p := range req.AttributeRequests {
		b.logger.DebugContext(ctx, "matter.rx.im.read_path",
			slog.String("src", srcString(src)),
			slog.Any("endpoint", p.Endpoint),
			slog.String("endpoint_set", strconv.FormatBool(p.HasEndpoint)),
			slog.Any("cluster", p.Cluster),
			slog.String("cluster_set", strconv.FormatBool(p.HasCluster)),
			slog.Any("attribute", p.Attribute),
			slog.String("attribute_set", strconv.FormatBool(p.HasAttribute)))
	}
	// Reject illegal paths up front (wildcard cluster + concrete non-global
	// attribute, or wildcard cluster + concrete event) with a top-level
	// InvalidAction StatusResponse, and a request beyond the path ceiling
	// with PathsExhausted. Mirrors matter.js InteractionServer.ts
	// validateReadPaths (#3926, Matter §8.4.3.2) and the MAX_READ_PATHS
	// check that follows it (:373, :375-381 at db91886c).
	if status := im.ValidateReadPaths(req.AttributeRequests, req.EventRequests); status != contract.StatusSuccess {
		b.imTraceOf(ctx).noteStatus(status)
		body, err := EncodeStatusResponse(im.StatusResponse{Status: status})
		if err != nil {
			debugReplyError(b.logger, "encode_read_path_reject", src, err)
			return err
		}
		if err := b.sendReply(src, requestHdr, proto, im.OpcodeStatusResponse, body); err != nil {
			debugReplyError(b.logger, "send_read_path_reject", src, err)
			return err
		}
		b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
		return nil
	}
	// Stamp the FabricFiltered flag + the requesting FabricIndex
	// into the context so fabric-scoped cluster servers
	// (OperationalCredentials, AccessControl) can project their
	// fabric-sensitive list attributes to the requesting fabric.
	// Mirrors matter.js InteractionServer.ts:startReadInteraction →
	// OnlineContext.forFabricFilteredRead + fabricIndex.
	// A path naming a node is answered for this node's id on the
	// session's fabric only (review II, R2-P2-alloc-07):
	// readSubject.LocalNodeID.
	// It states whether the session carries Large Messages, as the
	// invoke path's subject does ([Bridge.sessionSubjectOn]).
	readSubject := b.sessionSubjectOn(requestHdr.SessionID, req.FabricFiltered, src)
	trace := b.imTraceOf(ctx)
	trace.noteSubject(readSubject)
	b.signalEndpointsNamed(pairsignal.OpRead, requestHdr.SessionID, func() []uint16 { return attributeEndpoints(req.AttributeRequests) })
	readCtx := contract.WithSubject(ctx, readSubject)
	// The response is generated chunk by chunk (review II, decision 44):
	// chunk N+1 is pulled from the reports only once chunk N went out and
	// the peer answered it, so what the read holds across a chunk wait is
	// the expansion's cursor and the chunk in flight, not the whole
	// response. Mirrors matter.js
	// packages/protocol/src/action/server/AttributeReadResponse.ts:64 at
	// db91886c (*process, a generator) and its consumer,
	// InteractionMessenger.ts:471-798 (sendDataReport, which pulls the next
	// report at :556).
	reports := im.NewReadReports(im.WithElementQualities(readCtx, specElementQualities{}), dispatcher, readSubject, req)
	attributeReports := 0
	attributes := func() (im.AttributeReport, bool) {
		rep, ok := reports.Next()
		if ok {
			b.logReadAttributeReport(attributeReports, rep)
			attributeReports++
		}
		return rep, ok
	}
	// Evaluate EventRequests against the persistent event log so
	// chip-tool `read-event-by-id` and Apple MTRDevice liveness
	// checks return the buffered StartUp / BootReason / etc. events.
	// Matter §10.6.6: a ReadRequest may carry both AttributeRequests
	// and EventRequests; the bridge merges both into one ReportData,
	// the events after the attributes — read once the attributes are
	// out.
	//
	// Gate the event reads by ACL + fabric-sensitive filtering the same
	// way HandleReadRequest gates attribute reads: a wildcard event read
	// must not leak another fabric's AccessControl events, and a
	// non-Administer subject must not read AccessControl events (Matter
	// §8.4.3.2 / §9.10.7.1). Mirrors matter.js EventReadResponse.ts
	// #readAllowedEvents.
	var events func() []im.EventReport
	if len(req.EventRequests) > 0 {
		events = func() []im.EventReport {
			// One EventFilterIB applies: the first for this node (matter.js
			// EventReadResponse.ts:68-77; review 2026-11 W2-wire-05). A
			// path naming another node reads no event; a concrete one is
			// answered UNSUPPORTED_NODE, judged on the request's own paths
			// (review II, R2-P4-imread-07). [im.NewEventReports] runs
			// every step, the ACL verdict included (finding #139).
			evs, allowed := im.NewEventReports(readCtx, b.eventReadAuthorizer(dispatcher, readSubject), b.eventLog, req.EventRequests, req.EventFilters)
			evs = append(evs, allowed...)
			trace.noteEventReports(len(evs))
			if len(evs) > 0 {
				b.logger.DebugContext(readCtx, "matter.tx.im.read_event_reports",
					slog.Int("event_reports", len(evs)))
			}
			return evs
		}
	}
	limits := b.chunkLimitsFor(src, requestHdr.SessionID)
	// A plain Read's response suppresses the answer to its last chunk
	// (see [im.HandleReadRequest]).
	chunker := newReportChunker(b.logger, im.ReportData{SuppressResponse: true}, limits.budget, limits.hardCap, attributes, events)
	chunk, have, err := chunker.Next()
	if err != nil {
		debugReplyError(b.logger, "chunk_report", src, err)
		return err
	}
	// A read that waits for the peer's answer to a chunk takes one of the
	// session's [maxChunkWaitsPerSession] claims; beyond them it is
	// answered Busy (review II, R2-P1-req2-01). Its first chunk tells: only
	// the last chunk suppresses the answer.
	release, claimed := b.claimChunkWait(ctx, requestHdr.SessionID, readWaitsForChunks([]im.ReportData{chunk}))
	if !claimed {
		return b.replyStatusUnlessSuppressed(ctx, false, src, requestHdr, proto, "read_chunk_waits", contract.StatusBusy)
	}
	defer release()
	chunks := 0
	// The reports and chunks that went out are the read's outcome on its
	// span, however it ends.
	if trace != nil {
		defer func() {
			trace.noteAttributeReports(attributeReports)
			trace.noteChunks(chunks)
		}()
	}
	for i := 0; have; i++ {
		if err := b.sendReadChunk(ctx, src, requestHdr, proto, i, chunk); err != nil {
			return err
		}
		chunks++
		if chunk, have, err = chunker.Next(); err != nil {
			debugReplyError(b.logger, "chunk_report", src, err)
			return err
		}
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	b.logger.DebugContext(ctx, "matter.rx.im.read",
		slog.String("src", srcString(src)),
		slog.Int("attribute_reports", attributeReports),
		slog.Int("chunks", chunks))
	return nil
}

// sendReadChunk sends chunk i of a read's response and, unless the chunk
// suppresses the answer, waits for the peer's StatusResponse to it.
func (b *Bridge) sendReadChunk(ctx context.Context, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, i int, chunk im.ReportData) error {
	body, err := EncodeReportData(chunk)
	if err != nil {
		debugReplyError(b.logger, "encode_report", src, err)
		return err
	}
	// Mirror the Subscribe path's per-chunk IM:StatusResponse wait
	// so Apple Home's MTRDevice processes each ReportData frame on
	// the IM layer before the next arrives. matter.js's
	// InteractionMessenger acks every non-final chunk on the IM layer
	// (not just MRP); without the wait go-fabric
	// burst-fires all chunks back-to-back and Apple's
	// `ProcessReadResponse` state machine drops late chunks.
	//
	// A chunk carrying SuppressResponse=true (only the terminal chunk
	// of a plain Read — see [im.HandleReadRequest]) expects nothing but
	// a Standalone MRP-Ack, so the controller never emits an IM
	// StatusResponse for it; waiting would only run out the exchange timeout.
	// Mirrors matter.js
	// packages/protocol/src/interaction/InteractionMessenger.ts:825-846 at db91886c
	// (`suppressResponse` chunk → `expectAckOnly: true`, no StatusResponse
	// wait). Reliable delivery of the final chunk is still guaranteed by
	// sendReplyReliable's MRP retransmit + the post-loop dischargeOwedAck.
	wait := chunkWaitHere
	if chunk.SuppressResponse {
		wait = chunkNoWait
	}
	if _, err := b.sendChunk(b.replyChunkLeg(ctx, "read", src, requestHdr, proto, im.OpcodeReportData), i, body, chunk, wait); err != nil {
		if errors.Is(err, errChunkAnswerUndecodable) {
			// The peer's answer carried no status: the read ends with
			// FAILURE on its exchange (owner decision 176).
			_ = b.replyStatusUnlessSuppressed(ctx, false, src, requestHdr, proto, "read_answer_undecodable", contract.StatusFailure)
		}
		return err
	}
	b.logger.DebugContext(ctx, "matter.rx.im.read.chunk",
		slog.String("src", srcString(src)),
		slog.Int("chunk", i),
		slog.Int("bytes", len(body)),
		slog.Bool("more", chunk.MoreChunkedMessages))
	return nil
}

// logReadAttributeReport is the read's diagnostic: what it returns per
// path, as each report is generated, a secret the model marks redacted
// ([loggedAttributeValue]).
func (b *Bridge) logReadAttributeReport(i int, r im.AttributeReport) {
	b.logger.Debug("matter.tx.im.read_report",
		slog.Int("path_index", i),
		slog.Any("endpoint", r.Path.Endpoint),
		slog.Any("cluster", r.Path.Cluster),
		slog.Any("attribute", r.Path.Attribute),
		slog.Bool("status", r.IsStatus),
		slog.Any("status_code", r.Status.Status),
		slog.String("value_type", fmt.Sprintf("%T", r.Value.Value)),
		slog.Any("value", loggedAttributeValue{cluster: r.Path.Cluster, attribute: r.Path.Attribute, v: r.Value}))
}

// readWaitsForChunks reports whether the chunk loop of a read waits for
// the peer's StatusResponse to any of chunks: every chunk but one that
// suppresses the response.
func readWaitsForChunks(chunks []im.ReportData) bool {
	for _, c := range chunks {
		if !c.SuppressResponse {
			return true
		}
	}
	return false
}

// replyChunkLeg is the chunk leg of a request's reply on its own exchange
// (a read's, a priming report's, an InvokeResponse's): each chunk goes out
// reliably with the latest acknowledgement owed on the exchange
// piggybacked — without it every chunk carries the request's counter, and
// a controller that acknowledged chunk N's StatusResponse drops chunk N+1
// ("Dropping message without piggyback ack when we are waiting for an
// ack", python-matter-server's ReliableMessaging) — and the wait for its
// answer ends with ctx, after the handler handed its session's turn on.
func (b *Bridge) replyChunkLeg(ctx context.Context, op string, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, opcode uint8) chunkLeg {
	return chunkLeg{
		op: op, src: src,
		sessionID: requestHdr.SessionID, exchangeID: proto.ExchangeID, role: !proto.Initiator,
		send: func(_ int, body []byte) (datatype.MessageCounter, error) {
			chunkHdr := *requestHdr
			b.refreshAckCounter(&chunkHdr, proto.ExchangeID, !proto.Initiator)
			if err := b.sendReplyReliable(src, &chunkHdr, proto, opcode, body); err != nil {
				debugReplyError(b.logger, "send_"+op+"_chunk", src, err)
				return 0, err
			}
			return 0, nil
		},
		done:       ctx.Done(),
		beforeWait: func() { sessionturn.Leave(ctx) }, // the answer arrives on this session
	}
}

// errChunkWaitAborted ends a chunk wait whose sender stopped: the
// subscription engine, for an ongoing report ([subTarget.abort]). It is
// no verdict on the peer.
var errChunkWaitAborted = errors.New("bridge: chunk wait aborted")

// awaitChunkStatusResponseWithin blocks until the peer answers the chunk
// just sent on (session, exchange) with an IM StatusResponse, then decides
// whether the chunk loop may go on ([Bridge.sendChunk]). Mirrors matter.js
// InteractionMessenger.ts:840-845 at db91886c, sendDataReportMessage →
// waitForSuccess: a non-Success status ([chunkRejectedError]) or no answer
// within timeout ([errChunkUnanswered]) aborts the interaction — the
// caller returns the error and sends nothing more on the exchange. op
// names the loop for the log line.
//
// The wait also ends, with [errChunkWaitAborted], when done — a handler's
// context, which the bridge's Stop cancels — or abort closes (nil: never),
// and when the wait is disarmed by another hand: the close of its session
// ([Bridge.SessionClosed]; [errChunkWaitDisarmed] too). Review II,
// R2-P1-req2-01.
func (b *Bridge) awaitChunkStatusResponseWithin(timeout time.Duration, done, abort <-chan struct{}, waitCh <-chan statusAnswer, op string, src net.Addr, sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool, chunkIdx int, chunk im.ReportData) error {
	timer := b.clk().NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		b.disarmStatusResponseWait(sessionID, exchangeID, initiator)
		return fmt.Errorf("%w: exchange %d chunk %d", errChunkWaitAborted, exchangeID, chunkIdx)
	case <-abort:
		b.disarmStatusResponseWait(sessionID, exchangeID, initiator)
		return fmt.Errorf("%w: exchange %d chunk %d", errChunkWaitAborted, exchangeID, chunkIdx)
	case answer, ok := <-waitCh:
		b.disarmStatusResponseWait(sessionID, exchangeID, initiator)
		if !ok {
			// Disarmed without an answer: the zero status would read
			// as Success and release the next chunk to a session that
			// is gone.
			return fmt.Errorf("%w: %w: exchange %d chunk %d", errChunkWaitAborted, errChunkWaitDisarmed, exchangeID, chunkIdx)
		}
		if answer.undecodable {
			b.logger.Debug("matter.tx."+op+".chunk_answer_undecodable",
				slog.String("src", srcString(src)),
				slog.Int("chunk", chunkIdx),
				slog.Int("exchange_id", int(exchangeID)))
			return fmt.Errorf("%w: exchange %d chunk %d", errChunkAnswerUndecodable, exchangeID, chunkIdx)
		}
		status := answer.status
		if status.IsSuccess() {
			return nil
		}
		b.logger.Debug("matter.tx."+op+".chunk_rejected",
			slog.String("src", srcString(src)),
			slog.Int("chunk", chunkIdx),
			slog.Int("exchange_id", int(exchangeID)),
			slog.String("status", status.String()))
		return &chunkRejectedError{status: status}
	case <-timer.C():
		b.disarmStatusResponseWait(sessionID, exchangeID, initiator)
		b.logger.Debug("matter.tx."+op+".chunk_ack_timeout",
			slog.String("src", srcString(src)),
			slog.Int("chunk", chunkIdx),
			slog.Int("exchange_id", int(exchangeID)),
			slog.Bool("final", !chunk.MoreChunkedMessages),
			slog.String("timeout", timeout.String()))
		return fmt.Errorf("%w: exchange %d chunk %d after %s", errChunkUnanswered, exchangeID, chunkIdx, timeout)
	}
}

// dispatchWriteRequest handles a decoded WriteRequest. The TLV decode and
// dispatcher nil-check are done by the caller (handleIMOpcode).
func (b *Bridge) dispatchWriteRequest(ctx context.Context, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, dispatcher im.Dispatcher, req im.WriteRequest) error {
	for _, w := range req.Writes {
		b.logger.DebugContext(ctx, "matter.rx.im.write_path",
			slog.String("src", srcString(src)),
			slog.Any("endpoint", w.Path.Endpoint),
			slog.Any("cluster", w.Path.Cluster),
			slog.Any("attribute", w.Path.Attribute),
			slog.String("value_type", fmt.Sprintf("%T", w.Value.Value)))
	}
	txKey := mrp.ExchangeKey{SessionID: requestHdr.SessionID, ExchangeID: proto.ExchangeID, Initiator: !proto.Initiator}
	// A chunk that continues a chunked write is not judged as a new
	// request: of it matter.js reads only its writes, MoreChunkedMessages
	// and SuppressResponse (packages/node/src/node/server/InteractionServer.ts:587-589
	// at db91886c) — its Timed flag is not looked at, the timed checks ran
	// for the first chunk, and a chunked write is never timed (:422-429).
	// A SuppressResponse on it ends the interaction with InvalidAction,
	// the chunk not applied and the status itself suppressed (:599-604;
	// InteractionMessenger.ts:318-323 sends no status for a suppressed request).
	if b.writeContinues(txKey) {
		if req.SuppressResponse {
			b.endWriteInteraction(txKey)
			b.signalRefused(pairsignal.OpWrite, requestHdr.SessionID, contract.StatusInvalidAction, pairsignal.OriginMessage, func() []uint16 { return writeEndpoints(req) }, 0)
			return b.replyStatusUnlessSuppressed(ctx, true, src, requestHdr, proto, "write_chunk_suppress", contract.StatusInvalidAction)
		}
		req.TimedRequest = false
		return b.applyWrite(ctx, src, requestHdr, proto, dispatcher, req, txKey)
	}
	// A chunked write may not suppress the response — matter.js
	// packages/node/src/node/server/InteractionServer.ts:415-420 at
	// db91886c rejects the combination with InvalidAction before any
	// timed-interaction handling.
	if req.MoreChunkedMessages && req.SuppressResponse {
		b.signalRefused(pairsignal.OpWrite, requestHdr.SessionID, contract.StatusInvalidAction, pairsignal.OriginMessage, func() []uint16 { return writeEndpoints(req) }, 0)
		return b.replyStatusUnlessSuppressed(ctx, req.SuppressResponse, src, requestHdr, proto, "write_chunked_suppress", contract.StatusInvalidAction)
	}
	// A write inside a running timed window may not be chunked, whatever
	// its own Timed flag says, and this is judged before the timed gate —
	// matter.js InteractionServer.ts:422-429 at db91886c
	// (`receivedWithinTimedInteraction && moreChunkedMessages`, "Write
	// Request action that is part of a Timed Write Interaction SHALL NOT
	// be chunked"). The window goes with the refusal, as the exchange does
	// in matter.js.
	if req.MoreChunkedMessages && b.timedWindowRunning(requestHdr.SessionID, proto.ExchangeID) {
		b.routing.timedDeadlines.Delete(timedKey{sessionID: requestHdr.SessionID, exchangeID: proto.ExchangeID})
		b.signalRefused(pairsignal.OpWrite, requestHdr.SessionID, contract.StatusInvalidAction, pairsignal.OriginTimed, func() []uint16 { return writeEndpoints(req) }, 0)
		return b.replyStatusUnlessSuppressed(ctx, req.SuppressResponse, src, requestHdr, proto, "write_timed_chunked", contract.StatusInvalidAction)
	}
	if status, gated, lateBy := b.checkTimedGateLate(req.TimedRequest, requestHdr.SessionID, proto.ExchangeID); gated {
		b.signalRefused(pairsignal.OpWrite, requestHdr.SessionID, status, pairsignal.OriginTimed, func() []uint16 { return writeEndpoints(req) }, lateBy)
		return b.replyStatusUnlessSuppressed(ctx, req.SuppressResponse, src, requestHdr, proto, "write", status)
	}
	return b.applyWrite(ctx, src, requestHdr, proto, dispatcher, req, txKey)
}

// writeContinues reports whether key's exchange has a chunked write in
// progress — a previous chunk announced more and the interaction has not
// lapsed ([writeTxTTL]) — so the chunk that arrives on it continues that
// write.
func (b *Bridge) writeContinues(key mrp.ExchangeKey) bool {
	v, ok := b.routing.writeTxs.Load(key)
	if !ok {
		return false
	}
	w, isTx := v.(*writeTx)
	return isTx && w.idle(clock.MonotonicOf(b.clk())) <= writeTxTTL
}

// chunkWriteTransaction is [exchangeRouting.writeTransaction] at the
// bridge clock's monotonic reading.
func (b *Bridge) chunkWriteTransaction(key mrp.ExchangeKey, more bool) *im.WriteTransaction {
	return b.routing.writeTransaction(key, more, clock.MonotonicOf(b.clk()))
}

// applyWrite runs a WriteRequest that passed the interaction's checks —
// a first message, or a chunk that continues one — and answers it.
func (b *Bridge) applyWrite(ctx context.Context, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, dispatcher im.Dispatcher, req im.WriteRequest, txKey mrp.ExchangeKey) error {
	// The session's subject — its fabric above all — goes with the write
	// so fabric-scoped writes (AccessControl.ACL above all) resolve the
	// caller's fabric the same way reads do. Without it the write has no
	// accessing fabric and is refused
	// with UNSUPPORTED_ACCESS — by the write handler's gate for a
	// fabric-scoped attribute (im/write.go, HasAccessingFabric) and
	// by AccessControl's own writeFabric — so Apple's
	// post-CommissioningComplete ACL update — which carries the new
	// Resident NodeID + CAT subjects — never reaches the requesting
	// fabric. Apple then reads the ACL from its own fabric on the
	// Subscribe-Initial, sees only the pre-existing case_admin_subject
	// entry, classifies the bridge as missing Administer privilege, and
	// tears the pair down with the iOS "accessory could not be added"
	// dialog.
	// Mirrors the Invoke pathway below.
	// A path naming another node is not written ([im.HandleWrite]),
	// against this node's id on the session's fabric, as for a read. The
	// ACL write Apple sends right after AddNOC still travels the PASE
	// channel; without the PASE auth mode it is evaluated as fabric N /
	// node-id 0 and denied.
	writeSubject := b.sessionSubject(requestHdr.SessionID, false)
	b.imTraceOf(ctx).noteSubject(writeSubject)
	// The gate above passed, so a set TimedRequest flag means a valid
	// window; the dispatcher answers an attribute with the timed quality
	// outside one with NeedsTimedInteraction (endpoint.TopologyDispatcher,
	// matter.js AttributeWriteResponse.ts:243-247).
	writeSubject.Timed = req.TimedRequest
	writeCtx := contract.WithSubject(ctx, writeSubject)
	// The chunks of one chunked write share a transaction, as chip's
	// WriteHandler serves the whole interaction (TC-ACL-2.6, 2.8).
	// A chunk that would open one chunked write more than the session may
	// have is answered Busy before anything is held or written
	// ([maxChunkedWritesPerSession]).
	tx := b.chunkWriteTransaction(txKey, req.MoreChunkedMessages)
	if tx == nil {
		b.signalRefused(pairsignal.OpWrite, requestHdr.SessionID, contract.StatusBusy, pairsignal.OriginMessage, func() []uint16 { return writeEndpoints(req) }, 0)
		return b.replyStatusUnlessSuppressed(ctx, req.SuppressResponse, src, requestHdr, proto, "write_chunked_open", contract.StatusBusy)
	}
	writeCtx = im.WithWriteTransaction(writeCtx, tx)
	// The device side's command report: the origin of each status and
	// the value before each written scalar ([Bridge.signalWrite]).
	writeCtx, trace := b.commandTrace(writeCtx)
	targets := b.writeTargets(writeCtx, req)
	// Each result names the attributes its write changed
	// ([im.WriteResult.Commit]); only those are reported. A host notifier's
	// changes of the endpoints written meanwhile are settled against the
	// same results when the write ends ([Bridge.applyWriteHeld]).
	outcome := b.applyWriteHeld(writeCtx, dispatcher, req)
	resp := outcome.Response
	b.signalWrite(trace, writeSubject, requestHdr.SessionID, req, resp, targets)
	if !resp.Status.IsSuccess() {
		origin, ok := trace.End()
		if !ok {
			origin = pairsignal.OriginMessage
		}
		b.signalRefused(pairsignal.OpWrite, requestHdr.SessionID, resp.Status, origin, func() []uint16 { return writeEndpoints(req) }, 0)
	}
	// An interaction that ended at a data element (im.WriteResponse.Status)
	// ends the transaction: the elements before it were written and are
	// reported, and the controller gets the StatusResponse — matter.js's
	// handleWriteRequest leaves with the error, the messenger answers it
	// (InteractionMessenger.ts:432-461 at db91886c).
	if !resp.Status.IsSuccess() {
		b.endWriteInteraction(txKey)
		b.reportWrittenAttributes(outcome.Results)
		return b.replyStatusUnlessSuppressed(ctx, req.SuppressResponse, src, requestHdr, proto, "write_ended", resp.Status)
	}
	b.endWriteChunk(txKey, tx, req.MoreChunkedMessages)
	b.reportWrittenAttributes(outcome.Results)
	// Honor SuppressResponse=true per Matter §10.6.3.1: when the
	// initiator opts out of the WriteResponse the server MUST
	// elide it. matter.js InteractionServer.ts and chip
	// WriteHandler.cpp both gate the reply on this flag. We still
	// drive the side-effects (cluster writes already happened
	// inside HandleWrite) and send the owed MRP ack, which no
	// reply carries ([Bridge.ackUnansweredRequest]).
	if req.SuppressResponse {
		b.ackUnansweredRequest(requestHdr, proto)
		b.logger.DebugContext(ctx, "matter.rx.im.write.suppressed",
			slog.String("src", srcString(src)),
			slog.Int("attribute_statuses", len(resp.Responses)))
		return nil
	}
	body, err := EncodeWriteResponse(resp)
	if err != nil {
		debugReplyError(b.logger, "encode_write", src, err)
		return err
	}
	// Reliable: a lost WriteResponse leaves the controller waiting and
	// retrying the whole write. matter.js ships every non-standalone-ack
	// reply on an MRP session reliably (MessageExchange.ts:706 at db91886c
	// `requiresAck = !this.#sendOptions.suppressAck && this.session.usesMrp
	// && !isStandaloneAck`); the ACK pump retransmits until the peer acks.
	// The response is a pure outcome report, so it meets
	// sendReplyReliable's idempotency contract.
	if err := b.sendReplyReliable(src, requestHdr, proto, im.OpcodeWriteResponse, body); err != nil {
		debugReplyError(b.logger, "send_write", src, err)
		return err
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	b.logger.DebugContext(ctx, "matter.rx.im.write",
		slog.String("src", srcString(src)),
		slog.Int("attribute_statuses", len(resp.Responses)))
	// Surface non-Success statuses one-per-line so failed writes
	// (notably AccessControl CONSTRAINT_ERROR during Apple pair)
	// leave a forensic trail. Apple's homed prints only its own
	// MTRInteractionErrorDomain mapping, never the raw IM status
	// code — without daemon-side logging the chain of cause is
	// impossible to reconstruct from the wire alone.
	for _, r := range resp.Responses {
		if r.Status.Status.IsSuccess() {
			continue
		}
		b.logger.WarnContext(ctx, "matter.tx.im.write_status",
			slog.String("src", srcString(src)),
			slog.Any("endpoint", r.Path.Endpoint),
			slog.Any("cluster", r.Path.Cluster),
			slog.Any("attribute", r.Path.Attribute),
			slog.Any("status_code", uint8(r.Status.Status)),
			slog.String("status_name", r.Status.Status.String()),
			slog.Uint64("fabric_index", uint64(writeSubject.Fabric)))
	}
	return nil
}

// allConcreteInvokes reports whether every command of a request names its
// endpoint.
func allConcreteInvokes(invokes []im.CommandInvocation) bool {
	for _, inv := range invokes {
		if _, ok := inv.Path.(im.ConcreteCommandPath); !ok {
			return false
		}
	}
	return true
}

// Timed interactions, as matter.js splits them: the interaction-level gate
// compares the request's own Timed flag with the exchange's timed window
// (a mismatch either way is TIMED_REQUEST_MISMATCH, an expired window
// TIMEOUT — InteractionServer.ts:993-1004 at db91886c), and a command marked "T" in the
// matter.js model (the resolved server's contract.ClusterDescription, else
// schema.IsTimedInvoke) invoked outside a timed interaction answers
// NEEDS_TIMED_INTERACTION for its own path in the InvokeResponse
// (CommandInvokeResponse.ts:292-295), via [contract.Subject.Timed].
func (b *Bridge) dispatchInvokeRequest(ctx context.Context, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, dispatcher im.Dispatcher, req im.InvokeRequest) error { //nolint:funlen // the invoke path's gates in their wire order, read top to bottom
	if status, gated, lateBy := b.checkTimedGateLate(req.TimedRequest, requestHdr.SessionID, proto.ExchangeID); gated {
		b.signalRefused(pairsignal.OpInvoke, requestHdr.SessionID, status, pairsignal.OriginTimed, func() []uint16 { return invokeEndpoints(req) }, lateBy)
		return b.replyStatusUnlessSuppressed(ctx, req.SuppressResponse, src, requestHdr, proto, "invoke", status)
	}
	// Batch-invoke path validation: a malformed batch (wildcard-endpoint path
	// mixed with others, a concrete path missing its CommandRef, a duplicate
	// CommandRef, or a duplicate concrete path) is rejected up front with a
	// top-level StatusResponse(InvalidAction) instead of dispatching any
	// command. Mirrors matter.js
	// packages/protocol/src/action/server/CommandInvokeResponse.ts:68-99 at
	// db91886c (process) and :196-212 (#processConcrete), whose StatusResponseError(InvalidAction)
	// aborts the whole invoke before a producer runs. Runs after the timed gate
	// because matter.js validates the timed window first (InteractionServer.ts
	// handleInvokeRequest).
	if status := im.ValidateInvokeBatch(req, int(b.cfg.MaxPathsPerInvoke)); status != contract.StatusSuccess {
		b.signalRefused(pairsignal.OpInvoke, requestHdr.SessionID, status, pairsignal.OriginMessage, func() []uint16 { return invokeEndpoints(req) }, 0)
		if req.SuppressResponse {
			return b.replyStatusUnlessSuppressed(ctx, true, src, requestHdr, proto, "invoke_batch", status)
		}
		b.imTraceOf(ctx).noteStatus(status)
		body, err := EncodeStatusResponse(im.StatusResponse{Status: status})
		if err != nil {
			debugReplyError(b.logger, "encode_invoke_batch_reject", src, err)
			return err
		}
		if err := b.sendReply(src, requestHdr, proto, im.OpcodeStatusResponse, body); err != nil {
			debugReplyError(b.logger, "send_invoke_batch_reject", src, err)
			return err
		}
		b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
		b.logger.DebugContext(ctx, "matter.rx.im.invoke.batch_reject",
			slog.String("src", srcString(src)),
			slog.Int("invokes", len(req.Invokes)),
			slog.Any("status_code", uint8(status)))
		return nil
	}
	// Only a batch can answer in several chunks, each but the last
	// waiting for the peer's StatusResponse: a batch takes one of the
	// session's [maxChunkWaitsPerSession] claims before any command runs,
	// and beyond them is answered Busy (review II, R2-P1-req2-01).
	release, claimed := b.claimChunkWait(ctx, requestHdr.SessionID, len(req.Invokes) > 1)
	if !claimed {
		b.signalRefused(pairsignal.OpInvoke, requestHdr.SessionID, contract.StatusBusy, pairsignal.OriginMessage, func() []uint16 { return invokeEndpoints(req) }, 0)
		return b.replyStatusUnlessSuppressed(ctx, req.SuppressResponse, src, requestHdr, proto, "invoke_chunk_waits", contract.StatusBusy)
	}
	defer release()
	// The session's subject goes with the command so cluster handlers
	// can distinguish PASE from CASE — required by
	// GeneralCommissioning.CommissioningComplete (matter.js
	// GeneralCommissioningServer.ts:218-243), AccessControl Write
	// validation (AuthMode-vs-fabric coupling), and
	// OperationalCredentials AddNOC PASE-only guard.
	invokeSubject := b.sessionSubject(requestHdr.SessionID, false)
	b.imTraceOf(ctx).noteSubject(invokeSubject)
	invokeCtx := ctx
	// Stamp the operational session ID so
	// OperationalCredentials.handleAddNOC can verify it matches
	// the session that issued the CSRRequest (matter.js
	// OperationalCredentialsServer.ts session-ID binding guard).
	invokeCtx = core.WithInvokeSessionID(invokeCtx, requestHdr.SessionID)
	// And the session's identity, which a session of another stack (a
	// node's client stack) never shares: the CSR of a fail-safe binds to it
	// whichever stack holds the session ([core.WithInvokeSession]; review
	// II, Fable R2-1).
	if sess := b.lookupSession(requestHdr.SessionID); sess != nil {
		invokeCtx = core.WithInvokeSession(invokeCtx, sess)
	}
	if challenge, ok := b.sessionAttestationChallenge(requestHdr.SessionID); ok {
		invokeCtx = core.WithInvokeAttestationChallenge(invokeCtx, challenge)
	}
	// The session's owner, as the root's OperationalCredentials reaches it
	// to move the PASE session onto the fabric an AddNOC installed
	// (contract.CommissioningSession): stamped for that server's commands
	// alone, per command ([rootCommissioningDispatcher]).
	invokeDispatcher := b.withCommissioningSession(dispatcher, requestHdr.SessionID)
	// The gate above passed, so a set Timed flag means a valid window.
	invokeSubject.Timed = req.TimedRequest
	// Whether the session carries Large Messages: it does exactly over a
	// TCP connection ([routeCarriesLargeMessages]); the invoke path refuses
	// a Large Message command otherwise ([contract.Subject.LargeMessage]).
	invokeSubject.LargeMessage = routeCarriesLargeMessages(src)
	// A server that sizes its response by the exchange (GeneralDiagnostics
	// PayloadTestRequest) reads the largest payload one message of it
	// carries ([Bridge.invokeMaxPayloadSize]).
	invokeSubject.MaxPayload = b.invokeMaxPayloadSize(src, requestHdr.SessionID)
	invokeCtx = contract.WithSubject(invokeCtx, invokeSubject)
	// Work a command defers until its response is out — the PASE session
	// a RevokeCommissioning over PASE closes — runs when this returns,
	// whichever way: the reply sent, suppressed, or failed.
	after := &im.AfterResponse{}
	defer after.Run()
	invokeCtx = im.WithAfterResponse(invokeCtx, after)
	if req.DelayReportData != nil {
		b.deferReportsFor(invokeCtx, dispatcher, req)
	}
	before := b.snapshotInvokedClusters(invokeCtx, dispatcher, req)
	// The device side's command report: the origin of each status and
	// the attribute each command implies, read before it runs
	// ([Bridge.signalInvoke]).
	invokeCtx, trace := b.commandTrace(invokeCtx)
	targets := b.invokeTargets(invokeCtx, req)
	var resp im.InvokeResponse
	func() {
		// Deferred, so a command that panics still ends the commits
		// snapshotInvokedClusters opened.
		defer b.reportInvokeChanges(invokeCtx, dispatcher, before)
		resp = im.HandleInvokeRequest(invokeCtx, invokeDispatcher, invokeSubject, req)
	}()
	b.observeCommissioningInvoke(invokeSubject, req, resp)
	b.signalInvoke(trace, invokeSubject, requestHdr.SessionID, req, resp, targets)
	for i := range resp.Responses {
		rewriteInvokeResponseCommand(&resp.Responses[i])
	}
	// Every command of the request was answered with nothing — a handler
	// returned [im.NoResponse], which leaves its command out: no
	// InvokeResponse is sent, only the owed acknowledgement (review II,
	// R2-P6-fsm-1001, F-db021da0-10; the NetworkCommissioning server's
	// ConnectNetwork that outlived its fail-safe, as connectedhomeip). A
	// concrete command always leaves an entry otherwise, so the test is
	// exact for a request of concrete commands. A request with a
	// wildcard-endpoint command is always answered, a target that
	// returned [im.NoResponse] left out of the response message — empty when
	// every target did (decision 182): matter.js expands a path without
	// an endpoint and answers every target it invokes
	// (packages/protocol/src/action/server/CommandInvokeResponse.ts:78-85,
	// :495-508 at db91886c), and connectedhomeip never dispatches such a
	// unicast command (src/app/CommandHandlerImpl.cpp:278-282 at
	// 6170af84), so leaving a target out is this module's rule
	// (by_design).
	if len(resp.Responses) == 0 && len(req.Invokes) > 0 && allConcreteInvokes(req.Invokes) {
		b.ackUnansweredRequest(requestHdr, proto)
		b.logger.DebugContext(ctx, "matter.rx.im.invoke.no_response",
			slog.String("src", srcString(src)),
			slog.Int("invokes", len(req.Invokes)))
		return nil
	}
	// SuppressResponse: the commands have run inside HandleInvokeRequest,
	// and no InvokeResponse is sent — also when a command produced a
	// CommandDataIB. Mirrors matter.js
	// packages/node/src/node/server/InteractionServer.ts:1109-1114 at
	// db91886c (the `if (suppressResponse)` branch: `for await (const _chunk of
	// results);` then return; #5011, 8addfb158, which removed the held
	// response db021da0 flushed on the first CommandDataIB). matter.js
	// decides here over the spec reading this module followed before
	// (§8.8.3.2.1: a generated CommandDataIB is still sent). We only send
	// the owed MRP ack (the controller opted out of the StatusResponse
	// handshake, so the Standalone Ack is all it expects;
	// [Bridge.ackUnansweredRequest]). A suppressed request whose every
	// command was left out has already ended in the branch above, the same
	// way.
	if req.SuppressResponse {
		b.ackUnansweredRequest(requestHdr, proto)
		b.logger.DebugContext(ctx, "matter.rx.im.invoke.suppressed",
			slog.String("src", srcString(src)),
			slog.Int("statuses", len(resp.Responses)))
		return nil
	}
	limits := b.chunkLimitsFor(src, requestHdr.SessionID)
	chunks, err := chunkInvokeResponse(b.logger, req, resp, limits.budget, limits.hardCap)
	if err != nil {
		debugReplyError(b.logger, "encode_invoke", src, err)
		return err
	}
	// All but the last chunk wait for the controller's StatusResponse
	// before the next goes out, as for a chunked read (matter.js
	// InteractionMessenger.ts sendInvokeResponse → waitForSuccess).
	leg := b.replyChunkLeg(ctx, "invoke", src, requestHdr, proto, im.OpcodeInvokeResponse)
	for i, chunk := range chunks[:len(chunks)-1] {
		if _, err := b.sendChunk(leg, i, chunk, im.ReportData{MoreChunkedMessages: true}, chunkWaitHere); err != nil {
			return err
		}
	}
	body := chunks[len(chunks)-1]
	if len(chunks) > 1 {
		lastHdr := *requestHdr
		b.refreshAckCounter(&lastHdr, proto.ExchangeID, !proto.Initiator)
		requestHdr = &lastHdr
	}
	// Reliable: a lost InvokeResponse surfaces to the controller as
	// "Not Responding" (Apple Home) even though the command executed.
	// matter.js ships every non-standalone-ack reply on an MRP session
	// reliably (MessageExchange.ts:602); the ACK pump retransmits the
	// identical datagram until the peer acks. The response is a pure
	// outcome report, meeting sendReplyReliable's idempotency contract.
	if err := b.sendReplyReliable(src, requestHdr, proto, im.OpcodeInvokeResponse, body); err != nil {
		debugReplyError(b.logger, "send_invoke", src, err)
		return err
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	// Diagnose: capture Endpoint/Cluster/Command per InvokeRequest +
	// Status per InvokeResponse. Apple retransmit-loops on Invokes
	// whose response is malformed or contains an unexpected status,
	// so we need to see which command Apple insists on and what we
	// reply.
	reqPaths := make([]string, 0, len(req.Invokes))
	for _, ir := range req.Invokes {
		if ir.Path == nil {
			reqPaths = append(reqPaths, "no path")
			continue
		}
		at, _ := ir.Path.(im.ConcreteCommandPath)
		reqPaths = append(reqPaths, fmt.Sprintf("ep=%d cl=0x%04X cmd=0x%X", at.Endpoint, ir.Path.ClusterID(), ir.Path.CommandID()))
	}
	respStatuses := make([]string, 0, len(resp.Responses))
	for _, r := range resp.Responses {
		if r.IsStatus {
			respStatuses = append(respStatuses, fmt.Sprintf("status=%d (path=ep=%d cl=0x%04X cmd=0x%X)", r.Status.Status, r.Path.Endpoint, r.Path.Cluster, r.Path.Command))
		} else {
			respStatuses = append(respStatuses, fmt.Sprintf("cmd_data cmd=0x%X has_response=%v", r.Path.Command, r.HasResponse))
		}
	}
	b.logger.DebugContext(ctx, "matter.rx.im.invoke",
		slog.String("src", srcString(src)),
		slog.Int("responses", len(resp.Responses)),
		slog.Int("session_id", int(requestHdr.SessionID)),
		slog.Int("invoke_fabric_index", int(invokeSubject.Fabric)),
		slog.String("req_paths", strings.Join(reqPaths, ",")),
		slog.String("resp", strings.Join(respStatuses, ",")))
	return nil
}

// endWriteInteraction ends the Write interaction of key: its transaction
// leaves the exchange's table and gives back every hold, as matter.js's
// handleWriteRequest releases its held paths whichever way it leaves
// (packages/node/src/node/server/InteractionServer.ts:465-474 at db91886c,
// the disposal of `_held`). A transaction no longer in the table is a
// fresh one, whose release is a no-op.
func (b *Bridge) endWriteInteraction(key mrp.ExchangeKey) {
	b.chunkWriteTransaction(key, false).Release()
}

// dispatchTimedRequest handles a decoded TimedRequest.
// TimedRequest gates a follow-up Write / Invoke against a
// per-exchange deadline (Matter §8.7). The bridge captures
// the deadline in `exchangeRouting.timedDeadlines` so the next Write / Invoke
// on the same exchange can be checked against it; expired
// or missing-prior-TimedRequest cases are rejected via
// StatusResponse with the spec-mandated codes.
func (b *Bridge) dispatchTimedRequest(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, req im.TimedRequest) error {
	now := b.clk().Now()
	// A session that already has [maxPendingTimedRequests] timed
	// interactions waiting gets Busy and no deadline: without the bound
	// a session could register one entry per exchange id until the
	// deadlines ran out (review II, W2-conc-12). connectedhomeip answers
	// Busy when its pool of timed handlers is exhausted
	// (src/app/InteractionModelEngine.cpp:963-973 at 6170af84).
	if b.routing.pendingTimedRequests(requestHdr.SessionID, proto.ExchangeID, now) >= maxPendingTimedRequests {
		return b.replyTimedStatus(src, requestHdr, proto, "too_many_pending", contract.StatusBusy)
	}
	// A TimedRequest on an exchange whose timed window still runs ends
	// that window and is answered InvalidAction. Mirrors matter.js
	// packages/protocol/src/protocol/MessageExchange.ts:1088-1092 at
	// db91886c (startTimedInteraction stops the running timer and throws
	// "Timed interaction already running for this exchange"); connectedhomeip
	// src/app/TimedHandler.cpp:91-96 at 6170af84 answers anything but the
	// Invoke or Write the window waits for InvalidAction. A window that
	// expired is replaced.
	if b.timedWindowRunning(requestHdr.SessionID, proto.ExchangeID) {
		b.routing.timedDeadlines.Delete(timedKey{sessionID: requestHdr.SessionID, exchangeID: proto.ExchangeID})
		return b.replyTimedStatus(src, requestHdr, proto, "already_running", contract.StatusInvalidAction)
	}
	deadline := now.Add(time.Duration(req.TimeoutMs) * time.Millisecond)
	// Key on (sessionID, exchangeID) so a different session cannot
	// consume a deadline registered by another session.
	b.routing.timedDeadlines.Store(timedKey{sessionID: requestHdr.SessionID, exchangeID: proto.ExchangeID}, deadline)
	b.wakeAckPump() // the pump sweeps a deadline its follow-up never consumes
	// Reclaim abandoned deadlines at the site that creates them: a
	// controller whose follow-up Write / Invoke never arrives leaves an
	// entry nothing consumes, so the table would otherwise grow for the
	// daemon's whole uptime. Amortised — see [timedSweepInterval].
	b.routing.maybeSweepExpiredTimedDeadlines(now, clock.MonotonicOf(b.clk()))
	body, err := EncodeStatusResponse(im.StatusResponse{Status: contract.StatusSuccess})
	if err != nil {
		debugReplyError(b.logger, "encode_status", src, err)
		return err
	}
	// Reliable: this StatusResponse is the go-ahead the controller waits
	// for before sending its timed Write/Invoke (Matter §8.7). If it is
	// dropped the timed action never arrives and the exchange dies.
	// matter.js ships it reliably (MessageExchange.ts:602).
	if err := b.sendReplyReliable(src, requestHdr, proto, im.OpcodeStatusResponse, body); err != nil {
		debugReplyError(b.logger, "send_status", src, err)
		return err
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	b.logger.Debug("matter.rx.im.timed",
		slog.String("src", srcString(src)),
		slog.Int("timeout_ms", int(req.TimeoutMs)))
	return nil
}

// reportWrittenAttributes marks every attribute a write changed dirty for
// the subscriptions that cover it. (The dispatcher has already advanced
// the cluster's DataVersion: endpoint/dispatcher.go WriteAuthorized for a
// bridged endpoint, the server's own tracker for the root.) A write is a state change
// like any other: matter.js commits it to the behavior's state, whose
// Datasource advances the version and broadcasts the changed property to
// every subscriber (Datasource.ts). Without this a subscriber learned of a
// write — its own or another controller's — only when the cluster happened
// to fire a change notification of its own; a root attribute such as
// BasicInformation.NodeLabel was never reported at all. Found by the CHIP
// Python harness (TC-IDM-2.3 step 4).
//
// The attributes marked are the ones each successful write's verdict names
// ([im.WriteResult.Commit]): the written one only when it changed, and any
// other the write moved with it; a write with no verdict marks its written
// attribute. matter.js broadcasts only the properties a commit changed
// (packages/node/src/behavior/state/managed/Datasource.ts:1527 at
// db91886c, onChange with the change list; a name noted only when its
// value differs, :1692-1700) and advances no version for an equal value
// (:1672-1673), and the dispatcher left the version as it was.
func (b *Bridge) reportWrittenAttributes(results []im.WriteResult) {
	mgr := b.subscriptionManagerLocked()
	if mgr == nil {
		return
	}
	rec := recordOf(results)
	for _, p := range slices.Concat(rec.changed, rec.unjudged) {
		mgr.OnAttributeChanged(p)
	}
}

// invokedCluster names one cluster instance an invoke ran against.
type invokedCluster struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
}

// snapshotInvokedClusters reads every attribute of each cluster an invoke
// path reaches, before the commands run, and opens the commit of each
// ([invokeCommitTable]) that [Bridge.reportInvokeChanges] ends. A concrete
// path reaches its endpoint; a wildcard-endpoint path — a group command's
// only shape — every endpoint the command may run at ([commandEndpoints]),
// so its change is one commit for subscribers and the DataVersion as a
// concrete path's is (R2-P6-par-0401): matter.js runs and commits a
// wildcard-endpoint or group invoke per endpoint exactly as a concrete
// one, and the commit is what advances the DataVersion and announces the
// change (CommandInvokeResponse.ts:330-358, :493; Datasource.ts:1671-1673,
// :1527 at db91886c). A subscription manager is required for the
// comparison to matter; without one this is a no-op.
func (b *Bridge) snapshotInvokedClusters(ctx context.Context, d im.Dispatcher, req im.InvokeRequest) map[invokedCluster]map[datatype.AttributeID]attributeReading {
	if b.subscriptionManagerLocked() == nil {
		return nil
	}
	out := map[invokedCluster]map[datatype.AttributeID]attributeReading{}
	for _, inv := range req.Invokes {
		for _, endpoint := range commandEndpoints(ctx, d, inv.Path) {
			key := invokedCluster{endpoint, inv.Path.ClusterID()}
			if _, done := out[key]; !done {
				out[key] = readCluster(ctx, d, key)
			}
		}
	}
	for key := range out {
		b.wiring.beginInvoke(key)
	}
	return out
}

// commandTargetLister is the part of a dispatcher that names the
// endpoints a wildcard-endpoint command runs at
// (endpoint.TopologyDispatcher.CommandTargets).
type commandTargetLister interface {
	CommandTargets(path im.WildcardCommandPath, authorize im.CommandAuthorizer) []datatype.EndpointNumber
}

// commandEndpoints is the endpoints path may run at: its own for a
// concrete path; for a wildcard one every endpoint whose server accepts
// the command, narrowed to the group's endpoints for a group command. The
// access check is not asked — a snapshot of an endpoint the command then
// does not reach compares equal and reports nothing.
func commandEndpoints(ctx context.Context, d im.Dispatcher, path im.CommandPath) []datatype.EndpointNumber {
	wildcard, ok := path.(im.WildcardCommandPath)
	if !ok {
		if c, ok := path.(im.ConcreteCommandPath); ok {
			return []datatype.EndpointNumber{c.Endpoint}
		}
		return nil
	}
	lister, ok := d.(commandTargetLister)
	if !ok {
		return nil
	}
	targets := lister.CommandTargets(wildcard, nil)
	if subject := contract.SubjectOf(ctx); subject.IsGroup() {
		targets = slices.DeleteFunc(slices.Clone(targets), func(e datatype.EndpointNumber) bool { return !slices.Contains(subject.Group.Endpoints, e) })
	}
	return targets
}

// invokeCommitTable makes a command one commit with one DataVersion
// advance (review II, R2-P2-dr-req-03). A cluster server that reports its
// own changes — [contract.AttributeChangeNotifier], [contract.ChangeNotifier]
// — would advance the version on each report, and the before/after
// comparison of [Bridge.reportInvokeChanges] once more. While a command
// runs against a cluster instance, its servers' reports are held here
// instead of advancing the version and marking the attributes dirty; the
// command's end advances once and marks the held attributes with the
// compared ones (matter.js packages/node/src/behavior/state/managed/
// Datasource.ts:1662-1673 at db91886c: a commit notes each changed
// property, then advances the version once). A report outside a command is not held. Nothing is reported
// before the version moves, so no report carries the command's change at
// the version before it.
type invokeCommitTable struct {
	mu   sync.Mutex
	open map[invokedCluster]*invokeCommit
}

// invokeCommit is one cluster instance's open commit: the commands
// running against it and the attributes its servers reported meanwhile.
type invokeCommit struct {
	running int
	held    []datatype.AttributeID
	// advance: a server changed an attribute meanwhile whose report waits
	// for its throttle ([Bridge.quieterChanged]); the commit advances the
	// version for it without marking it dirty.
	advance bool
}

// begin opens (or joins) the commit of key for one command.
func (t *invokeCommitTable) begin(key invokedCluster) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open == nil {
		t.open = make(map[invokedCluster]*invokeCommit)
	}
	c, ok := t.open[key]
	if !ok {
		c = &invokeCommit{}
		t.open[key] = c
	}
	c.running++
}

// hold records attrs as changed in the commit of (endpoint, cluster) and
// reports true when one is open; false leaves the change to the caller.
func (t *invokeCommitTable) hold(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attrs []datatype.AttributeID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.open[invokedCluster{endpoint, cluster}]
	if !ok {
		return false
	}
	for _, attr := range attrs {
		if !slices.Contains(c.held, attr) {
			c.held = append(c.held, attr)
		}
	}
	return true
}

// end ends one command's part in the commit of key and returns the
// attributes held so far and whether an advance without a report is owed
// ([invokeCommitTable.advanceAtEnd]); the commit closes with its last
// command.
func (t *invokeCommitTable) end(key invokedCluster) (held []datatype.AttributeID, advance bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.open[key]
	if !ok {
		return nil, false
	}
	held, advance = c.held, c.advance
	c.held, c.advance = nil, false
	c.running--
	if c.running <= 0 {
		delete(t.open, key)
	}
	return held, advance
}

// reportInvokeChanges marks dirty every attribute whose value a command
// changed or whose server reported it changed while the command ran
// ([invokeCommitTable]), after advancing the cluster's DataVersion once,
// and ends the commits [Bridge.snapshotInvokedClusters] opened. A command is a
// state change like a write: matter.js commits whatever the command handler
// assigned to the behavior's state, and its Datasource advances the version
// and reports the changed properties (Datasource.ts). Root servers here
// change their state inside MatterInvoke without a change notification —
// GeneralCommissioning's Breadcrumb on ArmFailSafe, OperationalCredentials'
// Fabrics on AddNOC — so without this comparison no subscriber ever saw
// those changes. Found by the CHIP Python harness (TC-IDM-1.5 subscribes to
// Breadcrumb and arms the fail-safe). The comparison is by value
// ([attributeReading]), as matter.js's Datasource deep-compares.
func (b *Bridge) reportInvokeChanges(ctx context.Context, d im.Dispatcher, before map[invokedCluster]map[datatype.AttributeID]attributeReading) {
	if len(before) == 0 {
		return
	}
	// A manager detached while the command ran still gets the advance:
	// the commit changed the cluster whether or not anyone subscribes, and
	// a later read with a DataVersionFilter must see it; only the marks
	// need a manager (N-findev-2).
	mgr := b.subscriptionManagerLocked()
	topo := b.Topology()
	// Each commit ends after its cluster's read, so a report between the
	// two is returned by end, not taken twice. A read that panics still
	// ends every commit not ended yet — its own and those after it — and
	// what their servers reported while the command ran is reported without
	// the comparison: an open commit would hold every later report of its
	// cluster (review II, R2-P2-rr-dev-04).
	ended := make(map[invokedCluster]bool, len(before))
	defer func() {
		type endedCommit struct {
			held    []datatype.AttributeID
			advance bool
		}
		left := make(map[invokedCluster]endedCommit)
		for key := range before {
			if !ended[key] {
				ended[key] = true
				var e endedCommit
				e.held, e.advance = b.wiring.endInvoke(key)
				left[key] = e
			}
		}
		for key, e := range left {
			reportCommandChange(topo, mgr, key, e.held, e.advance)
		}
	}()
	for key, old := range before {
		now := readCluster(ctx, d, key)
		changed, advance := b.wiring.endInvoke(key)
		ended[key] = true
		selfReported := selfReportedAttributes(topo, key)
		for attr, v := range now {
			if attr >= 0xFFF8 || selfReported[attr] {
				continue
			}
			if prev, ok := old[attr]; ok && prev.equal(v) {
				continue
			}
			if !slices.Contains(changed, attr) {
				changed = append(changed, attr)
			}
		}
		reportCommandChange(topo, mgr, key, changed, advance)
	}
}

// reportCommandChange advances key's DataVersion once and marks changed
// dirty; advance owes the advance with nothing to mark — a quieter
// attribute whose report waits for its throttle — and nothing changed
// without it moves nothing. A nil mgr advances without marking. matter.js advances the version at the commit
// that changed a value, a quieter one's included
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at
// db91886c).
func reportCommandChange(topo *endpointpkg.Topology, mgr *subscription.Manager, key invokedCluster, changed []datatype.AttributeID, advance bool) {
	if len(changed) == 0 && !advance {
		return
	}
	if topo != nil {
		if ep := topo.FindByID(key.endpoint); ep != nil {
			ep.BumpDataVersionOf(key.cluster)
		}
	}
	if mgr == nil {
		return
	}
	for _, attr := range changed {
		mgr.OnAttributeChanged(im.ConcreteAttributePath{
			Endpoint: key.endpoint, Cluster: key.cluster, Attribute: attr,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		})
	}
}

// selfReportedAttributes lists the attributes the invoked cluster's server
// reports by itself ([contract.ClusterDescription]): a quieter
// attribute a transition moves, or RemainingTime. Their reports follow
// the server's own rules, as matter.js reports a quieter property only
// when its QuietEvent emits, so the before/after comparison leaves them
// out.
func selfReportedAttributes(topo *endpointpkg.Topology, key invokedCluster) map[datatype.AttributeID]bool {
	if topo == nil {
		return nil
	}
	ep := topo.FindByID(key.endpoint)
	if ep == nil {
		return nil
	}
	for _, srv := range endpointpkg.ClusterServers(ep) {
		if srv == nil || srv.MatterDescribe().ID != key.cluster {
			continue
		}
		self := srv.MatterDescribe().SelfReported
		if len(self) == 0 {
			return nil
		}
		out := map[datatype.AttributeID]bool{}
		for _, attr := range self {
			out[attr] = true
		}
		return out
	}
	return nil
}

// readCluster reads every attribute of one cluster instance and captures
// each value for comparison.
//
// The snapshot is the bridge's own and is never delivered, so it reads
// without the request behind the command: a request-free read sees every
// attribute whole — no access check, no read-access refusal, no fabric
// filter — and a change the command makes is seen whoever invoked it; each
// subscriber's report stays filtered by its own request (fable-read-6a-gate
// §6).
func readCluster(_ context.Context, d im.Dispatcher, key invokedCluster) map[datatype.AttributeID]attributeReading {
	out := map[datatype.AttributeID]attributeReading{}
	path := im.ConcreteAttributePath{Endpoint: key.endpoint, Cluster: key.cluster, HasEndpoint: true, HasCluster: true}
	//nolint:contextcheck // the snapshot reads without the request behind the command (above)
	for _, r := range d.Read(context.Background(), contract.InternalSubject(), path) {
		if r.Status == contract.StatusSuccess {
			out[r.Path.Attribute] = readingOf(r.Value)
		}
	}
	return out
}

// chunkInvokeResponse encodes an InvokeResponse into one message, or — when
// its responses do not fit one — into as many as needed, every one but the
// last carrying MoreChunkedMessages. Responses are never split. Mirrors
// matter.js InteractionServer invoke chunking (the InvokeResponse split by
// maxPayloadSize between responses,
// packages/node/src/node/server/InteractionServer.ts:1130-1158 at db91886c).
//
// A single response too large for a message on its own (hardCap, from
// udp.MaxDatagramSize over UDP) is replaced by a ResourceExhausted status
// for its path — after the command ran. That is this module's own answer:
// matter.js has none, it pushes a lone response whatever its size and sends
// the oversized message over UDP with a warning ("This only works if both
// nodes support it"), throwing MessageTooLargeError over TCP
// (packages/protocol/src/protocol/MessageChannel.ts:106-116); here the UDP
// listener refuses a datagram above its cap, so the controller would get
// nothing at all. Found by the CHIP Python harness
// (TC-IDM-1.4 step 11 batches two commands whose responses exceed one
// message).
//
// Every response is resolved once first, in isolation
// ([reportchunk.ResolveInvoke]): one whose encoder panics, leaves a
// container open, writes other than one element or tags a container's
// members against the container's rule is answered FAILURE on
// req's command path with its CommandRef and logged at ERROR on logger
// (nil: not logged); the command has run and its effect stays (#625).
func chunkInvokeResponse(logger *slog.Logger, req im.InvokeRequest, resp im.InvokeResponse, budget, hardCap int) ([][]byte, error) { //nolint:unparam // the budget is the caller's; the tests pin the split at the production one
	resp = reportchunk.ResolveInvoke(req, resp, defaultCommandFieldsWriter, invokeEncodeFailureLogger(logger))
	whole, err := EncodeInvokeResponse(resp)
	if err != nil {
		return nil, err
	}
	if len(whole) <= budget || len(resp.Responses) <= 1 {
		if len(whole) > hardCap && len(resp.Responses) == 1 {
			resp.Responses[0] = oversizedInvokeEntry(resp.Responses[0])
			whole, err = EncodeInvokeResponse(resp)
			if err != nil {
				return nil, err
			}
		}
		return [][]byte{whole}, nil
	}
	var chunks [][]byte
	cur := im.InvokeResponse{SuppressResponse: resp.SuppressResponse}
	flush := func(more bool) error {
		cur.MoreChunkedMessages = more
		body, err := EncodeInvokeResponse(cur)
		if err != nil {
			return err
		}
		chunks = append(chunks, body)
		cur = im.InvokeResponse{SuppressResponse: resp.SuppressResponse}
		return nil
	}
	for _, ent := range resp.Responses {
		trial := cur
		trial.Responses = append(append([]im.InvokeResponseEntry(nil), cur.Responses...), ent)
		trial.MoreChunkedMessages = true
		body, err := EncodeInvokeResponse(trial)
		if err != nil {
			return nil, err
		}
		if len(body) > budget && len(cur.Responses) > 0 {
			if err := flush(true); err != nil {
				return nil, err
			}
			trial = im.InvokeResponse{SuppressResponse: resp.SuppressResponse, Responses: []im.InvokeResponseEntry{ent}, MoreChunkedMessages: true}
			if body, err = EncodeInvokeResponse(trial); err != nil {
				return nil, err
			}
		}
		if len(body) > hardCap {
			ent = oversizedInvokeEntry(ent)
		}
		cur.Responses = append(cur.Responses, ent)
	}
	if err := flush(false); err != nil {
		return nil, err
	}
	return chunks, nil
}

// oversizedInvokeEntry answers a response that cannot fit a message with
// ResourceExhausted for its path.
func oversizedInvokeEntry(ent im.InvokeResponseEntry) im.InvokeResponseEntry {
	return im.InvokeResponseEntry{
		Path: ent.Path, CommandRef: ent.CommandRef, HasCommandRef: ent.HasCommandRef,
		IsStatus: true, Status: im.StatusIB{Status: contract.StatusResourceExhausted},
	}
}

// rootCommissioningDispatcher is the endpoint dispatcher of one invoke
// request that hands the session's [contract.CommissioningSession] to a
// command of OperationalCredentials on endpoint 0 and to no other: a
// server of another cluster, or on another endpoint, never reaches the
// session's owner (review of PR A, R1). The scope is the resolved concrete
// path: a wildcard-endpoint command of OperationalCredentials gets the
// session where it runs on endpoint 0 and nowhere else
// ([rootCommissioningDispatcher.InvokeAuthorized], review of PR A, R8).
type rootCommissioningDispatcher struct {
	*endpointpkg.TopologyDispatcher
	session commissioningSession
}

// The root's commissioning dispatcher is the dispatcher it wraps, every
// capability included.
var (
	_ im.GroupDispatcher  = rootCommissioningDispatcher{}
	_ im.EndpointExpander = rootCommissioningDispatcher{}
	_ im.CommandTargeter  = rootCommissioningDispatcher{}
	_ im.EventPathChecker = rootCommissioningDispatcher{}
)

// Invoke implements [im.Dispatcher].
func (d rootCommissioningDispatcher) Invoke(ctx context.Context, subject contract.Subject, path im.ConcreteCommandPath, fields any) im.InvokeResult {
	if path.Endpoint == 0 && path.Cluster == opcredsdef.ClusterID {
		ctx = contract.WithCommissioningSession(ctx, d.session)
	}
	return d.TopologyDispatcher.Invoke(ctx, subject, path, fields)
}

// InvokeAuthorized implements [im.AuthorizingInvoker] with the scope of
// [rootCommissioningDispatcher.Invoke] on each resolved concrete path: a
// wildcard-endpoint command of OperationalCredentials runs on endpoint 0
// with the session and on every other endpoint without it. matter.js moves
// the session onto the new fabric in the server, whichever path the AddNOC
// came by (review of PR A, R8; Fable's read, fact-pr-a-fixes-read.md V,
// low 1). The expansion is the topology dispatcher's, in two passes that
// partition its targets — endpoint 0, which the expansion visits first,
// then the rest — so the results keep their order and authorize is asked
// once per endpoint, in that order, as one pass asks it.
func (d rootCommissioningDispatcher) InvokeAuthorized(ctx context.Context, subject contract.Subject, path im.WildcardCommandPath, fields any, authorize im.CommandAuthorizer) []im.InvokeResult {
	if path.Cluster != opcredsdef.ClusterID {
		return d.TopologyDispatcher.InvokeAuthorized(ctx, subject, path, fields, authorize)
	}
	only := func(root bool) im.CommandAuthorizer {
		return func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, command datatype.CommandID) contract.Status {
			if (endpoint == 0) != root {
				return contract.StatusUnsupportedEndpoint
			}
			if authorize == nil {
				return contract.StatusSuccess
			}
			return authorize(endpoint, cluster, command)
		}
	}
	results := d.TopologyDispatcher.InvokeAuthorized(contract.WithCommissioningSession(ctx, d.session), subject, path, fields, only(true))
	return append(results, d.TopologyDispatcher.InvokeAuthorized(ctx, subject, path, fields, only(false))...)
}

// withCommissioningSession returns dispatcher as the request on sessionID
// dispatches its commands through ([rootCommissioningDispatcher]); a
// dispatcher other than the topology's hands no command the session.
func (b *Bridge) withCommissioningSession(dispatcher im.Dispatcher, sessionID datatype.SessionID) im.Dispatcher {
	td, ok := dispatcher.(*endpointpkg.TopologyDispatcher)
	if !ok || td == nil {
		return dispatcher
	}
	return rootCommissioningDispatcher{TopologyDispatcher: td, session: commissioningSession{b: b, sessionID: sessionID}}
}

// commissioningSession is the bridge's [contract.CommissioningSession]
// for a command that arrived on sessionID.
type commissioningSession struct {
	b         *Bridge
	sessionID datatype.SessionID
}

// errFabricNotHeld is [commissioningSession.AdoptFabric] for a fabric the
// root's OperationalCredentials does not list.
var errFabricNotHeld = errors.New("bridge: the fabric is not one the node holds")

// AdoptFabric moves the PASE session the command arrived on onto fabric —
// chip calls SecureSession::AdoptFabricIndex — through the session
// registry ([SessionRegistry.AdoptFabricIndex]); a CASE session, the
// unsecured id 0 or a bridge without a registry leaves it as it is. The
// session stays a PASE session (its implicit Administer grant and the
// PASE-only rules still apply). A fabric the root's OperationalCredentials
// does not list in its Fabrics attribute ([Bridge.rootHoldsFabric]) is
// refused with [errFabricNotHeld], fabric 0 among them.
func (c commissioningSession) AdoptFabric(fabric datatype.FabricIndex) error {
	b := c.b
	if c.sessionID == 0 || !b.sessionIsPASE(c.sessionID) {
		return nil
	}
	if fabric == 0 || !b.rootHoldsFabric(fabric) {
		return fmt.Errorf("%w: fabric index %d", errFabricNotHeld, fabric)
	}
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		return nil
	}
	if err := reg.AdoptFabricIndex(c.sessionID, fabric); err != nil {
		b.logger.Debug("matter.rx.im.addnoc.adopt_failed",
			slog.Int("session_id", int(c.sessionID)), slog.Any("err", err))
		return nil
	}
	// The session moved from fabric 0 to fabric: the sessions.open
	// gauge's sets move with it.
	b.recordSessionsOpen(b.runValues())
	return nil
}

// rootHoldsFabric reports whether the root's OperationalCredentials lists
// fabric in its Fabrics attribute, read whole (not fabric-filtered) and
// decoded through the attribute's generated definition — the fabric table
// as any OperationalCredentials server, a host's own included, serves it.
// No such server, a read that fails or a value that does not decode is
// false.
func (b *Bridge) rootHoldsFabric(fabric datatype.FabricIndex) bool {
	b.mu.RLock()
	servers := b.rootClusters
	b.mu.RUnlock()
	for _, s := range servers {
		if s.MatterDescribe().ID != opcredsdef.ClusterID {
			continue
		}
		v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opcredsdef.AttrFabrics)
		if !ok {
			return false
		}
		raw, err := AttributeValueTLV(v)
		if err != nil {
			return false
		}
		dec := tlv.NewDecoder(raw)
		el, err := dec.Next()
		if err != nil || !el.IsContainer {
			return false
		}
		n, err := spec.ReadContainer(dec, el)
		if err != nil {
			return false
		}
		decoded, err := spec.DecodeAttribute(spec.Lookup(opcredsdef.ClusterID), opcredsdef.AttrFabrics, n)
		if err != nil {
			return false
		}
		list, _ := decoded.(spec.List[opcredsdef.FabricDescriptorStruct])
		for i := range list {
			if list[i].FabricIndex == fabric {
				return true
			}
		}
		return false
	}
	return false
}

// lookupSession is the live session of the id, nil for none (or the
// unsecured id 0).
// endWriteChunk is [exchangeRouting.endWriteChunk] for a chunk of the
// session key names, then ends the session's chunked writes when the
// session is gone: a chunk that announces more and stored its transaction
// after the session's close dropped the table's entries
// ([exchangeRouting.dropSessionWriteTxs]) would otherwise keep its hold
// until a later write's sweep (N-req3-1). Without a session registry
// nothing is known to be gone.
func (b *Bridge) endWriteChunk(key mrp.ExchangeKey, tx *im.WriteTransaction, more bool) {
	b.routing.endWriteChunk(key, tx, more)
	if !more {
		return
	}
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	if lookup == nil {
		return
	}
	if _, live := lookup.Lookup(key.SessionID); !live {
		b.routing.dropSessionWriteTxs(key.SessionID)
	}
}

func (b *Bridge) lookupSession(sessionID datatype.SessionID) *channel.Session {
	if sessionID == 0 {
		return nil
	}
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	if lookup == nil {
		return nil
	}
	sess, ok := lookup.Lookup(sessionID)
	if !ok {
		return nil
	}
	return sess
}

// sessionAttestationChallenge returns the attestation challenge of the
// session an invoke arrived on, as the session registry names it
// ([SessionRegistry.AttestationChallengeFor]); none without a registry.
func (b *Bridge) sessionAttestationChallenge(sessionID datatype.SessionID) ([]byte, bool) {
	if sessionID == 0 {
		return nil, false
	}
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		return nil, false
	}
	return reg.AttestationChallengeFor(sessionID)
}

// deferReportsFor holds off the next report of every subscription that
// selects an endpoint the invoke dispatches to, by DelayMinMs plus a
// random jitter below DelayJitterWindowMs: matter.js InteractionServer
// #deferReports, run before dispatch whether or not the commands succeed.
// The endpoints are those a command passes its checks on — access, fabric
// scope, timed quality, existence — and those a wildcard-endpoint command
// expands to ([im.DispatchEndpoints]); a command that fails its checks
// defers nothing (matter.js CommandInvokeResponse's dispatch endpoints,
// packages/protocol/src/action/server/CommandInvokeResponse.ts:159-165,
// :297 at db91886c). matter.js gates this behind its "delay-report-data"
// forward feature, which its own CHIP test support switches on
// (TC-IDM-1.5); the module acts on it always (BD-Matter-DelayReportData).
func (b *Bridge) deferReportsFor(ctx context.Context, dispatcher im.Dispatcher, req im.InvokeRequest) {
	mgr := b.subscriptionManagerLocked()
	if mgr == nil {
		return
	}
	endpoints := im.DispatchEndpoints(ctx, dispatcher, contract.SubjectOf(ctx), req)
	delay := time.Duration(req.DelayReportData.DelayMinMs) * time.Millisecond
	if w := req.DelayReportData.DelayJitterWindowMs; w > 0 {
		delay += time.Duration(rand.IntN(int(w))) * time.Millisecond //nolint:gosec // a report jitter, not a secret
	}
	mgr.DeferReports(endpoints, delay)
}
