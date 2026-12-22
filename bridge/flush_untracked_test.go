// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestFlushedReportSentOnceUntracked: a report flushed as its fabric
// leaves asks the peer for an ack but is not handed to the outbound
// reliable tracker — no retransmission, no counter→subscription entry —
// and the peer's ack for it is a no-op. Mirrors matter.js's
// `disableMrpLogic` (packages/protocol/src/protocol/MessageExchange.ts
// :799-819 at effbe2151), set by sendDataReportMessage for a closed
// subscription's report (InteractionMessenger.ts:854) (issue 473).
func TestFlushedReportSentOnceUntracked(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		bridgeKey := bytes.Repeat([]byte{0xAA}, 16)
		peerKey := bytes.Repeat([]byte{0xBB}, 16)
		bridgeSess, err := channel.New(channel.Config{EncryptKey: bridgeKey, DecryptKey: peerKey, LocalNodeID: 1, PeerNodeID: 2, InitialCounter: 100})
		if err != nil {
			t.Fatalf("bridge session: %v", err)
		}
		peerSess, err := channel.New(channel.Config{EncryptKey: peerKey, DecryptKey: bridgeKey, LocalNodeID: 2, PeerNodeID: 1, InitialCounter: 200})
		if err != nil {
			t.Fatalf("peer session: %v", err)
		}
		nw := newTestNet()
		listener := memListener(t, nw)
		peerConn := memPeer(t, nw)

		const sessionID datatype.SessionID = 1
		b := &Bridge{}
		b.listener = listener
		b.sessions = sessionLookupFunc(func(id uint16) (*channel.Session, bool) {
			return bridgeSess, datatype.SessionID(id) == sessionID
		})
		b.outboundReliable = newOutboundReliableTracker(nil, nil)

		target := subTarget{src: peerConn.LocalAddr(), exchangeID: 7, sessionID: sessionID, peerInitiator: true, flush: true}
		report := im.ReportData{
			HasSubscription: true,
			SubscriptionID:  0x99,
			Reports: []im.AttributeReport{{
				Path:        im.ConcreteAttributePath{Endpoint: 3, Cluster: 0x0006, Attribute: 0x0000},
				DataVersion: 12,
				Value:       im.AttributeValue{Value: true},
			}},
		}
		counters, exchangeID, err := b.sendInitiatedReport(target, report)
		if err != nil {
			t.Fatalf("sendInitiatedReport: %v", err)
		}
		if len(counters) != 0 {
			t.Fatalf("the flushed report returned counters %v, want none (untracked)", counters)
		}
		if n := b.outboundReliable.Pending(); n != 0 {
			t.Fatalf("the tracker holds %d entries after a flushed report, want 0", n)
		}
		owned := 0
		b.reports.counterOwnerMap().Range(func(any, any) bool { owned++; return true })
		if owned != 0 {
			t.Fatalf("%d counter→subscription entries after a flushed report, want 0", owned)
		}

		if err := peerConn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 1500)
		n, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("peer ReadFromUDP: %v", err)
		}
		hdr, hdrLen, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		plain, _, err := peerSess.Decrypt(&hdr, securityFlagsByte(&hdr), buf[hdrLen:n])
		if err != nil {
			t.Fatalf("peer.Decrypt: %v", err)
		}
		proto, _, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if !proto.NeedsAck || proto.ExchangeID != exchangeID || proto.Opcode != im.OpcodeReportData {
			t.Fatalf("flushed report: NeedsAck=%v exchange %d opcode %#x, want an ack-requesting ReportData on exchange %d",
				proto.NeedsAck, proto.ExchangeID, proto.Opcode, exchangeID)
		}
		if b.outboundReliable.Ack(sessionID, hdr.MessageCounter) {
			t.Fatal("the ack of the flushed report found a tracker entry")
		}
	})
}
