// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// White-box tests for the Subscribe-matched-path gate added to
// handleSubscribeRequest (subscribe.go): a Subscribe naming no paths at
// all, or whose (possibly wildcard) paths match zero attributes and
// zero events, must be rejected with a top-level
// StatusResponse(InvalidAction) rather than establishing an empty
// subscription. Mirrors matter.js InteractionServer.ts:677-682 (no
// attributes/events requested) and ServerSubscription.ts:727-731 at 2fc8945be (zero
// matched paths). This file lives in package bridge so it can call
// [Bridge.handleSubscribeRequest] directly with pre-built Go structs,
// without encoding a SubscribeRequest.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// dispatchSubscribeTestRequest ships req through
// [Bridge.handleSubscribeRequest] directly and returns the bridge's
// first reply datagram, captured on a peer socket on nw, the bridge's
// network.
// Mirrors dispatchWriteChunkedTestRequest (write_chunked_dispatch_test.go)
// and dispatchReliabilityTestRequest (reply_reliability_test.go), adapted
// to call the Subscribe handler instead of the generic dispatch entry
// point.
func dispatchSubscribeTestRequest(t *testing.T, b *Bridge, nw *memnet.Network, hdr *message.Header, proto message.ProtocolHeader, req im.SubscribeRequest) []byte {
	t.Helper()
	peerConn, peerAddr := newSubscribeTestPeer(t, nw)

	if err := b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req); err != nil {
		t.Fatalf("handleSubscribeRequest: %v", err)
	}

	_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	rbuf := make([]byte, 1500)
	n, _, err := peerConn.ReadFromUDP(rbuf)
	if err != nil {
		t.Fatalf("ReadFromUDP: %v", err)
	}
	return rbuf[:n]
}

// newSubscribeTestPeer opens a socket on n, the bridge's network,
// standing in for the commissioner, closed via t.Cleanup.
func newSubscribeTestPeer(t *testing.T, n *memnet.Network) (*memnet.Conn, udpRoute) {
	t.Helper()
	peerConn := memPeer(t, n)
	addr := peerConn.UDPAddr()
	return peerConn, udpRoute{addr}
}

// decodeSubscribeStatusResponse asserts got is a StatusResponse and
// returns its Status code. Mirrors decodeWriteChunkedStatusResponse
// (write_chunked_dispatch_test.go), reusing decodeStatusResponseCode
// (timed_conformance_test.go).
func decodeSubscribeStatusResponse(t *testing.T, got []byte) contract.Status {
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
		t.Fatalf("reply opcode = 0x%02X, want StatusResponse (0x%02X) — the subscribe must be rejected before any report or SubscribeResponse is sent", rproto.Opcode, im.OpcodeStatusResponse)
	}
	return decodeStatusResponseCode(t, got[hdrLen+protoLen:])
}

// TestHandleSubscribeRequest_EmptyRequest_RejectsInvalidAction verifies
// that a SubscribeRequest with no AttributeRequests and no
// EventRequests is rejected with StatusResponse(InvalidAction) and
// never reaches the subscription manager. Mirrors matter.js
// InteractionServer.ts:677-682 at 2fc8945be ("No attributes or events
// requested").
func TestHandleSubscribeRequest_EmptyRequest_RejectsInvalidAction(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)

		hdr := &message.Header{SessionID: 0, MessageCounter: 100, HasSourceNodeID: true, SourceNodeID: 0x5A5A}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		req := im.SubscribeRequest{MinIntervalFloor: 0, MaxIntervalCeiling: 60}

		got := dispatchSubscribeTestRequest(t, b, nw, hdr, proto, req)
		if status := decodeSubscribeStatusResponse(t, got); status != contract.StatusInvalidAction {
			t.Errorf("StatusResponse status = %v, want StatusInvalidAction (0x80)", status)
		}
		if n := mgr.Active(); n != 0 {
			t.Errorf("mgr.Active() = %d, want 0 — an empty Subscribe must not register a subscription", n)
		}
	})
}

