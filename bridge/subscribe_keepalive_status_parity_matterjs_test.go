// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// Ports matter.js packages/node/test/node/ServerSubscriptionTest.ts
// describe("keep-alive status") at 2fc8945be by meaning: a keep-alive — an
// ongoing report without data — asks the peer for its status
// (suppressResponse false, ServerSubscription.ts:947-958, :951-952), and
// the peer's INVALID_SUBSCRIPTION answer ends the subscription
// (:976-988), while a SUCCESS answer keeps it. Both run on an MRP session
// here. Not ported: "ends the subscription when the peer answers
// INVALID_SUBSCRIPTION on a session without MRP"
// (ServerSubscriptionTest.ts:424-437).

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestKeepAliveStatusParity: "requests a status on an MRP session and ends
// the subscription on INVALID_SUBSCRIPTION", and, on the same MRP session,
// "waits for the status and keeps the subscription when the peer answers
// SUCCESS on a session without MRP" — the keep-alive's reporter returns
// only once the peer answered it ([Bridge.deliverOngoingReport]), and the
// subscription stays.
func TestKeepAliveStatusParity(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 83

		b, nw := newStartedBridgeNet(t)
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		paths := []im.ConcreteAttributePath{
			{Endpoint: 0, Cluster: 0x001D, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true},
		}
		sub, err := mgr.Subscribe(subscription.SubscribeArgs{
			SessionID: sessionID, MinIntervalFloor: 1, MaxIntervalCeiling: 60, AttributePaths: paths,
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		b.plantTarget(sub.ID, subTarget{
			src:                 peerAddr,
			hasPeerSourceNodeID: true,
			peerSourceNodeID:    0xBBBB4444,
			sessionID:           sessionID,
		})

		keepAliveAnswered := func(status contract.Status) {
			t.Helper()
			// No path is due: the report is the keep-alive. Its reporter
			// waits for the answer.
			reported := make(chan struct{})
			go func() {
				defer close(reported)
				b.reportSubscription(context.Background(), sub, nil)
			}()
			proto, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
			if !ok {
				t.Fatal("no keep-alive reached the peer")
			}
			if proto.Opcode != im.OpcodeReportData || !proto.Initiator {
				t.Fatalf("keep-alive: opcode %#x initiator %v, want a ReportData opening a bridge-initiated exchange", proto.Opcode, proto.Initiator)
			}
			suppress, present, err := decodeReportDataSuppressResponse(body)
			if err != nil {
				t.Fatalf("keep-alive body: %v", err)
			}
			if !present || suppress {
				t.Fatalf("keep-alive SuppressResponse present=%v value=%v, want present and false: the keep-alive asks the peer for its status", present, suppress)
			}
			answer, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: status})
			if err != nil {
				t.Fatalf("EncodeStatusResponse: %v", err)
			}
			datagram := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
				Opcode: im.OpcodeStatusResponse, ExchangeID: proto.ExchangeID, Initiator: false,
			}, answer)
			select {
			case <-reported:
				t.Fatal("the keep-alive's reporter returned before the peer answered it")
			default:
			}
			if err := b.dispatch(context.Background(), datagram, peerAddr); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			<-reported // a reporter that never returns fails the test by its timeout
		}

		keepAliveAnswered(contract.StatusSuccess)
		if mgr.Active() != 1 {
			t.Fatalf("subscriptions after a SUCCESS answer to the keep-alive: %d, want 1", mgr.Active())
		}

		keepAliveAnswered(contract.StatusInvalidSubscription)
		if mgr.Active() != 0 {
			t.Errorf("subscriptions after an INVALID_SUBSCRIPTION answer to the keep-alive: %d, want 0", mgr.Active())
		}
		if _, ok := b.plantedTarget(sub.ID); ok {
			t.Error("the subscription is still routed after the peer answered its keep-alive INVALID_SUBSCRIPTION")
		}
	})
}
