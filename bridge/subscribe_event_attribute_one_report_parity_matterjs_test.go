// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2022-2025 Project CHIP Authors, Apache-2.0.

package bridge

// An attribute change and an event that are due together reach the
// subscriber in one ReportData: matter.js
// packages/node/src/node/server/ServerSubscription.ts:543-560 at 2fc8945be
// (#sendUpdate takes the attribute filter and the events' minimum number
// in one pass and calls #sendUpdateMessage once) and :898-925, :964-974
// (#iterateDataUpdate yields the attributes, then the events, into one
// DataReport). This test is the module's own; at that commit matter.js reads
// both from one report in "resends attribute and event data of an update that
// failed on its own session (characterization)"
// (failed.events, ServerSubscriptionTest.ts:1801-1825).

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/contract"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// answerOngoingReport answers the ongoing report of sessionID that waits
// for the peer's StatusResponse with status, as an inbound StatusResponse
// does (absorbStatusResponse → signalStatusResponseRX).
func answerOngoingReport(t *testing.T, b *Bridge, sessionID datatype.SessionID, status contract.Status) {
	t.Helper()
	var key mrp.ExchangeKey
	settle(t, "a report waiting for its StatusResponse", func() bool {
		var found bool
		key, found = b.routing.reportWait(sessionID)
		return found
	})
	if !b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: key.SessionID, ExchangeID: key.ExchangeID, Initiator: true}, status) {
		t.Fatal("the StatusResponse found no waiting report")
	}
}

// readReportData reads the bridge's next ReportData from the peer socket
// within wait and decodes it; ok is false when none arrives.
func readReportData(t *testing.T, peerConn deadlineConn, peerSess *channel.Session, wait time.Duration) (report im.ReportData, ok bool) {
	t.Helper()
	buf := make([]byte, udp.MaxDatagramSize)
	deadline := time.Now().Add(wait)
	if err := peerConn.SetReadDeadline(deadline); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	n, _, err := peerConn.ReadFromUDP(buf)
	if err != nil {
		return im.ReportData{}, false
	}
	hdr, hdrLen, err := message.UnmarshalHeader(buf[:n])
	if err != nil {
		t.Fatalf("UnmarshalHeader: %v", err)
	}
	plain, _, err := peerSess.Decrypt(&hdr, buf[hdrLen:n])
	if err != nil {
		t.Fatalf("peer.Decrypt: %v", err)
	}
	proto, protoLen, err := message.UnmarshalProtocolHeader(plain)
	if err != nil {
		t.Fatalf("UnmarshalProtocolHeader: %v", err)
	}
	if proto.Opcode != im.OpcodeReportData {
		t.Fatalf("opcode %#x, want a ReportData", proto.Opcode)
	}
	report, err = im.UnmarshalReportDataTLV(tlv.NewDecoder(plain[protoLen:]), nil, nil)
	if err != nil {
		t.Fatalf("UnmarshalReportDataTLV: %v", err)
	}
	return report, true
}

func TestEventAndAttributeChangeDueTogetherAreOneReportData(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 79
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)

		var attrPath im.ConcreteAttributePath
		for _, ep := range b.Topology().Endpoints {
			if ep != nil && !ep.IsRoot() && !ep.IsAggregator() {
				if paths := endpointpkg.ReportablePaths(ep); len(paths) > 0 {
					attrPath = paths[0]
					break
				}
			}
		}
		if !attrPath.HasAttribute {
			t.Fatal("the topology has no reportable attribute")
		}

		m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(m)
		sub, err := m.Subscribe(subscription.SubscribeArgs{
			FabricIndex: 1, PeerNodeID: 0xBBBB4444, SessionID: sessionID,
			MinIntervalFloor: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{attrPath},
			// One wildcard path with the subscriber's isUrgent flag, as
			// connectedhomeip's MTRDevice subscribes (mIsUrgentEvent,
			// MTRDevice_Concrete.mm:3503 at 043d5633).
			EventPaths: []im.ConcreteEventPath{{IsUrgent: true}},
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		b.plantTarget(sub.ID, subTarget{
			subject: contract.Subject{AuthMode: datatype.AuthModePASE}, // a PASE subscriber: the report is not ACL-gated
			src:     peerAddr, hasPeerSourceNodeID: true, peerSourceNodeID: 0xBBBB4444,
			sessionID: sessionID,
		})
		t0 := time.Now()
		sub.TouchLastReport(t0)

		// A critical event and an attribute change, 200 ms after the last report.
		b.EmitEvent(context.Background(), attrPath.Endpoint, 0x003B, 0x01, uint8(1), contract.EventPriority(im.EventPriorityCritical))
		m.OnAttributeChanged(attrPath)

		subscriptionseam.Of(m).Tick(context.Background(), t0.Add(200*time.Millisecond))
		if got, ok := readReportData(t, peerConn, peerSess, 300*time.Millisecond); ok {
			t.Fatalf("a report inside MinIntervalFloor: %d attribute and %d event reports; a critical event does not pass the floor", len(got.Reports), len(got.EventReports))
		}

		// The report's reporter holds the tick until the peer's
		// StatusResponse settles it ([Bridge.deliverOngoingReport]): the
		// test answers it once it has read the report.
		ticked := make(chan struct{})
		go func() {
			defer close(ticked)
			subscriptionseam.Of(m).Tick(context.Background(), t0.Add(time.Second))
		}()
		got, ok := readReportData(t, peerConn, peerSess, 5*time.Second)
		if !ok {
			t.Fatal("no report when the floor ended")
		}
		answerOngoingReport(t, b, sessionID, contract.StatusSuccess)
		<-ticked
		if !got.HasSubscription || got.SubscriptionID != sub.ID {
			t.Fatalf("report of subscription %d (present %v), want %d", got.SubscriptionID, got.HasSubscription, sub.ID)
		}
		if len(got.Reports) != 1 || got.Reports[0].Path.Endpoint != attrPath.Endpoint || got.Reports[0].Path.Cluster != attrPath.Cluster || got.Reports[0].Path.Attribute != attrPath.Attribute {
			t.Fatalf("attribute reports = %+v, want the one changed path %+v", got.Reports, attrPath)
		}
		if len(got.EventReports) != 1 || got.EventReports[0].Path.Cluster != 0x003B || got.EventReports[0].Path.Event != 0x01 {
			t.Fatalf("event reports = %+v, want the one event in the same ReportData", got.EventReports)
		}
		if got.SuppressResponse {
			t.Error("SuppressResponse set on a report that carries data")
		}

		// Nothing is left: no second ReportData a tick or a floor later.
		subscriptionseam.Of(m).Tick(context.Background(), t0.Add(time.Second+250*time.Millisecond))
		subscriptionseam.Of(m).Tick(context.Background(), t0.Add(2*time.Second+250*time.Millisecond))
		if again, ok := readReportData(t, peerConn, peerSess, 300*time.Millisecond); ok {
			t.Fatalf("a second report followed: %d attribute and %d event reports", len(again.Reports), len(again.EventReports))
		}
	})
}
