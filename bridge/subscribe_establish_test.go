// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// White-box tests locking in the acceptance side of the Subscribe
// matched-path gate (subscribe.go handleSubscribeRequest,
// subscribe_dispatch.go newPrimingSource): a Subscribe that matches
// at least one path establishes normally (initial ReportData +
// SubscribeResponse, subscription registered), and — the regression
// this file exists to guard — an all-cached re-subscribe (every
// matched cluster suppressed by a DataVersionFilter) still establishes
// rather than being misclassified as "matched nothing". The matched
// count ([primingSource.matched]) is taken BEFORE DataVersionFilter
// suppression specifically so this case does not misfire; see matter.js
// ServerSubscription.ts:727-731 at effbe2151. Companion to subscribe_reject_test.go
// (the rejection side of the same gate).

package bridge

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// answerReportChunks does what a real controller does with each
// Subscribe-Initial ReportData chunk: it answers with an IM
// StatusResponse(Success). Since the chunk loop abandons the
// interaction when a chunk goes unanswered (matter.js
// InteractionMessenger.ts:853-858 waitForSuccess →
// MessageExchange.ts:894-920 at effbe2151), a peer that only reads never reaches the
// SubscribeResponse — so the reader and the request must run
// concurrently. The returned channel carries the opcodes the peer saw,
// in order, and closes when the peer's read deadline expires.
//
// The wait is keyed on the outbound datagram's own (session, exchange,
// Initiator) triple, which is exactly what sendReplyOpts stamps
// (reply.go:153) and what armStatusResponseWait registers.
func answerReportChunks(b *Bridge, peerConn deadlineConn) <-chan uint8 {
	opcodes := make(chan uint8, 8)
	go func() {
		defer close(opcodes)
		for {
			hdr, rproto, err := readSubscribeReply(b, peerConn, 2*time.Second)
			if err != nil {
				return
			}
			opcodes <- rproto.Opcode
			if rproto.Opcode == im.OpcodeReportData {
				b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: rproto.ExchangeID, Initiator: rproto.Initiator}, contract.StatusSuccess)
			}
		}
	}()
	return opcodes
}

// readSubscribeReply reads the next datagram the bridge sent to the peer
// within d and returns its headers; on the PASE test session the reply is
// sealed and is opened first.
func readSubscribeReply(b *Bridge, peerConn deadlineConn, d time.Duration) (message.Header, message.ProtocolHeader, error) {
	_ = peerConn.SetReadDeadline(time.Now().Add(d))
	rbuf := make([]byte, 1500)
	n, _, err := peerConn.ReadFromUDP(rbuf)
	if err != nil {
		return message.Header{}, message.ProtocolHeader{}, err
	}
	got := rbuf[:n]
	hdr, hdrLen, err := message.UnmarshalHeader(got)
	if err != nil {
		return message.Header{}, message.ProtocolHeader{}, err
	}
	b.mu.RLock()
	pase, isPASE := b.sessions.(paseTestLookup)
	b.mu.RUnlock()
	if isPASE {
		plain, _, err := pase.peer.Decrypt(&hdr, got[hdrLen:])
		if err != nil {
			return message.Header{}, message.ProtocolHeader{}, err
		}
		got = append(append([]byte{}, got[:hdrLen]...), plain...)
	}
	rproto, _, err := message.UnmarshalProtocolHeader(got[hdrLen:])
	return hdr, rproto, err
}

// nextSubscribeOpcode takes the next opcode the peer observed, failing
// the test when none arrives.
func nextSubscribeOpcode(t *testing.T, opcodes <-chan uint8) uint8 {
	t.Helper()
	op, ok := recvWithin(t, opcodes, 3*time.Second, "the next datagram")
	if !ok {
		t.Fatal("peer saw no further datagram before its read deadline")
	}
	return op
}

