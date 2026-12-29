// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestRefusedReportIsClosedByItsWaiterOnly: an error status that answers a
// report whose reporter still waits is handed to that reporter, which ends
// the subscription; the receive path does not end it a second time.
func TestRefusedReportIsClosedByItsWaiterOnly(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(m)
		attachPASETestPeer(t, b)
		sub, err := m.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: 1, SessionID: paseTestSessionID, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{{}}})
		if err != nil {
			t.Fatal(err)
		}
		const exch datatype.ExchangeID = 0x4242
		b.plantTarget(sub.ID, subTarget{sessionID: paseTestSessionID})
		b.plantReport(sub.ID, paseTestSessionID, exch, 1)
		wait := b.armStatusResponseWait(mrp.ExchangeKey{SessionID: paseTestSessionID, ExchangeID: exch, Initiator: true})
		body, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: contract.StatusFailure})
		if err != nil {
			t.Fatal(err)
		}
		_, peerAddr := newSubscribeTestPeer(t, nw)
		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 9}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeStatusResponse, ExchangeID: exch, Initiator: false}
		_ = b.absorbStatusResponse(inbound{src: peerAddr, hdr: hdr, proto: proto}, body)
		if answer := <-wait; answer.status != contract.StatusFailure || answer.undecodable {
			t.Fatalf("the waiting reporter got %+v, want Failure", answer)
		}
		if _, err := m.Get(sub.ID); err != nil {
			t.Fatal("the receive path ended the subscription its waiting reporter ends")
		}
	})
}
