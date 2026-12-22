// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// White-box test for the chunking half of the ongoing-report path:
// reportSubscription and reportSubscriptionEvents must split a report
// that does not fit one datagram, the same way the Subscribe-Initial
// and plain-read paths do. Lives in package bridge to reach
// reportSubscription, the routing tables and the topology recipes
// directly.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// reportDataChunkInfo walks a wire ReportData body and returns the
// number of AttributeReport entries it carries plus its
// MoreChunkedMessages flag (context tag 3, matches im's
// tagReportMoreChunkedMessages). Same depth-walk shape as
// decodeReportDataSuppressResponse in
// subscribe_report_keepalive_test.go.
func reportDataChunkInfo(body []byte) (reports int, more bool, err error) {
	if len(body) == 0 {
		return 0, false, errors.New("empty IM body")
	}
	dec := tlv.NewDecoder(body)
	first, err := dec.Next()
	if err != nil || !first.IsContainer || first.Type != tlv.TypeStructure {
		return 0, false, fmt.Errorf("outer struct: err=%w el=%+v", err, first)
	}
	depth := 1
	reportsDepth := -1
	for depth > 0 {
		el, err := dec.Next()
		if err != nil {
			return 0, false, fmt.Errorf("walk: %w", err)
		}
		if el.IsEndContainer {
			if depth == reportsDepth {
				reportsDepth = -1
			}
			depth--
			continue
		}
		if depth == 1 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == 3 && !el.IsContainer {
			more = el.Bool
		}
		if !el.IsContainer {
			continue
		}
		if depth == reportsDepth {
			reports++
		}
		isReportsArray := depth == 1 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == 1
		depth++
		if isReportsArray {
			reportsDepth = depth
		}
	}
	return reports, more, nil
}

// newStartedBridgeWithSnapshotter is newStartedBridge with a caller-
// supplied topology source, so a test can reassemble against one of
// the scenario recipes instead of the empty fixture.
func newStartedBridgeWithSnapshotter(t *testing.T, snap Snapshotter) *Bridge {
	t.Helper()
	b, _ := newStartedBridgeWithSnapshotterNet(t, snap)
	return b
}

// newStartedBridgeWithSnapshotterNet is [newStartedBridgeWithSnapshotter]
// and the bridge's network.
func newStartedBridgeWithSnapshotterNet(t *testing.T, snap Snapshotter) (*Bridge, *memnet.Network) {
	t.Helper()
	n := newTestNet()
	return startOn(t, n, snap, nil, Config{Listen: "127.0.0.1:0"}, nil), n
}

// chunkTestPeer wires a CASE session pair plus a peer UDP socket onto
// b and returns the peer socket, the peer's session (for decrypting
// what the bridge sends) and the peer address.
func chunkTestPeer(t *testing.T, b *Bridge, n *memnet.Network, sessionID datatype.SessionID) (*memnet.Conn, *channel.Session, *net.UDPAddr) {
	t.Helper()
	bridgeKey := bytes.Repeat([]byte{0x33}, 16)
	peerKey := bytes.Repeat([]byte{0x44}, 16)
	const (
		bridgeNodeID datatype.NodeID = 0xAAAA3333
		peerNodeID   datatype.NodeID = 0xBBBB4444
	)
	bridgeSess, err := channel.New(channel.Config{
		EncryptKey:     bridgeKey,
		DecryptKey:     peerKey,
		LocalNodeID:    bridgeNodeID,
		PeerNodeID:     peerNodeID,
		InitialCounter: 700,
	})
	if err != nil {
		t.Fatalf("bridge session: %v", err)
	}
	peerSess, err := channel.New(channel.Config{
		EncryptKey:     peerKey,
		DecryptKey:     bridgeKey,
		LocalNodeID:    peerNodeID,
		PeerNodeID:     bridgeNodeID,
		InitialCounter: 800,
	})
	if err != nil {
		t.Fatalf("peer session: %v", err)
	}
	b.AttachSessionLookup(sessionLookupFunc(func(id uint16) (*channel.Session, bool) {
		if datatype.SessionID(id) == sessionID {
			return bridgeSess, true
		}
		return nil, false
	}))
	peerConn := memPeer(t, n)
	addr := peerConn.UDPAddr()
	return peerConn, peerSess, addr
}