// TestHandleSubscribeRequest_NoMatchingPaths_RejectsInvalidAction
// verifies that a Subscribe whose sole path matches zero attributes is
// rejected with StatusResponse(InvalidAction) and never registers.
// Mirrors matter.js ServerSubscription.ts:727-731 at 2fc8945be.
//
// The path uses a wildcard endpoint (HasEndpoint=false) with a concrete
// cluster ID no endpoint in the topology hosts: the dispatcher's
// wildcard expansion (endpoint/dispatcher.go TopologyDispatcher.Read →
// serversFor) silently SKIPS endpoints that lack the requested cluster
// under wildcard-endpoint addressing rather than synthesising an
// UnsupportedCluster status IB — that synthesis only fires for CONCRETE
// endpoint addressing (path.HasEndpoint=true), which always yields at
// least one ReadResult (an Unsupported* status) and therefore never
// triggers this "no_match" rejection. A concrete-but-absent endpoint or
// cluster is a distinct, already-covered case (see
// TestDispatchInvokeRequest_ReplyIsMRPReliable /
// TestDispatchWriteRequest_ReplyIsMRPReliable in
// reply_reliability_test.go, which drive that path and still get a
// full reply). This test targets the one code path where wildcard
// expansion over the requested scope produces genuinely zero results.
func TestHandleSubscribeRequest_NoMatchingPaths_RejectsInvalidAction(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)

		hdr := &message.Header{SessionID: 0, MessageCounter: 101, HasSourceNodeID: true, SourceNodeID: 0x5A5A}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		const noSuchCluster datatype.ClusterID = 0xFFFF0001 // no cluster server anywhere in the topology advertises this ID.
		req := im.SubscribeRequest{
			AttributeRequests: []im.ConcreteAttributePath{
				{HasEndpoint: false, HasCluster: true, Cluster: noSuchCluster, HasAttribute: false},
			},
			MinIntervalFloor:   0,
			MaxIntervalCeiling: 60,
		}

		got := dispatchSubscribeTestRequest(t, b, nw, hdr, proto, req)
		if status := decodeSubscribeStatusResponse(t, got); status != contract.StatusInvalidAction {
			t.Errorf("StatusResponse status = %v, want StatusInvalidAction (0x80)", status)
		}
		if n := mgr.Active(); n != 0 {
			t.Errorf("mgr.Active() = %d, want 0 — a Subscribe matching zero paths must not register a subscription", n)
		}
	})
}

// TestHandleSubscribeRequest_ManagerRejection_SendsStatusResponse pins
// that a Subscribe the subscription manager refuses is answered with a
// StatusResponse — never with a SubscribeResponse. A SubscribeResponse
// carrying SubscriptionID=0 tells the controller the subscription was
// established: it then waits for reports that no subscription will ever
// produce, and the bridged devices go stale with nothing on the wire
// explaining why.
//
// Status mapping mirrors matter.js
// packages/node/src/node/server/InteractionServer.ts:711-728 at 2fc8945be (cadence
// constraints → InvalidAction). A refusal for the fabric's quota, answered
// ResourceExhausted, is not among the cases here.
func TestHandleSubscribeRequest_ManagerRejection_SendsStatusResponse(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		cfg        subscription.Config
		req        im.SubscribeRequest
		wantStatus contract.Status
	}{
		"cadence inverted": {
			cfg:        subscription.Config{Version: versiontest.Profile()},
			req:        im.SubscribeRequest{MinIntervalFloor: 120, MaxIntervalCeiling: 60},
			wantStatus: contract.StatusInvalidAction,
		},
		"cadence inverted after clamp": {
			cfg:        subscription.Config{Version: versiontest.Profile(), MaxIntervalCeilingSeconds: 30, MinIntervalFloorSeconds: 60},
			req:        im.SubscribeRequest{MinIntervalFloor: 0, MaxIntervalCeiling: 3600},
			wantStatus: contract.StatusInvalidAction,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeNet(t)
				mgr := subscription.NewManager(tc.cfg, nil)
				b.AttachSubscriptionManager(mgr)

				hdr := &message.Header{SessionID: 0, MessageCounter: 102, HasSourceNodeID: true, SourceNodeID: 0x5A5A}
				proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
				req := tc.req
				req.AttributeRequests = []im.ConcreteAttributePath{
					{HasEndpoint: true, Endpoint: 0, HasCluster: true, Cluster: 0x001D, HasAttribute: true, Attribute: 0x0003},
				}

				got := dispatchSubscribeTestRequest(t, b, nw, hdr, proto, req)
				if status := decodeSubscribeStatusResponse(t, got); status != tc.wantStatus {
					t.Errorf("StatusResponse status = %v, want %v", status, tc.wantStatus)
				}
				if n := mgr.Active(); n != 0 {
					t.Errorf("mgr.Active() = %d, want 0", n)
				}
			})
		})
	}
}

// TestHandleSubscribeRequest_NoMatchingPaths_TerminatesNothing: a
// Subscribe that matches nothing never became active — it is released, not
// terminated, so the terminated hook (the row's delete and the fabric's
// re-announcement) does not run for it.
func TestHandleSubscribeRequest_NoMatchingPaths_TerminatesNothing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)
		var terminated atomic.Int32
		var closed atomic.Int32
		b.gate.setPairingSink(func(e pairsignal.Event) {
			if e.Kind == pairsignal.SubscriptionClosed {
				closed.Add(1)
				if e.Cause == "terminated" {
					terminated.Add(1)
				}
			}
		})
		attachPASETestPeer(t, b)

		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 105}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		req := im.SubscribeRequest{
			AttributeRequests:  []im.ConcreteAttributePath{{HasCluster: true, Cluster: 0xFFFF0001}},
			MaxIntervalCeiling: 60,
		}
		_, peerAddr := newSubscribeTestPeer(t, nw)
		_ = b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req)
		if n := mgr.Active(); n != 0 {
			t.Fatalf("mgr.Active() = %d, want 0", n)
		}
		if n := terminated.Load(); n != 0 {
			t.Fatalf("a Subscribe matching nothing was terminated %d times", n)
		}
		if n := closed.Load(); n != 1 {
			t.Fatalf("a Subscribe matching nothing was closed %d times, want once", n)
		}
	})
}
