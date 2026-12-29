// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// White-box tests for the bounds on one Read / Subscribe interaction:
// the path ceiling and the per-chunk StatusResponse wait. Lives in
// package bridge to reach the receive pipeline directly.

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// decodeStatusResponsePayload reads the Status of an IM StatusResponse
// body.
func decodeStatusResponsePayload(t *testing.T, payload []byte) contract.Status {
	t.Helper()
	sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(payload))
	if err != nil {
		t.Fatalf("UnmarshalStatusResponseTLV: %v", err)
	}
	return sr.Status
}

// TestReadRequestAbovePathCeilingIsRejectedWithPathsExhausted pins the
// hard acceptance ceiling on read paths: matter.js
// InteractionServer.ts:93 MAX_READ_PATHS = 10 000, rejected at
// :375-381 at 2fc8945be with a top-level StatusResponse(PathsExhausted) before any
// path is expanded.
func TestReadRequestAbovePathCeilingIsRejectedWithPathsExhausted(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 79
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)

		enc := tlv.NewEncoder()
		im.ReadRequest{AttributeRequests: make([]im.ConcreteAttributePath, im.MaxReadPaths+1)}.MarshalTLV(enc, versiontest.IM())
		payload, err := enc.Bytes()
		if err != nil {
			t.Fatalf("ReadRequest.MarshalTLV: %v", err)
		}
		request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeReadRequest, ExchangeID: 0x2101, Initiator: true,
		}, payload)
		if err := b.dispatch(context.Background(), request, peerAddr); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		proto, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
		if !ok {
			t.Fatal("no reply reached the peer")
		}
		if proto.Opcode != im.OpcodeStatusResponse {
			t.Fatalf("reply opcode = %#x, want StatusResponse %#x (the oversized read was served instead of rejected)", proto.Opcode, im.OpcodeStatusResponse)
		}
		if got := decodeStatusResponsePayload(t, body); got != contract.StatusPathsExhausted {
			t.Errorf("status = %v, want PathsExhausted", got)
		}
	})
}

// TestSubscribeRequestAbovePathCeilingIsRejectedWithPathsExhausted is
// the Subscribe twin (InteractionServer.ts:94 MAX_SUBSCRIBE_PATHS,
// :645-651 at 2fc8945be).
func TestSubscribeRequestAbovePathCeilingIsRejectedWithPathsExhausted(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 80
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)

		enc := tlv.NewEncoder()
		im.SubscribeRequest{
			MaxIntervalCeiling: 60,
			AttributeRequests:  make([]im.ConcreteAttributePath, im.MaxReadPaths+1),
		}.MarshalTLV(enc, versiontest.IM())
		payload, err := enc.Bytes()
		if err != nil {
			t.Fatalf("SubscribeRequest.MarshalTLV: %v", err)
		}
		request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeSubscribeRequest, ExchangeID: 0x2102, Initiator: true,
		}, payload)
		if err := b.dispatch(context.Background(), request, peerAddr); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		proto, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
		if !ok {
			t.Fatal("no reply reached the peer")
		}
		if proto.Opcode != im.OpcodeStatusResponse {
			t.Fatalf("reply opcode = %#x, want StatusResponse %#x (the oversized subscribe was served instead of rejected)", proto.Opcode, im.OpcodeStatusResponse)
		}
		if got := decodeStatusResponsePayload(t, body); got != contract.StatusPathsExhausted {
			t.Errorf("status = %v, want PathsExhausted", got)
		}
	})
}

