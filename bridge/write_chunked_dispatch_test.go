// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// White-box tests for the chunked-write InvalidAction rules added to
// dispatchWriteRequest in receive_dispatch.go: a WriteRequest that
// combines MoreChunkedMessages with SuppressResponse, or with a valid
// timed window, must be rejected with StatusResponse(InvalidAction)
// rather than dispatched. This file lives in package bridge so it can
// call [Bridge.dispatch] directly and seed [exchangeRouting.timedDeadlines],
// matching the style of timed_conformance_test.go and
// reply_reliability_test.go.

package bridge

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/transport/mrp"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// encodeWriteChunkedTestRequest encodes a WriteRequestMessage with
// explicit SuppressResponse, TimedRequest, and MoreChunkedMessages
// flags for exercising the two chunked-write InvalidAction rules
// (Matter §10.7.6; matter.js InteractionServer.ts:415-420 and
// :424-429 at 2fc8945be). Tag layout mirrors the production decoder
// (im.UnmarshalWriteRequestTLV's tagWriteReq{SuppressResponse,
// TimedRequest,WriteRequests,MoreChunked}). Each path in writes gets
// a bool payload so the production attributeValueReader decodes it
// without error.
func encodeWriteChunkedTestRequest(t *testing.T, suppressResponse, timedRequest, moreChunked bool, writes ...im.ConcreteAttributePath) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(0), suppressResponse)
	enc.PutBool(tlv.ContextTag(1), timedRequest)
	enc.StartArray(tlv.ContextTag(2)) // WriteRequests
	for _, p := range writes {
		enc.StartStruct(tlv.AnonymousTag()) // AttributeDataIB
		p.MarshalTLV(enc, tlv.ContextTag(1))
		enc.PutBool(tlv.ContextTag(2), true)
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	enc.PutBool(tlv.ContextTag(3), moreChunked)
	_ = enc.EndContainer()
	body, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encodeWriteChunkedTestRequest: %v", err)
	}
	return body
}

// dispatchWriteChunkedTestRequest ships buf (sealed by
// secureTestDatagram) through [Bridge.dispatch] and returns the
// bridge's reply datagram captured on a peer socket on the bridge's network, its
// body decrypted.
func dispatchWriteChunkedTestRequest(t *testing.T, b *Bridge, nw *memnet.Network, buf []byte) []byte {
	t.Helper()
	peerConn := memPeer(t, nw)
	peerAddr := udpRoute{peerConn.UDPAddr()}

	if err := b.dispatch(context.Background(), buf, peerAddr); err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	rbuf := make([]byte, 1500)
	n, _, err := peerConn.ReadFromUDP(rbuf)
	if err != nil {
		t.Fatalf("ReadFromUDP: %v", err)
	}
	return openTestReplyFor(t, b, rbuf[:n])
}

// decodeWriteChunkedStatusResponse asserts got is a StatusResponse and
// returns its Status code. Mirrors the decode sequence in
// TestDispatchInvokeRequest_TimedRequiredWithoutWindow_NeedsTimedInteraction
// (timed_conformance_test.go), reusing decodeStatusResponseCode.
func decodeWriteChunkedStatusResponse(t *testing.T, got []byte) contract.Status {
	t.Helper()
	_, hdrLen, err := message.UnmarshalHeader(got)
	if err != nil {
		t.Fatalf("UnmarshalHeader: %v", err)
	}
	rproto, protoLen, err := message.UnmarshalProtocolHeader(got[hdrLen:])
	if err != nil {
		t.Fatalf("UnmarshalProtocolHeader: %v", err)
	}
	if rproto.Opcode != im.OpcodeStatusResponse {
		t.Fatalf("reply opcode = 0x%02X, want StatusResponse (0x%02X) — the write must not be dispatched", rproto.Opcode, im.OpcodeStatusResponse)
	}
	return decodeStatusResponseCode(t, got[hdrLen+protoLen:])
}

