// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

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
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestReportStatusResponseAckedAtOnce pins that the peer's StatusResponse
// to an ongoing report — the last message of the bridge's report
// exchange, no chunk loop waiting for it — is acknowledged at once by a
// standalone ack, not left to the ack pump's grace window. matter.js
// closes the exchange after it and MessageExchange.close sends the
// standalone ack of the last received message immediately
// (packages/protocol/src/protocol/MessageExchange.ts:1172-1179 at
// 2fc8945be). The tracker here is attached after Start, so no pump runs: an
// ack left to the pump would never go out, and the controller would
// retransmit its StatusResponse until its MRP gave up.
func TestReportStatusResponseAckedAtOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 78
		b, nw := newStartedBridgeNet(t)
		b.AttachAckTracker(mrp.NewAckTracker(time.Hour))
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
			src: peerAddr, hasPeerSourceNodeID: true, peerSourceNodeID: 0xBBBB4444,
			sessionID: sessionID,
		})

		b.reportSubscription(context.Background(), sub, paths)
		proto, _, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
		if !ok || !proto.Initiator {
			t.Fatalf("no bridge-initiated report reached the peer (%v, %+v)", ok, proto)
		}
		body, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: contract.StatusSuccess})
		if err != nil {
			t.Fatal(err)
		}
		reportCounter, ok := pendingCounterOfExchange(b, sessionID, proto.ExchangeID)
		if !ok {
			t.Fatal("the report does not wait for its acknowledgement")
		}
		datagram := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeStatusResponse, ExchangeID: proto.ExchangeID, Initiator: false, NeedsAck: true,
			HasAck: true, AckCounter: datatype.MessageCounter(reportCounter),
		}, body)
		if err := b.dispatch(context.Background(), datagram, peerAddr); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		ack, _, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
		if !ok {
			t.Fatal("the StatusResponse ending the report exchange was not acknowledged")
		}
		if ack.ProtocolID != mrp.SecureChannelProtocolID || mrp.SCOpcode(ack.Opcode) != mrp.StandaloneAckOpcode || !ack.HasAck || ack.ExchangeID != proto.ExchangeID {
			t.Fatalf("got %+v, want a standalone ack on exchange %d", ack, proto.ExchangeID)
		}
	})
}
