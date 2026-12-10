// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

// The event reports of a Read and of a priming report, pinned as wire
// bytes. The bytes were taken before the event read became one entry
// ([im.NewEventReports], review finding #139) and are held unchanged by
// it: the node filter, the EventFilterIB selection, the log read, the
// ACL verdict and the concrete paths' statuses still yield the same
// reports in the same order.

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	core "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/udp"
)

const goldenLocalNodeID datatype.NodeID = 0x2222

// goldenEventRequests is the request both golden tests read: a wildcard,
// the fabric-sensitive AccessControlEntryChanged, a concrete path on a
// cluster that is not served, a concrete path naming another node, a
// wildcard naming this node and one naming another node. The filters
// carry one addressed to another node ahead of the one that applies.
func goldenEventRequests() ([]im.ConcreteEventPath, []im.EventMinimumNumber) {
	paths := []im.ConcreteEventPath{
		{},
		{Endpoint: 0, HasEndpoint: true, Cluster: 0x001F, HasCluster: true, Event: 0x00, HasEvent: true},
		{Endpoint: 0, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, Event: 0x00, HasEvent: true},
		{Node: 0x9999, HasNode: true, Endpoint: 0, HasEndpoint: true, Cluster: 0x0028, HasCluster: true, Event: 0x00, HasEvent: true},
		{Node: goldenLocalNodeID, HasNode: true, Endpoint: 0, HasEndpoint: true, Cluster: 0x0028, HasCluster: true},
		{Node: 0x9999, HasNode: true},
	}
	filters := []im.EventMinimumNumber{
		{NodeID: 0x9999, HasNodeID: true, EventMin: 1 << 40},
		{EventMin: 0},
		{EventMin: 1 << 40},
	}
	return paths, filters
}

// emitGoldenEvents fills b's log: StartUp twice, an AccessControl entry
// change of fabric 1 and one of fabric 2.
func emitGoldenEvents(b *Bridge) {
	b.EmitEvent(0, 0x0028, 0x00, nil, contract.EventPriorityCritical)
	b.EmitEvent(0, 0x001F, 0x00, core.AccessControlEntryChangedEvent{ChangeType: 1, FabricIndex: 1}, contract.EventPriorityInfo)
	b.EmitEvent(0, 0x001F, 0x00, core.AccessControlEntryChangedEvent{ChangeType: 2, FabricIndex: 2}, contract.EventPriorityInfo)
	b.EmitEvent(0, 0x0028, 0x00, nil, contract.EventPriorityCritical)
}

// goldenACL is fabric 1 with View, fabric 2 with Administer.
func goldenACL() *aclStoreFake {
	return &aclStoreFake{entries: []store.ACLEntry{
		{FabricIndex: 1, Privilege: store.PrivilegeView, AuthMode: store.AuthModeCASE},
		{FabricIndex: 2, Privilege: store.PrivilegeAdminister, AuthMode: store.AuthModeCASE},
	}}
}

// eventReportBytes is reports as the bridge encodes them in a ReportData.
func eventReportBytes(t *testing.T, reports []im.EventReport) string {
	t.Helper()
	enc := tlv.NewEncoder()
	im.ReportData{EventReports: reports}.MarshalTLV(enc, defaultAttributeValueWriter)
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return hex.EncodeToString(raw)
}

