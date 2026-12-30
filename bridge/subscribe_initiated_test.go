// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"bytes"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestSendInitiatedReport_FreshExchange: an ongoing attribute report
// travels on a fresh bridge-initiated exchange, not on the commissioner's
// Subscribe exchange. Mirrors matter.js at 2fc8945be: every update opens
// an exchange (initiateExchange, ServerSubscription.ts:938), whose id is
// the next one of the node's counter (initiateExchangeForSession,
// ExchangeManager.ts:169-180).
//
// Invariants verified:
//   - proto.ExchangeID != target.exchangeID (fresh, not the Subscribe exchange)
//   - proto.Initiator == true (we opened the exchange)
//   - freshExchangeID in (0, 0x7FFF]
//   - returned freshExchangeID matches proto.ExchangeID
func TestSendInitiatedReport_FreshExchange(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		bridgeKey := bytes.Repeat([]byte{0xAA}, 16)
		peerKey := bytes.Repeat([]byte{0xBB}, 16)
		const (
			bridgeNodeID datatype.NodeID = 0xBBBBAAAA
			peerNodeID   datatype.NodeID = 0xCCCCDDDD
		)
		bridgeSess, err := channel.New(channel.Config{
			EncryptKey:     bridgeKey,
			DecryptKey:     peerKey,
			LocalNodeID:    bridgeNodeID,
			PeerNodeID:     peerNodeID,
			InitialCounter: 100,
		})
		if err != nil {
			t.Fatalf("bridge session: %v", err)
		}
		peerSess, err := channel.New(channel.Config{
			EncryptKey:     peerKey,
			DecryptKey:     bridgeKey,
			LocalNodeID:    peerNodeID,
			PeerNodeID:     bridgeNodeID,
			InitialCounter: 200,
		})
		if err != nil {
			t.Fatalf("peer session: %v", err)
		}

		nw := newTestNet()
		listener := memListener(t, nw)

		peerConn := memPeer(t, nw)
		peerAddr, ok := peerConn.LocalAddr().(*net.UDPAddr)
		if !ok {
			t.Fatalf("unexpected peer addr type %T", peerConn.LocalAddr())
		}

		const sessionID datatype.SessionID = 1
		b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
		b.listener = listener
		b.sessions = sessionLookupFunc(func(id uint16) (*channel.Session, bool) {
			if datatype.SessionID(id) == sessionID {
				return bridgeSess, true
			}
			return nil, false
		})
		b.outboundReliable = newTestTracker(nil, nil)

		const peerExchangeID datatype.ExchangeID = 7
		target := reportSend{subTarget: subTarget{src: routeOf(peerAddr), hasPeerSourceNodeID: true, peerSourceNodeID: peerNodeID, sessionID: sessionID}, exchangeID: peerExchangeID}

		report := im.ReportData{
			HasSubscription: true,
			SubscriptionID:  0x99,
			Reports: []im.AttributeReport{{
				Path:        im.ConcreteAttributePath{Endpoint: 3, Cluster: 0x0006, Attribute: 0x0000},
				DataVersion: 12,
				Value:       im.AttributeValue{Value: true},
			}},
		}
		payload, err := EncodeReportData(versiontest.IM(), report)
		if err != nil {
			t.Fatalf("EncodeReportData: %v", err)
		}
		counters, freshExchangeID, err := b.sendInitiatedReport(target, report)
		if err != nil {
			t.Fatalf("sendInitiatedReport: %v", err)
		}

		if freshExchangeID == 0 || freshExchangeID > 0x7FFF {
			t.Errorf("freshExchangeID = %d; want 0 < id <= 0x7FFF", freshExchangeID)
		}
		if freshExchangeID == peerExchangeID {
			t.Errorf("freshExchangeID = %d equals target.exchangeID; must be different", freshExchangeID)
		}
		if len(counters) != 1 {
			t.Fatalf("sendInitiatedReport returned %d counters; want 1 (single-chunk report, NeedsAck mode)", len(counters))
		}

		if err := peerConn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 1500)
		n, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("peer ReadFromUDP: %v", err)
		}
		got := buf[:n]

		hdr, hdrLen, err := message.UnmarshalHeader(got)
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}

		body := got[hdrLen:]
		plain, _, err := peerSess.Decrypt(&hdr, body)
		if err != nil {
			t.Fatalf("peer.Decrypt: %v", err)
		}
		proto, protoLen, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}

		if proto.ExchangeID != freshExchangeID {
			t.Errorf("proto.ExchangeID = %d, want freshExchangeID=%d (returned value must match wire)", proto.ExchangeID, freshExchangeID)
		}
		if proto.ExchangeID == peerExchangeID {
			t.Errorf("proto.ExchangeID = %d equals target.exchangeID; must be a fresh exchange", proto.ExchangeID)
		}
		if !proto.Initiator {
			t.Error("proto.Initiator = false; bridge must be the initiator on the fresh exchange")
		}
		if proto.Opcode != im.OpcodeReportData {
			t.Errorf("proto.Opcode = %#x, want OpcodeReportData=%#x", proto.Opcode, im.OpcodeReportData)
		}
		if decrypted := plain[protoLen:]; !bytes.Equal(decrypted, payload) {
			t.Errorf("payload mismatch:\n got=%x\nwant=%x", decrypted, payload)
		}
	})
}