// TestHandleSubscribeRequest_MatchingPath_EstablishesAndReplies is the
// positive control for the matched-path gate: a Subscribe naming a
// real (endpoint, cluster, attribute) — AccessControl.ACL on the root
// endpoint, mounted via newACLTestBridge the same way
// subscribe_acl_test.go exercises readAuthorizedResults — matches
// exactly one path and must establish: initial ReportData chunk, then
// SubscribeResponse, with the subscription registered in the manager.
func TestHandleSubscribeRequest_MatchingPath_EstablishesAndReplies(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{} // PASE bypasses ACL entirely; empty entries is fine.
		b, nw := newACLTestBridgeNet(t, fake)
		mgr := subscription.NewManager(subscription.Config{}, nil)
		b.AttachSubscriptionManager(mgr)
		attachPASETestPeer(t, b) // the PASE auth mode, not fabric 0, grants

		peerConn, peerAddr := newSubscribeTestPeer(t, nw)
		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 102}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		req := im.SubscribeRequest{
			AttributeRequests:  []im.ConcreteAttributePath{accessControlACLPath()},
			MinIntervalFloor:   0,
			MaxIntervalCeiling: 60,
		}

		opcodes := answerReportChunks(b, peerConn)
		done := make(chan error, 1)
		go func() {
			done <- b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req)
		}()

		if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeReportData {
			t.Fatalf("first reply opcode = 0x%02X, want ReportData (0x%02X)", op, im.OpcodeReportData)
		}
		if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeSubscribeResponse {
			t.Fatalf("second reply opcode = 0x%02X, want SubscribeResponse (0x%02X)", op, im.OpcodeSubscribeResponse)
		}
		if err := <-done; err != nil {
			t.Fatalf("handleSubscribeRequest: %v", err)
		}
		if n := mgr.Active(); n != 1 {
			t.Errorf("mgr.Active() = %d, want 1 — a Subscribe matching a real path must register", n)
		}
	})
}

// TestHandleSubscribeRequest_PrimingReportRefused_EstablishesNothing: the
// peer answers the priming report's chunk with
// StatusResponse(INVALID_SUBSCRIPTION) — the answer a matter.js client
// gives the priming report of a cancelled subscribe, as
// notes/parity/pin-lifts.md records for matter.js #4777 — and the
// Subscribe ends there: the handler returns the rejection, no
// SubscribeResponse follows the chunk, and the subscription admitted for
// the priming is gone. Mirrors matter.js InteractionMessenger.ts:858,
// where the chunk's status is awaited with `waitForSuccess` (it throws on
// any status but Success), and InteractionServer.ts:834-840, both at
// effbe2151, where a failed sendInitialReport closes the subscription and
// rethrows, so the SubscribeResponse is never sent.
func TestHandleSubscribeRequest_PrimingReportRefused_EstablishesNothing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newACLTestBridgeNet(t, &aclStoreFake{})
		mgr := subscription.NewManager(subscription.Config{}, nil)
		b.AttachSubscriptionManager(mgr)
		attachPASETestPeer(t, b)

		peerConn, peerAddr := newSubscribeTestPeer(t, nw)
		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 102}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		req := im.SubscribeRequest{
			AttributeRequests:  []im.ConcreteAttributePath{accessControlACLPath()},
			MaxIntervalCeiling: 60,
		}

		done := make(chan error, 1)
		go func() {
			done <- b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req)
		}()

		chunkHdr, chunk, err := readSubscribeReply(b, peerConn, 3*time.Second)
		if err != nil {
			t.Fatalf("no priming report: %v", err)
		}
		if chunk.Opcode != im.OpcodeReportData {
			t.Fatalf("first reply opcode = 0x%02X, want ReportData (0x%02X)", chunk.Opcode, im.OpcodeReportData)
		}
		if n := mgr.Active(); n != 1 {
			t.Fatalf("mgr.Active() = %d while the priming report is out, want 1 (admitted before its data is read)", n)
		}
		b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: chunkHdr.SessionID, ExchangeID: chunk.ExchangeID, Initiator: chunk.Initiator}, contract.StatusInvalidSubscription)

		if err := <-done; !errors.Is(err, errChunkRejected) {
			t.Fatalf("handleSubscribeRequest = %v, want the chunk's rejection", err)
		}
		// The handler has returned, so whatever it sent is on the socket.
		if _, after, err := readSubscribeReply(b, peerConn, 100*time.Millisecond); err == nil {
			t.Errorf("opcode 0x%02X followed the refused priming report, want nothing (no SubscribeResponse, no further chunk)", after.Opcode)
		} else if nerr, ok := errors.AsType[net.Error](err); !ok || !nerr.Timeout() {
			t.Errorf("reading after the refusal: %v, want a read timeout", err)
		}
		if n := mgr.Active(); n != 0 {
			t.Errorf("mgr.Active() = %d after the refused priming report, want 0", n)
		}
	})
}