// TestPrimingEventReportsGolden pins the priming report's events for a
// View subject, an Administer subject on another fabric, a PASE subject,
// and a re-establishment that leaves the statuses out.
func TestPrimingEventReportsGolden(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newACLTestBridge(t, goldenACL())
		emitGoldenEvents(b)
		paths, filters := goldenEventRequests()
		req := im.SubscribeRequest{EventRequests: paths, EventFilters: filters}
		for _, c := range []struct {
			name     string
			subject  contract.Subject
			suppress bool
			want     string
		}{
			{"view, fabric 1", contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 1, NodeID: 0x1111, LocalNodeID: goldenLocalNodeID}, false, goldenPrimingView},
			{"administer, fabric 2", contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 2, NodeID: 0x1112, LocalNodeID: goldenLocalNodeID}, false, goldenPrimingAdmin},
			{"administer, fabric 2, statuses suppressed", contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 2, NodeID: 0x1112, LocalNodeID: goldenLocalNodeID}, true, goldenPrimingAdminSuppressed},
			{"pase", contract.Subject{AuthMode: contract.AuthModePASE, LocalNodeID: goldenLocalNodeID}, false, goldenPrimingPASE},
		} {
			ctx := contract.WithSubject(context.Background(), c.subject)
			got := eventReportBytes(t, b.primingEvents(ctx, b.Dispatcher(), primingRequest(req, goldenLocalNodeID), c.suppress))
			if got != c.want {
				t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
			}
		}
	})
}

// TestReadEventReportsGolden pins the event reports of a Read on a PASE
// session, taken from the wire.
func TestReadEventReportsGolden(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 0x0B39
		b, nw := newACLTestBridgeNet(t, goldenACL())
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		markPASE(b, sessionID)
		emitGoldenEvents(b)
		paths, filters := goldenEventRequests()
		req := im.ReadRequest{EventRequests: paths, EventFilters: filters}
		hdr := &message.Header{SessionID: sessionID, MessageCounter: 5000}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest, ExchangeID: 0x2239, Initiator: true}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := b.dispatchReadRequest(ctx, peerAddr, hdr, proto, b.Dispatcher(), req); err != nil {
			t.Fatalf("dispatchReadRequest: %v", err)
		}
		got := hex.EncodeToString(readReportPayload(t, peerConn, peerSess))
		if got != goldenRead {
			t.Errorf("read report:\n got %s\nwant %s", got, goldenRead)
		}
	})
}

// readReportPayload is the TLV payload of the first ReportData the bridge
// sent to the peer.
func readReportPayload(t *testing.T, peerConn deadlineConn, peerSess *channel.Session) []byte {
	t.Helper()
	buf := make([]byte, udp.MaxDatagramSize)
	for {
		if err := peerConn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		n, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("no report: %v", err)
		}
		hdr, hdrLen, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		plain, _, err := peerSess.Decrypt(&hdr, securityFlagsByte(&hdr), buf[hdrLen:n])
		if err != nil {
			t.Fatalf("Decrypt: %v", err)
		}
		proto, protoLen, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if proto.Opcode == im.OpcodeReportData {
			return append([]byte(nil), plain[protoLen:]...)
		}
	}
}

const (
	goldenPrimingView            = "153602153500370024010024021f24030018350124007e18181815350037002401002402062403001835012400c318181815350037002500999924010024022824030018350124009b181818153501370024010024022824030018240101240202270300accf6adc0000001818153501370024010024022824030018240104240202270300accf6adc000000181818280424ff0c18"
	goldenPrimingAdmin           = "15360215350037002401002402062403001835012400c318181815350037002500999924010024022824030018350124009b181818153501370024010024022824030018240101240202270300accf6adc0000001818153501370024010024021f24030018240103240201270300accf6adc000000350734013402240302340424fe02181818153501370024010024022824030018240104240202270300accf6adc000000181818280424ff0c18"
	goldenPrimingAdminSuppressed = "153602153501370024010024022824030018240101240202270300accf6adc0000001818153501370024010024021f24030018240103240201270300accf6adc000000350734013402240302340424fe02181818153501370024010024022824030018240104240202270300accf6adc000000181818280424ff0c18"
	goldenPrimingPASE            = "15360215350037002401002402062403001835012400c318181815350037002500999924010024022824030018350124009b181818153501370024010024022824030018240101240202270300accf6adc0000001818153501370024010024022824030018240104240202270300accf6adc000000181818280424ff0c18"
	goldenRead                   = "15360215350037002401002402062403001835012400c318181815350037002500999924010024022824030018350124009b181818153501370024010024022824030018240101240202270300accf6adc0000001818153501370024010024022824030018240104240202270300accf6adc000000181818290424ff0c18"
)
