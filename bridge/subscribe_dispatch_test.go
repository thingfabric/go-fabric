// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// White-box tests for the extracted subscribe-dispatch helpers:
// the priming report, registerSubscription, chunkReportData.
// Lives in package bridge for unexported-symbol access.

import (
	"cmp"
	"context"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// ─── the priming report ─────────────────────────────────────────────────

// TestPrimingReport_EmptyRequest_EmptyReport verifies that a
// SubscribeRequest with no AttributeRequests and no EventRequests produces an
// empty ReportData with HasSubscription=false.
func TestPrimingReport_EmptyRequest_EmptyReport(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		dispatcher := b.Dispatcher()
		if dispatcher == nil {
			// Start wires the dispatcher via Reassemble.
			t.Fatal("Start left no dispatcher")
		}
		req := im.SubscribeRequest{}
		report, matched := b.primingReport(context.Background(), dispatcher, req)
		if report.HasSubscription {
			t.Error("primingReport: HasSubscription must be false on return")
		}
		if len(report.Reports) != 0 {
			t.Errorf("primingReport: empty request: got %d reports, want 0", len(report.Reports))
		}
		if len(report.EventReports) != 0 {
			t.Errorf("primingReport: empty request: got %d event reports, want 0", len(report.EventReports))
		}
		if matched != 0 {
			t.Errorf("primingReport: empty request: matched = %d, want 0", matched)
		}
	})
}

// TestPrimingReport_SortOrder checks the order of a wildcard's attribute
// reports: ascending by (endpoint, cluster), this module's own order
// ([primingSource]) — matter.js sorts nothing in a read — and within a cluster
// as [im.CompareAttributeIDs] has them.
func TestPrimingReport_SortOrder(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridgeWithSnapshotter(t, manyTempSensorsSnapshotterForTest())
		dispatcher := b.Dispatcher()
		if dispatcher == nil {
			t.Fatal("Start left no dispatcher")
		}
		req := im.SubscribeRequest{
			AttributeRequests: []im.ConcreteAttributePath{
				{HasEndpoint: false, HasCluster: false, HasAttribute: false},
			},
		}
		// A PASE subscriber: the PASE auth mode, not fabric 0, grants.
		report, matched := b.primingReport(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), dispatcher, req)
		if matched != len(report.Reports) {
			t.Errorf("primingReport: matched = %d, want %d (len(report.Reports), no event paths requested)", matched, len(report.Reports))
		}
		endpoints, clusters := map[datatype.EndpointNumber]bool{}, map[datatype.ClusterID]bool{}
		for i := range report.Reports {
			curr := report.Reports[i].Path
			endpoints[curr.Endpoint], clusters[curr.Cluster] = true, true
			if i == 0 {
				continue
			}
			prev := report.Reports[i-1].Path
			order := cmp.Or(cmp.Compare(prev.Endpoint, curr.Endpoint), cmp.Compare(prev.Cluster, curr.Cluster))
			if order == 0 {
				order = im.CompareAttributeIDs(versiontest.Profile(), curr.Cluster, prev.Attribute, curr.Attribute)
			}
			if order >= 0 {
				t.Errorf("sort violation at index %d: [%d] ep=%d cl=0x%04X attr=0x%04X, then ep=%d cl=0x%04X attr=0x%04X",
					i, i-1, prev.Endpoint, prev.Cluster, prev.Attribute,
					curr.Endpoint, curr.Cluster, curr.Attribute)
			}
		}
		if len(endpoints) < 3 || len(clusters) < 3 {
			t.Errorf("%d reports of %d endpoints and %d clusters: too few to show an order", len(report.Reports), len(endpoints), len(clusters))
		}
	})
}