// TestDispatchWriteRequest_ChunkedSuppressResponse_RejectsSilently mirrors
// matter.js InteractionServer.ts:415-420 at 2fc8945be: a WriteRequest that sets both
// MoreChunkedMessages and SuppressResponse is rejected with InvalidAction
// before any timed-interaction handling or dispatch, and that error status
// is suppressed like every other one of a SuppressResponse request
// (InteractionMessenger.ts:331-336, sendStatus): nothing goes on the wire.
//
// The test requires silence, and that the rejection — not a dispatched
// write whose WriteResponse was suppressed — is what produced it (the
// suppression is logged with its stage).
func TestDispatchWriteRequest_ChunkedSuppressResponse_RejectsSilently(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var logs syncBuffer
		nw := newTestNet()
		b := startOnLogged(t, nw, wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"},
			slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), nil)

		proto := buildProtocolHeader(im.InteractionModelProtocolID, im.OpcodeWriteRequest)
		payload := encodeWriteChunkedTestRequest(t, true, false, true, im.ConcreteAttributePath{
			Endpoint: unreliabilityTestEndpoint, Cluster: 0x0006, Attribute: 0x0000,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		})
		buf := secureTestDatagram(t, b, proto, payload)

		peerConn := memPeer(t, nw)
		if err := b.dispatch(context.Background(), buf, routeOf(peerConn.UDPAddr())); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		_ = peerConn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		if n, _, err := peerConn.ReadFromUDP(make([]byte, 1500)); err == nil {
			t.Fatalf("the bridge answered a suppressed chunked write with a %d-byte datagram", n)
		}
		if !strings.Contains(logs.String(), "stage=write_chunked_suppress") {
			t.Errorf("no suppressed write_chunked_suppress rejection logged; log:\n%s", logs.String())
		}
	})
}

// TestDispatchWriteRequest_TimedWithMoreChunked_RejectsInvalidActionAndConsumesWindow
// mirrors matter.js InteractionServer.ts:424-429 at 2fc8945be (Core §10.7.6.2
// rules out chunking for a write inside a timed interaction): a WriteRequest inside a valid timed window that also
// sets MoreChunkedMessages must be rejected with
// StatusResponse(InvalidAction) after the timed gate passes. The
// timed window is still consumed by checkTimedGate before the
// chunked check runs, so a retry re-tests as "no prior TimedRequest".
func TestDispatchWriteRequest_TimedWithMoreChunked_RejectsInvalidActionAndConsumesWindow(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		const (
			sessionID  = paseTestSessionID
			exchangeID = uint16(1) // buildProtocolHeader fixes ExchangeID at 1.
		)
		b.routing.timedDeadlines.Store(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: datatype.ExchangeID(exchangeID)}, time.Now().Add(10*time.Second))

		proto := buildProtocolHeader(im.InteractionModelProtocolID, im.OpcodeWriteRequest)
		payload := encodeWriteChunkedTestRequest(t, false, true, true, im.ConcreteAttributePath{
			Endpoint: unreliabilityTestEndpoint, Cluster: 0x0006, Attribute: 0x0000,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		})
		buf := secureTestDatagram(t, b, proto, payload)

		got := dispatchWriteChunkedTestRequest(t, b, nw, buf)
		status := decodeWriteChunkedStatusResponse(t, got)
		if status != contract.StatusInvalidAction {
			t.Errorf("StatusResponse status = %v, want StatusInvalidAction (0x80)", status)
		}

		if _, ok := b.routing.timedDeadlines.Load(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: datatype.ExchangeID(exchangeID)}); ok {
			t.Error("timed window still present after a timed+chunked write — checkTimedGate must consume it before the chunked check rejects")
		}
	})
}

// TestDispatchWriteRequest_ChunkedUntimedNotSuppressed_DispatchesAndRepliesWriteResponse
// is the positive control: an untimed WriteRequest with
// MoreChunkedMessages set but SuppressResponse clear is a legal chunk
// of a multi-chunk write and must dispatch normally, answered by its
// own WriteResponse. Mirrors matter.js InteractionServer.ts:573-594 at 2fc8945be,
// which sends a per-chunk WriteResponse and then reads the next
// chunk.
func TestDispatchWriteRequest_ChunkedUntimedNotSuppressed_DispatchesAndRepliesWriteResponse(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)

		proto := buildProtocolHeader(im.InteractionModelProtocolID, im.OpcodeWriteRequest)
		payload := encodeWriteChunkedTestRequest(t, false, false, true, im.ConcreteAttributePath{
			Endpoint: unreliabilityTestEndpoint, Cluster: 0x0006, Attribute: 0x0000,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		})
		buf := secureTestDatagram(t, b, proto, payload)

		got := dispatchWriteChunkedTestRequest(t, b, nw, buf)
		decodeReliabilityTestReply(t, got, im.OpcodeWriteResponse)
	})
}

// syncBuffer is a bytes.Buffer safe for the bridge's concurrent logging.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}