// TestHandleSubscribeRequest_DataVersionFilterFullSuppression_StillEstablishes
// is the regression guard for the "matched BEFORE suppression" ordering
// in the priming source: a Subscribe whose only matched path is fully
// suppressed by a DataVersionFilter (the controller's cached version
// equals the cluster's current version, so the attribute is omitted
// from the initial report) must still establish — an all-cached
// re-subscribe is legitimate, not a "matches nothing" Subscribe.
// Mirrors matter.js ServerSubscription.ts:727-731 at effbe2151: the matched-path
// count that gates rejection is computed from path resolution, not from
// what survives DataVersionFilter filtering.
//
// Constructed hermetically: mounts the real cluster/core.AccessControl
// server (which embeds contract.DataVersionTracker, matching production
// wiring) via newACLTestBridge, reads its actual current DataVersion
// through readAuthorizedResults, then subscribes with a
// DataVersionFilter that names that exact version — reproducing
// exactly what a real controller's cache-hit re-subscribe looks like on
// the wire.
func TestHandleSubscribeRequest_DataVersionFilterFullSuppression_StillEstablishes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{}
		b, nw := newACLTestBridgeNet(t, fake)
		mgr := subscription.NewManager(subscription.Config{}, nil)
		b.AttachSubscriptionManager(mgr)

		attachPASETestPeer(t, b) // the PASE auth mode, not fabric 0, grants
		path := accessControlACLPath()
		results := b.readAuthorizedResults(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), b.Dispatcher(), path)
		if len(results) != 1 || results[0].Status != contract.StatusSuccess {
			t.Fatalf("precondition: want exactly 1 successful read of AccessControl.ACL, got %+v", results)
		}
		dv := results[0].DataVersion
		// contract.DataVersionTracker seeds a uniformly-random non-zero
		// uint32 (see pkg/hmtypes/dataversion.go); the DataVersionFilter
		// suppression guard of the priming source only fires for
		// DataVersion > 1 (the sentinel floor for clusters without
		// per-instance tracking). A value <= 1 here would mean the random
		// seed degenerated or AccessControl stopped tracking its own
		// DataVersion — either way the test cannot exercise suppression and
		// must fail loudly rather than silently pass on an empty report for
		// the wrong reason.
		if dv <= 1 {
			t.Fatalf("precondition: AccessControl DataVersion = %d, want > 1", dv)
		}

		peerConn, peerAddr := newSubscribeTestPeer(t, nw)
		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 103}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		req := im.SubscribeRequest{
			AttributeRequests: []im.ConcreteAttributePath{path},
			DataVersionFilters: []im.DataVersionFilter{
				{Endpoint: path.Endpoint, Cluster: path.Cluster, DataVersion: dv},
			},
			MinIntervalFloor:   0,
			MaxIntervalCeiling: 60,
		}

		opcodes := answerReportChunks(b, peerConn)
		done := make(chan error, 1)
		go func() {
			done <- b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req)
		}()

		// Must still be ReportData (suppressed to zero AttributeReports) then
		// SubscribeResponse — NOT StatusResponse(InvalidAction). If
		// the priming source's matched count were computed AFTER suppression
		// instead of before, this all-cached re-subscribe would misfire into
		// rejectSubscribeInvalidAction here.
		if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeReportData {
			t.Fatalf("first reply opcode = 0x%02X, want ReportData (0x%02X) — an all-cached re-subscribe must still establish", op, im.OpcodeReportData)
		}
		if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeSubscribeResponse {
			t.Fatalf("second reply opcode = 0x%02X, want SubscribeResponse (0x%02X)", op, im.OpcodeSubscribeResponse)
		}
		if err := <-done; err != nil {
			t.Fatalf("handleSubscribeRequest: %v", err)
		}
		if n := mgr.Active(); n != 1 {
			t.Errorf("mgr.Active() = %d, want 1 — a fully-suppressed but matched Subscribe must still register", n)
		}
	})
}