// TestPrimingReport_EventOnlyEmptyLog_Establishes: the matched count is of
// the requested event paths, not of the records in the log. An event-only
// Subscribe (no AttributeRequests) naming an event path the topology has —
// here BridgedDeviceBasicInformation's ReachableChanged (0x03), mandatory
// and listed on every bridged endpoint, standing in for a Switch (0x003B)
// InitialPress (0x01) — must report matched > 0 even when the event log
// has no matching entries yet. An event no server lists is no existent
// path.
//
// A subscriber of a momentary button places its Subscribe BEFORE the first
// press, when the log holds none. A count of the priming log's event
// reports would be zero then, handleSubscribeRequest would answer
// StatusResponse(InvalidAction), and the press would never be reported.
// matter.js counts the existent event paths too (validEvents =
// eventReader.counts.existent, ServerSubscription.ts:724 at 2fc8945be); see
// [Bridge.primingEventPaths].
func TestPrimingReport_EventOnlyEmptyLog_Establishes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridgeWithSnapshotter(t, manyTempSensorsSnapshotterForTest())
		dispatcher := b.Dispatcher()
		if dispatcher == nil {
			t.Fatal("Start left no dispatcher")
		}

		// No EmitEvent calls precede this — the event log is empty, matching
		// a subscribe placed before the button's first press.
		if records := b.EventLog().Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0); len(records) != 0 {
			t.Fatalf("precondition: event log has %d records, want 0 (empty log)", len(records))
		}

		req := im.SubscribeRequest{
			EventRequests: []im.ConcreteEventPath{
				// Wildcard endpoint and cluster: the path resolves to the
				// clusters the test topology has. A concrete path to a cluster
				// the topology lacks is not existent and is rejected, as in
				// matter.js (TestSubscribeRejectsEventPathsTheSubjectMayNotRead).
				{HasEvent: true, Event: 0x03},
			},
		}
		// A PASE subscriber: the PASE auth mode, not fabric 0, grants.
		report, matched := b.primingReport(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), dispatcher, req)
		if matched == 0 {
			t.Fatal("primingReport: matched = 0 for an event-only subscribe with an empty log — would misfire into no_match rejection")
		}
		if matched != len(req.EventRequests) {
			t.Errorf("primingReport: matched = %d, want %d (len(req.EventRequests))", matched, len(req.EventRequests))
		}
		if len(report.EventReports) != 0 {
			t.Errorf("primingReport: EventReports = %d, want 0 (nothing buffered yet on an empty log)", len(report.EventReports))
		}
		if len(report.Reports) != 0 {
			t.Errorf("primingReport: Reports = %d, want 0 (no AttributeRequests in this subscribe)", len(report.Reports))
		}
	})
}

// ─── registerSubscription ───────────────────────────────────────────────────

// TestRegisterSubscription_NoManager_ReturnsZeroSubID verifies that when no
// subscription manager is wired, registerSubscription returns subID=0 and
// leaves initialReport.HasSubscription=false.
func TestRegisterSubscription_NoManager_ReturnsZeroSubID(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// No manager wired on a fresh bridge.
		src := udpRoute{&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5540}}
		hdr := &message.Header{SessionID: 0}
		req := im.SubscribeRequest{}

		sub, err := b.registerSubscription(inbound{src: src, hdr: hdr}, req, b.sessionSubject(hdr.SessionID, false), nil)
		if err != nil {
			t.Fatalf("no manager: err = %v, want nil", err)
		}
		if sub != nil {
			t.Errorf("no manager: subscription %d, want none", sub.ID)
		}
	})
}

// TestRegisterSubscription_KeepSubscriptionsTrue_BothSurvive: two
// SubscribeRequests arriving on the same CASE session, both with
// KeepSubscriptions=true — the default of matter.js's InteractionClient
// (keepSubscriptions = true, InteractionClient.ts:842 at 2fc8945be) — must
// both remain active, a wildcard subscription beside a narrow one, say.
// matter.js only tears down a peer's existing subscriptions when
// KeepSubscriptions=false
// (packages/node/src/node/server/InteractionServer.ts:657 `if (fabric
// !== undefined && !keepSubscriptions)`). A ReplaceSessionDuplicate that
// ignored req.KeepSubscriptions would silently close the first at the
// second SubscribeRequest.
func TestRegisterSubscription_KeepSubscriptionsTrue_BothSurvive(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachSessionLookup(fabricResolvingLookup{fabricMap: map[datatype.SessionID]uint8{42: 1}})
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)

		hdr := &message.Header{SessionID: 42, SourceNodeID: 0xA1B2C3D4, HasSourceNodeID: true}

		req1 := im.SubscribeRequest{
			KeepSubscriptions: true,
			AttributeRequests: []im.ConcreteAttributePath{
				{HasEndpoint: true, Endpoint: 1, HasCluster: true, Cluster: 0x0006, HasAttribute: true, Attribute: 0x0000},
			},
			MinIntervalFloor:   0,
			MaxIntervalCeiling: 60,
		}
		sub1, err := b.registerSubscription(inbound{src: loopbackSrc(), hdr: hdr}, req1, b.sessionSubject(hdr.SessionID, false), nil)
		if err != nil {
			t.Fatalf("registerSubscription (first): %v", err)
		}

		req2 := im.SubscribeRequest{
			KeepSubscriptions: true,
			AttributeRequests: []im.ConcreteAttributePath{
				{HasEndpoint: true, Endpoint: 1, HasCluster: true, Cluster: 0x0008, HasAttribute: true, Attribute: 0x0000},
			},
			MinIntervalFloor:   0,
			MaxIntervalCeiling: 60,
		}
		sub2, err := b.registerSubscription(inbound{src: loopbackSrc(), hdr: hdr}, req2, b.sessionSubject(hdr.SessionID, false), nil)
		if err != nil {
			t.Fatalf("registerSubscription (second): %v", err)
		}

		if _, err := mgr.Get(sub1.ID); err != nil {
			t.Errorf("first subscription %d was closed despite KeepSubscriptions=true: %v", sub1.ID, err)
		}
		if _, err := mgr.Get(sub2.ID); err != nil {
			t.Errorf("second subscription %d not registered: %v", sub2.ID, err)
		}
		if got := mgr.Active(); got != 2 {
			t.Errorf("Active() = %d, want 2 (both subscriptions survive)", got)
		}
	})
}