// drainReportDataChunks reads every datagram the bridge sent until the
// socket goes quiet, decrypts each one and returns the per-chunk
// (attributeReports, moreChunkedMessages) pairs in wire order. A chunk
// that announces more is answered with an IM StatusResponse(Success) —
// delivered to the bridge's wait hook, as the receive path would deliver
// it — because the bridge, like matter.js, sends the next chunk only after
// that answer.
// chunkResponder answers every non-final chunk drainReportDataChunks
// reads with a StatusResponse(SUCCESS), the way a controller does
// (matter.js InteractionMessenger.ts sendDataReport waits for it). The
// bridge keys its wait by its own local session ID — the ID an inbound
// StatusResponse carries — so the responder names it explicitly.
type chunkResponder struct {
	b         *Bridge
	sessionID datatype.SessionID
	// acks, when non-nil, records the AckCounter each chunk after the
	// first piggybacks (0 when none) and has the responder register the
	// MRP ack obligation its StatusResponse creates, the way the receive
	// path does.
	acks *[]uint32
}

func drainReportDataChunks(t *testing.T, peerConn deadlineConn, peerSess *channel.Session, answer ...chunkResponder) (reportCounts []int, moreFlags []bool) {
	t.Helper()
	buf := make([]byte, udp.MaxDatagramSize)
	for {
		// The first chunk gets a generous bound: the reporter runs on
		// its own goroutine, and a race-instrumented run under load has
		// taken more than 300 ms to deliver it. Every chunk after it
		// has to follow within the quiet gap, which stays above the
		// 200 ms per-chunk StatusResponse bound the tests pin, so an
		// unanswered chunk still proves the sender stopped.
		wait := 300 * time.Millisecond
		if len(reportCounts) == 0 {
			wait = 5 * time.Second
		}
		if err := peerConn.SetReadDeadline(time.Now().Add(wait)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		n, from, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			return reportCounts, moreFlags
		}
		hdr, hdrLen, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		plain, _, err := peerSess.Decrypt(&hdr, securityFlagsByte(&hdr), buf[hdrLen:n])
		if err != nil {
			t.Fatalf("peer.Decrypt of the bridge's datagram from %v: %v", from, err)
		}
		proto, protoLen, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if proto.Opcode != im.OpcodeReportData {
			t.Fatalf("proto.Opcode = %#x, want OpcodeReportData=%#x", proto.Opcode, im.OpcodeReportData)
		}
		count, more, err := reportDataChunkInfo(plain[protoLen:])
		if err != nil {
			t.Fatalf("reportDataChunkInfo: %v", err)
		}
		reportCounts = append(reportCounts, count)
		moreFlags = append(moreFlags, more)
		if len(answer) > 0 && answer[0].acks != nil && len(reportCounts) > 1 {
			var ack uint32
			if proto.HasAck {
				ack = uint32(proto.AckCounter)
			}
			*answer[0].acks = append(*answer[0].acks, ack)
		}
		if more && len(answer) > 0 && answer[0].acks != nil {
			// The StatusResponse's own counter, owed an ack by the bridge.
			answer[0].b.ackTracker.Owe(mrp.ExchangeKey{SessionID: answer[0].sessionID, ExchangeID: proto.ExchangeID, Initiator: proto.Initiator}, datatype.MessageCounter(0x5000+len(reportCounts)), time.Now())
		}
		if more && len(answer) > 0 {
			answer[0].b.signalStatusResponseRX(answer[0].sessionID, proto.ExchangeID, proto.Initiator, contract.StatusSuccess)
		}
	}
}