// TestSubscribeCountsItsPathsBeforeValidatingThem: a Subscribe over the
// path ceiling of which one path is illegal is PathsExhausted — matter.js
// InteractionServer.handleSubscribeRequest at 2fc8945be checks the count
// (InteractionServer.ts:645-651) before it validates the paths
// (validateReadPaths, :709). A Read validates first (:373, then :375-381) and
// answers the same request InvalidAction (im's
// TestValidateReadPaths_IllegalPathWinsOverCeiling).
func TestSubscribeCountsItsPathsBeforeValidatingThem(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 81
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)

		paths := make([]im.ConcreteAttributePath, im.MaxReadPaths+1)
		// A wildcard cluster with a concrete non-global attribute: illegal.
		paths[0] = im.ConcreteAttributePath{HasEndpoint: true, Endpoint: 0, HasAttribute: true, Attribute: 0}
		enc := tlv.NewEncoder()
		im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: paths}.MarshalTLV(enc, versiontest.IM())
		payload, err := enc.Bytes()
		if err != nil {
			t.Fatalf("SubscribeRequest.MarshalTLV: %v", err)
		}
		request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeSubscribeRequest, ExchangeID: 0x2103, Initiator: true,
		}, payload)
		if err := b.dispatch(context.Background(), request, peerAddr); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		proto, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
		if !ok {
			t.Fatal("no reply reached the peer")
		}
		if proto.Opcode != im.OpcodeStatusResponse {
			t.Fatalf("reply opcode = %#x, want StatusResponse %#x", proto.Opcode, im.OpcodeStatusResponse)
		}
		if got := decodeStatusResponsePayload(t, body); got != contract.StatusPathsExhausted {
			t.Errorf("status = %v, want PathsExhausted: the count is checked before the paths", got)
		}
	})
}

// TestReadChunkLoopAbortsWhenThePeerNeverAnswers pins that a chunk the
// peer never answers ends the interaction instead of releasing the
// next chunk: matter.js's per-chunk waitForSuccess runs under the
// exchange timeout and a missing answer throws PeerMessageMissingError
// (MessageExchange.ts:894-920 at 2fc8945be), abandoning the read. Falling through
// instead lets a silent peer hold one dispatch slot for every chunk of
// the whole report.
func TestReadChunkLoopAbortsWhenThePeerNeverAnswers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 81
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		// The wildcard read must be authorized to fill more than one chunk:
		// without a fabric the session has to be PASE (the IM ACL gate fails
		// closed otherwise, im.checkSubjectACL).
		markPASE(b, sessionID)

		request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeReadRequest, ExchangeID: 0x2103, Initiator: true,
		}, buildWildcardReadRequestPayload(t))

		done := make(chan error, 1)
		go func() { done <- b.dispatch(context.Background(), request, peerAddr) }()

		if _, _, ok := readOneIMDatagram(t, peerConn, peerSess, 2*time.Second); !ok {
			t.Fatal("no ReportData chunk reached the peer")
		}
		// The peer stays silent. Nothing more may follow on the exchange.
		if extra, _, got := readOneIMDatagram(t, peerConn, peerSess, time.Second); got {
			t.Errorf("a further datagram (opcode %#x) followed an unanswered chunk; the read must be aborted", extra.Opcode)
		}
		if err, _ := recvWithin(t, done, b.chunkStatusResponseTimeout(peerAddr, sessionID), "read dispatch still running after the first chunk went unanswered"); err == nil {
			t.Error("dispatch returned nil for a read the peer never acknowledged; want the abort surfaced")
		}
	})
}

// paseResolvingLookup marks one session of an attached lookup as PASE.
type paseResolvingLookup struct {
	SessionLookup
	id uint16
}

// DescriptorFor answers the PASE session before AddNOC — no fabric — and
// asks the wrapped lookup for every other session.
func (l paseResolvingLookup) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	if id == datatype.SessionID(l.id) {
		return SessionDescriptor{AuthMode: datatype.AuthModePASE}, true
	}
	return describeSessionWith(l.SessionLookup, id)
}

// markPASE wraps b's session lookup so sessionID resolves as a PASE
// session.
func markPASE(b *Bridge, sessionID datatype.SessionID) {
	b.mu.RLock()
	inner := b.sessions
	b.mu.RUnlock()
	b.AttachSessionLookup(paseResolvingLookup{SessionLookup: inner, id: uint16(sessionID)})
}