// ─── chunkReportData ────────────────────────────────────────────────────────

// TestChunkReportData_BudgetSplit verifies that a report large
// enough to exceed reportChunkPayloadBudget in a single datagram is split into
// multiple chunks. The chunk invariants — MoreChunkedMessages flag
// and last-chunk sentinel — mirror Matter §10.7.3.2.
func TestChunkReportData_BudgetSplit(t *testing.T) {
	t.Parallel()

	// Build a report that will exceed the per-chunk budget.
	// reportChunkPayloadBudget is 1100 bytes. Each AttributeReport with a
	// 100-byte byte-slice value encodes to ~130 bytes (TLV path + tag + data),
	// so 20 reports × 130 ≈ 2600 bytes → guaranteed ≥ 2 chunks.
	const reportCount = 20
	value := make([]byte, 100) // 100-byte payload ensures each report is large
	for i := range value {
		value[i] = byte(i)
	}
	reports := make([]im.AttributeReport, reportCount)
	for i := range reports {
		reports[i] = im.AttributeReport{
			Path: im.ConcreteAttributePath{
				HasEndpoint:  true,
				HasCluster:   true,
				HasAttribute: true,
				Endpoint:     datatype.EndpointNumber(i / 5), //nolint:gosec // test data
				Cluster:      datatype.ClusterID(i * 0x100),  //nolint:gosec // test data
				Attribute:    datatype.AttributeID(i),        //nolint:gosec // test data
			},
			Value: im.AttributeValue{Value: append([]byte(nil), value...)},
		}
	}
	report := im.ReportData{
		HasSubscription: true,
		SubscriptionID:  99,
		Reports:         reports,
	}

	chunks, err := chunkReportData(nil, report, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	if len(chunks) <= 1 {
		// Log the single chunk's encoded size to diagnose why chunking did not trigger.
		body, encErr := EncodeReportData(versiontest.IM(), report)
		t.Fatalf("expected multiple chunks for %d ×100-byte reports, got %d chunk(s); encoded size=%d encErr=%v budget=%d",
			reportCount, len(chunks), len(body), encErr, reportChunkPayloadBudget)
	}

	// The last chunk must have MoreChunkedMessages=false (Matter §10.7.3.2).
	if chunks[len(chunks)-1].MoreChunkedMessages {
		t.Error("last chunk must have MoreChunkedMessages=false")
	}
	// All non-last chunks must have MoreChunkedMessages=true.
	for i, ch := range chunks[:len(chunks)-1] {
		if !ch.MoreChunkedMessages {
			t.Errorf("chunk %d (non-final): MoreChunkedMessages=false, want true", i)
		}
	}
	// Sanity: total reports across all chunks equals reportCount.
	var totalReports int
	for _, ch := range chunks {
		totalReports += len(ch.Reports)
	}
	if totalReports != reportCount {
		t.Errorf("total reports across chunks=%d, want %d (no report lost in split)", totalReports, reportCount)
	}
}

// TestRegisterSubscription_KeepSubscriptionsFalse_ReplacesThePeersOthers:
// a second SubscribeRequest on the same CASE session with
// KeepSubscriptions=false ends the first, established one — the manager
// no longer holds it.
func TestRegisterSubscription_KeepSubscriptionsFalse_ReplacesThePeersOthers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachSessionLookup(fabricResolvingLookup{fabricMap: map[datatype.SessionID]uint8{42: 1}})
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)
		hdr := &message.Header{SessionID: 42, SourceNodeID: 0xA1B2C3D4, HasSourceNodeID: true}
		req := func(cluster datatype.ClusterID) im.SubscribeRequest {
			return im.SubscribeRequest{
				AttributeRequests: []im.ConcreteAttributePath{
					{HasEndpoint: true, Endpoint: 1, HasCluster: true, Cluster: cluster, HasAttribute: true, Attribute: 0x0000},
				},
				MaxIntervalCeiling: 60,
			}
		}
		sub1, err := b.registerSubscription(inbound{src: loopbackSrc(), hdr: hdr}, req(0x0006), b.sessionSubject(hdr.SessionID, false), nil)
		if err != nil {
			t.Fatalf("registerSubscription (first): %v", err)
		}
		sub1.EndPriming(time.Now()) // established
		sub2, err := b.registerSubscription(inbound{src: loopbackSrc(), hdr: hdr}, req(0x0008), b.sessionSubject(hdr.SessionID, false), nil)
		if err != nil {
			t.Fatalf("registerSubscription (second): %v", err)
		}
		if _, err := mgr.Get(sub1.ID); err == nil {
			t.Errorf("first subscription %d survived a KeepSubscriptions=false request on its session", sub1.ID)
		}
		if _, err := mgr.Get(sub2.ID); err != nil {
			t.Errorf("second subscription %d not live: %v", sub2.ID, err)
		}
	})
}