// TestReportSubscriptionChunksAnOversizedOngoingReport pins that an
// ongoing subscription report larger than one datagram is split into
// chunks instead of handed to the listener whole. udp.Listener.Send
// rejects anything above [udp.MaxDatagramSize] outright, and the
// engine has already drained (and cleared) the dirty set before the
// reporter runs — an unchunked oversized report therefore loses every
// change in it silently, and a path that never changes again stays
// stale on the controller forever. The trigger is routine: a CCU
// reconnect re-marks every wire data point, so one dirty path per
// bridged endpoint accumulates before the next MinInterval drain.
// matter.js chunks ongoing updates through the same messenger as the
// initial report (packages/protocol/src/interaction/
// InteractionMessenger.ts:484 sendDataReport at effbe2151).
func TestReportSubscriptionChunksAnOversizedOngoingReport(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 71
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)

		// Every reportable path of every bridged endpoint — the set a
		// reconnect-wide value refresh produces.
		var paths []im.ConcreteAttributePath
		for _, ep := range b.Topology().Endpoints {
			if ep == nil || ep.IsRoot() || ep.IsAggregator() {
				continue
			}
			paths = append(paths, endpointpkg.ReportablePaths(ep)...)
		}
		if len(paths) < 100 {
			t.Fatalf("topology yielded %d reportable paths, want >=100 so the report cannot fit one datagram", len(paths))
		}

		const subID uint32 = 8181
		b.reports.targetMap().Store(subID, subTarget{
			subject:             contract.Subject{AuthMode: datatype.AuthModePASE}, // a PASE subscriber: the report is not ACL-gated
			src:                 peerAddr,
			hasPeerSourceNodeID: true,
			peerSourceNodeID:    0xBBBB4444,
			exchangeID:          12,
			sessionID:           sessionID,
			peerInitiator:       true,
		})

		done := make(chan struct{})
		go func() {
			defer close(done)
			b.reportSubscription(context.Background(), &subscription.Subscription{ID: subID}, paths)
		}()
		counts, moreFlags := drainReportDataChunks(t, peerConn, peerSess, chunkResponder{b, sessionID, nil})
		<-done
		if len(counts) < 2 {
			t.Fatalf("peer received %d ReportData datagram(s) for %d paths; want >=2 chunks (an oversized report reached the listener unchunked and was dropped)", len(counts), len(paths))
		}
		total := 0
		for _, c := range counts {
			total += c
		}
		if total < len(paths) {
			t.Errorf("chunks carried %d attribute reports for %d requested paths; reports were lost in the split", total, len(paths))
		}
		for i, more := range moreFlags {
			want := i < len(moreFlags)-1
			if more != want {
				t.Errorf("chunk %d/%d: MoreChunkedMessages = %v, want %v", i, len(moreFlags), more, want)
			}
		}
	})
}

// TestReportSubscriptionEventsChunksAnOversizedReport is the event-side
// twin: drainEventsIfElapsed has already emptied the pending queue when
// the reporter runs, so an oversized event report is lost the same way
// — and its send-error branch additionally unroutes the subscription
// permanently by deleting the subTarget on the first failure.
func TestReportSubscriptionEventsChunksAnOversizedReport(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 72
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)

		const subID uint32 = 8282
		b.reports.targetMap().Store(subID, subTarget{
			subject:             contract.Subject{AuthMode: datatype.AuthModePASE}, // a PASE subscriber: the report is not ACL-gated
			src:                 peerAddr,
			hasPeerSourceNodeID: true,
			peerSourceNodeID:    0xBBBB4444,
			exchangeID:          13,
			sessionID:           sessionID,
			peerInitiator:       true,
		})

		events := make([]im.EventReport, 0, 120)
		for i := range 120 {
			events = append(events, im.EventReport{
				Path: im.ConcreteEventPath{
					HasEndpoint: true, HasCluster: true, HasEvent: true,
					Endpoint: datatype.EndpointNumber(i + 1), Cluster: 0x003B, Event: 0x01,
				},
				Number:    datatype.EventNumber(i + 1),
				Priority:  im.EventPriorityInfo,
				Timestamp: 1_700_000_000_000,
				Data:      im.AttributeValue{Value: uint64(i)},
			})
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			b.reportEventsWith(context.Background(), &subscription.Subscription{ID: subID}, events, noDuePaths)
		}()
		counts, _ := drainReportDataChunks(t, peerConn, peerSess, chunkResponder{b, sessionID, nil})
		<-done
		if len(counts) < 2 {
			t.Fatalf("peer received %d ReportData datagram(s) for %d events; want >=2 chunks", len(counts), len(events))
		}
		if _, ok := b.reports.targetMap().Load(subID); !ok {
			t.Error("subTarget was deleted; a chunked event report must not be treated as a send failure")
		}
	})
}

