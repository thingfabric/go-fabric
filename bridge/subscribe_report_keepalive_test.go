// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// White-box test for the keepalive half of reportSubscription: an
// ongoing report whose dirty-path set drained to zero attribute reports
// (a max-interval heartbeat with nothing changed) carries
// SuppressResponse=false on the wire, so the peer answers it with an IM
// StatusResponse as it answers a report with data. Lives in package bridge to reach
// reportSubscription and subTargets directly; reuses the real-session
// wire-capture pattern from TestSendInitiatedReport_FreshExchange in
// subscribe_initiated_test.go.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// decodeReportDataSuppressResponse walks a ReportData IM body's outer
// anonymous struct and returns the boolean value of the
// SuppressResponse field (context tag 4, matches im's
// tagReportSuppressResponse) plus whether the tag was present at all.
// Mirrors the depth-1 walk in tlvSubscribeResponseMaxInterval
// (scenario_tlv_test.go) but reads a bool instead of a uint16.
func decodeReportDataSuppressResponse(body []byte) (value, present bool, err error) {
	if len(body) == 0 {
		return false, false, errors.New("empty IM body")
	}
	dec := tlv.NewDecoder(body)
	first, err := dec.Next()
	if err != nil || !first.IsContainer || first.Type != tlv.TypeStructure {
		return false, false, fmt.Errorf("outer struct: err=%w el=%+v", err, first)
	}
	depth := 1
	for depth > 0 {
		el, err := dec.Next()
		if err != nil {
			return false, false, fmt.Errorf("walk: %w", err)
		}
		if el.IsEndContainer {
			depth--
			continue
		}
		if depth == 1 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == 4 && !el.IsContainer {
			return el.Bool, true, nil
		}
		if el.IsContainer {
			depth++
		}
	}
	return false, false, nil
}

// TestReportSubscription_EmptyPathsRequestsAStatus verifies that
// reportSubscription, driven with an empty path set (the keepalive case
// — nothing dirty, or every dirty path was dropped by the ACL gate),
// ships a ReportData with SuppressResponse present and false. Mirrors
// matter.js packages/node/src/node/server/ServerSubscription.ts:947-958 at
// effbe2151 (`suppressResponse: false` at :952); what the bridge does with
// the answer is TestKeepAliveStatusParity.
func TestReportSubscription_EmptyPathsRequestsAStatus(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		bridgeKey := bytes.Repeat([]byte{0x11}, 16)
		peerKey := bytes.Repeat([]byte{0x22}, 16)
		const (
			bridgeNodeID datatype.NodeID    = 0xAAAA1111
			peerNodeID   datatype.NodeID    = 0xBBBB2222
			sessionID    datatype.SessionID = 55
		)
		bridgeSess, err := channel.New(channel.Config{
			EncryptKey:     bridgeKey,
			DecryptKey:     peerKey,
			LocalNodeID:    bridgeNodeID,
			PeerNodeID:     peerNodeID,
			InitialCounter: 500,
		})
		if err != nil {
			t.Fatalf("bridge session: %v", err)
		}
		peerSess, err := channel.New(channel.Config{
			EncryptKey:     peerKey,
			DecryptKey:     bridgeKey,
			LocalNodeID:    peerNodeID,
			PeerNodeID:     bridgeNodeID,
			InitialCounter: 600,
		})
		if err != nil {
			t.Fatalf("peer session: %v", err)
		}

		b, nw := newStartedBridgeNet(t)
		b.AttachSessionLookup(sessionLookupFunc(func(id uint16) (*channel.Session, bool) {
			if datatype.SessionID(id) == sessionID {
				return bridgeSess, true
			}
			return nil, false
		}))

		peerConn := memPeer(t, nw)
		peerAddr := peerConn.UDPAddr()

		const subID uint32 = 4242
		b.reports.targetMap().Store(subID, subTarget{
			src:                 peerAddr,
			hasPeerSourceNodeID: true,
			peerSourceNodeID:    peerNodeID,
			exchangeID:          9,
			sessionID:           sessionID,
			peerInitiator:       true,
		})

		// Empty paths: no attribute survived the dirty-set / ACL gate, so
		// report.Reports stays empty — the keepalive branch under test.
		b.reportSubscription(context.Background(), &subscription.Subscription{ID: subID}, nil)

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
		plain, _, err := peerSess.Decrypt(&hdr, securityFlagsByte(&hdr), got[hdrLen:])
		if err != nil {
			t.Fatalf("peer.Decrypt: %v", err)
		}
		proto, protoLen, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if proto.Opcode != im.OpcodeReportData {
			t.Fatalf("proto.Opcode = %#x, want OpcodeReportData=%#x", proto.Opcode, im.OpcodeReportData)
		}

		body := plain[protoLen:]
		suppress, present, err := decodeReportDataSuppressResponse(body)
		if err != nil {
			t.Fatalf("decodeReportDataSuppressResponse: %v", err)
		}
		if !present {
			t.Fatal("SuppressResponse tag (context tag 4) absent from the wire ReportData")
		}
		if suppress {
			t.Error("SuppressResponse = true, want false for an empty-payload keepalive report")
		}
	})
}
