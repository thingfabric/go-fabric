// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// The event reports of a Read and of a priming report, pinned as wire
// bytes. The bytes were taken before the event read became one entry
// ([im.NewEventReports]) and are held unchanged by it: the node filter,
// the EventFilterIB selection, the log read, the ACL verdict and the
// concrete paths' statuses still yield the same reports in the same
// order.

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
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

// entryChanged is an AccessControlEntryChanged event with nothing but its
// type and fabric.
func entryChanged(changeType acldef.ChangeTypeEnum, fabric datatype.FabricIndex) acldef.AccessControlEntryChangedEvent {
	return acldef.AccessControlEntryChangedEvent{
		AdminNodeId: spec.NullOf[datatype.NodeID](), AdminPasscodeId: spec.NullOf[uint16](), ChangeType: changeType,
		LatestValue: spec.NullOf[acldef.AccessControlEntryStruct](), FabricIndex: fabric,
	}
}

// emitGoldenEvents fills b's log: StartUp twice, an AccessControl entry
// change of fabric 1 and one of fabric 2.
func emitGoldenEvents(b *Bridge) {
	b.EmitEvent(context.Background(), 0, 0x0028, 0x00, nil, contract.EventPriorityCritical)
	b.EmitEvent(context.Background(), 0, 0x001F, 0x00, entryChanged(1, 1), contract.EventPriorityInfo)
	b.EmitEvent(context.Background(), 0, 0x001F, 0x00, entryChanged(2, 2), contract.EventPriorityInfo)
	b.EmitEvent(context.Background(), 0, 0x0028, 0x00, nil, contract.EventPriorityCritical)
}

// goldenACL is fabric 1 with View, fabric 2 with Administer.
func goldenACL() *aclStoreFake {
	return &aclStoreFake{entries: []store.ACLEntry{
		{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE},
		{FabricIndex: 2, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE},
	}}
}

// eventReportBytes is reports as the bridge encodes them in a ReportData.
func eventReportBytes(t *testing.T, reports []im.EventReport) string {
	t.Helper()
	enc := tlv.NewEncoder()
	im.ReportData{EventReports: reports}.MarshalTLV(enc, versiontest.IM(), defaultAttributeValueWriter)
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
			{"view, fabric 1", contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, LocalNodeID: goldenLocalNodeID}, false, goldenPrimingView},
			{"administer, fabric 2", contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x1112, LocalNodeID: goldenLocalNodeID}, false, goldenPrimingAdmin},
			{"administer, fabric 2, statuses suppressed", contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x1112, LocalNodeID: goldenLocalNodeID}, true, goldenPrimingAdminSuppressed},
			{"pase", contract.Subject{AuthMode: datatype.AuthModePASE, LocalNodeID: goldenLocalNodeID}, false, goldenPrimingPASE},
		} {
			ctx := contract.WithSubject(context.Background(), c.subject)
			got := eventReportBytes(t, b.primingEvents(ctx, b.Dispatcher(), req, c.suppress))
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
		if err := b.dispatchReadRequest(ctx, inbound{src: peerAddr, hdr: hdr, proto: proto}, b.Dispatcher(), req); err != nil {
			t.Fatalf("dispatchReadRequest: %v", err)
		}
		got := hex.EncodeToString(readReportPayload(t, peerConn, peerSess))
		if got != goldenRead {
			t.Errorf("read report:\n got %s\nwant %s", got, goldenRead)
		}
	})
}

// caseResolvingLookup marks one session of an attached lookup as a CASE
// session of peer on fabric, this node being goldenLocalNodeID there.
type caseResolvingLookup struct {
	SessionLookup
	id     uint16
	fabric datatype.FabricIndex
	peer   datatype.NodeID
}

// DescriptorFor answers the CASE session and asks the wrapped lookup for
// every other session.
func (l caseResolvingLookup) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	if id == datatype.SessionID(l.id) {
		return SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: l.fabric, PeerNodeID: l.peer, LocalNodeID: goldenLocalNodeID}, true
	}
	return describeSessionWith(l.SessionLookup, id)
}

// readGolden is the Read's report for the events of a priming golden: the
// same event reports, the Read's ReportData setting SuppressResponse
// (tag 4, true) where the priming fixture's encoding leaves it false.
func readGolden(t *testing.T, priming string) string {
	t.Helper()
	const primingTail, readTail = "280424ff0c18", "290424ff0c18"
	if len(priming) < len(primingTail) || priming[len(priming)-len(primingTail):] != primingTail {
		t.Fatalf("priming golden does not end in %s", primingTail)
	}
	return priming[:len(priming)-len(primingTail)] + readTail
}

// TestReadEventReportsCASEGolden pins the ACL verdict on the Read path for
// a CASE subject, taken from the wire: the session's subject is the one
// the bridge hands to [im.NewEventReports]. Fabric 1 holds View, so the
// fabric-sensitive AccessControlEntryChanged event (read privilege
// Administer) is left out and its concrete path answered
// UNSUPPORTED_ACCESS; fabric 2 holds Administer and reads its own entry
// change only. Both equal the priming report's events for the same
// subject — a Read that judged the wrong subject (the PASE one, or none)
// turns either case red.
func TestReadEventReportsCASEGolden(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		fabric  datatype.FabricIndex
		peer    datatype.NodeID
		priming string
	}{
		{"view, fabric 1, denied", 1, 0x1111, goldenPrimingView},
		{"administer, fabric 2, allowed", 2, 0x1112, goldenPrimingAdmin},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				const sessionID datatype.SessionID = 0x0B3A
				b, nw := newACLTestBridgeNet(t, goldenACL())
				peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
				b.mu.RLock()
				inner := b.sessions
				b.mu.RUnlock()
				b.AttachSessionLookup(caseResolvingLookup{SessionLookup: inner, id: uint16(sessionID), fabric: c.fabric, peer: c.peer})
				emitGoldenEvents(b)
				paths, filters := goldenEventRequests()
				req := im.ReadRequest{EventRequests: paths, EventFilters: filters, FabricFiltered: true}
				hdr := &message.Header{SessionID: sessionID, MessageCounter: 5000}
				proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest, ExchangeID: 0x223A, Initiator: true}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				if err := b.dispatchReadRequest(ctx, inbound{src: peerAddr, hdr: hdr, proto: proto}, b.Dispatcher(), req); err != nil {
					t.Fatalf("dispatchReadRequest: %v", err)
				}
				got := hex.EncodeToString(readReportPayload(t, peerConn, peerSess))
				if want := readGolden(t, c.priming); got != want {
					t.Errorf("read report:\n got %s\nwant %s", got, want)
				}
			})
		})
	}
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
		plain, _, err := peerSess.Decrypt(&hdr, buf[hdrLen:n])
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