// TestOngoingReportWaitsForEachChunksStatusResponse pins the chunking
// handshake on ongoing reports: chunk N+1 goes out only after the peer
// answered chunk N, as matter.js waits (InteractionMessenger.ts
// sendDataReport → waitForSuccess); a peer that never answers stops the
// report after its first chunk. Found by the CHIP Python harness
// (TC-IDM-4.3 step 10): chunks sent back to back were dropped by a
// controller still waiting for the ack of its StatusResponse.
func TestOngoingReportWaitsForEachChunksStatusResponse(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 73
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		b.reports.setChunkTimeoutOverride(200 * time.Millisecond)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		var paths []im.ConcreteAttributePath
		for _, ep := range b.Topology().Endpoints {
			if ep != nil && !ep.IsRoot() && !ep.IsAggregator() {
				paths = append(paths, endpointpkg.ReportablePaths(ep)...)
			}
		}
		const subID uint32 = 8383
		b.reports.targetMap().Store(subID, subTarget{
			subject: contract.Subject{AuthMode: datatype.AuthModePASE}, // a PASE subscriber: the report is not ACL-gated
			src:     peerAddr, hasPeerSourceNodeID: true, peerSourceNodeID: 0xBBBB4444,
			exchangeID: 14, sessionID: sessionID, peerInitiator: true,
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.reportSubscription(context.Background(), &subscription.Subscription{ID: subID}, paths)
		}()
		// No answers: exactly one chunk may arrive before the bridge gives up.
		counts, more := drainReportDataChunks(t, peerConn, peerSess)
		<-done
		if len(counts) != 1 || !more[0] {
			t.Fatalf("an unanswered chunked report sent %d chunks (more flags %v); want exactly the first", len(counts), more)
		}
	})
}

// TestOngoingReportChunkPiggybacksTheStatusResponseAck pins that chunk N+1
// of an ongoing report carries the MRP ack of the peer's StatusResponse to
// chunk N. chip's ReliableMessageMgr drops a message on an exchange that
// is waiting for an ack unless it piggybacks one ("Dropping message
// without piggyback ack when we are waiting for an ack") — TC-IDM-4.3
// step 10 lost the tail of a two-chunk report to exactly that. matter.js
// piggybacks the pending ack on every send (packages/protocol/src/
// protocol/MessageExchange.ts:725-730 at effbe2151).
func TestOngoingReportChunkPiggybacksTheStatusResponseAck(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 74
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		b.mu.Lock()
		b.ackTracker = mrp.NewAckTracker(time.Hour) // obligations only; no pump
		b.mu.Unlock()
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		var paths []im.ConcreteAttributePath
		for _, ep := range b.Topology().Endpoints {
			if ep != nil && !ep.IsRoot() && !ep.IsAggregator() {
				paths = append(paths, endpointpkg.ReportablePaths(ep)...)
			}
		}
		const subID uint32 = 8484
		b.reports.targetMap().Store(subID, subTarget{
			subject: contract.Subject{AuthMode: datatype.AuthModePASE}, // a PASE subscriber: the report is not ACL-gated
			src:     peerAddr, hasPeerSourceNodeID: true, peerSourceNodeID: 0xBBBB4444,
			exchangeID: 15, sessionID: sessionID, peerInitiator: true,
		})
		var acks []uint32
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.reportSubscription(context.Background(), &subscription.Subscription{ID: subID}, paths)
		}()
		counts, _ := drainReportDataChunks(t, peerConn, peerSess, chunkResponder{b, sessionID, &acks})
		<-done
		if len(counts) < 2 {
			t.Fatalf("report went out in %d chunk(s); the test needs >=2", len(counts))
		}
		for i, ack := range acks {
			if want := uint32(0x5000 + i + 1); ack != want {
				t.Errorf("chunk %d piggybacked ack %#x, want %#x (the StatusResponse to chunk %d)", i+1, ack, want, i)
			}
		}
	})
}