// TestSendInitiatedReport_MonotonicallyIncreasing verifies that successive
// calls take successive exchange ids, as matter.js's counter does
// (getIncrementedCounter, ExchangeManager.ts:810-816 at 2fc8945be). The
// counter runs through all 16 bits; this bridge's starts at 0, unseeded, so
// the first two ids are small.
func TestSendInitiatedReport_MonotonicallyIncreasing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		bridgeKey := bytes.Repeat([]byte{0xCC}, 16)
		peerKey := bytes.Repeat([]byte{0xDD}, 16)
		const (
			bridgeNodeID datatype.NodeID = 0x1111AAAA
			peerNodeID   datatype.NodeID = 0x2222BBBB
		)
		bridgeSess, err := channel.New(channel.Config{
			EncryptKey:     bridgeKey,
			DecryptKey:     peerKey,
			LocalNodeID:    bridgeNodeID,
			PeerNodeID:     peerNodeID,
			InitialCounter: 300,
		})
		if err != nil {
			t.Fatalf("bridge session: %v", err)
		}

		nw := newTestNet()
		listener := memListener(t, nw)

		peerConn := memPeer(t, nw)
		peerAddr, ok := peerConn.LocalAddr().(*net.UDPAddr)
		if !ok {
			t.Fatalf("unexpected peer addr type %T", peerConn.LocalAddr())
		}

		const sessionID datatype.SessionID = 2
		b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
		b.listener = listener
		b.sessions = sessionLookupFunc(func(id uint16) (*channel.Session, bool) {
			if datatype.SessionID(id) == sessionID {
				return bridgeSess, true
			}
			return nil, false
		})
		b.outboundReliable = newTestTracker(nil, nil)

		target := reportSend{subTarget: subTarget{src: routeOf(peerAddr), sessionID: sessionID}, exchangeID: 42}

		payload := im.ReportData{HasSubscription: true, SubscriptionID: 1}

		_, id1, err := b.sendInitiatedReport(target, payload)
		if err != nil {
			t.Fatalf("sendInitiatedReport call#1: %v", err)
		}
		_, id2, err := b.sendInitiatedReport(target, payload)
		if err != nil {
			t.Fatalf("sendInitiatedReport call#2: %v", err)
		}

		if id2 <= id1 {
			t.Errorf("exchange IDs not monotonically increasing: call#1=%d call#2=%d", id1, id2)
		}
		if id1 == 0 || id1 > 0x7FFF {
			t.Errorf("id1=%d out of 15-bit range (0, 0x7FFF]", id1)
		}
		if id2 == 0 || id2 > 0x7FFF {
			t.Errorf("id2=%d out of 15-bit range (0, 0x7FFF]", id2)
		}
	})
}
