// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"slices"
	"testing"

	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/datatype"
)

// TestReportDropsListedRawSession (review II, R2-P6-store-2203, decision
// 207, fable-6b-w2 G1 module rule): a raw-route session the camera stops
// listing in CurrentSessions without an End leaves the requestor once an
// earlier report listed it — the rule the registry applies to its own
// sessions; a report that never listed it (one built before the offer)
// leaves it, a session the registry names is the registry's, and another
// endpoint's entry stays; a new session under a reused id starts
// unlisted. Before, the entry stayed for good, the sweep
// counted it as held and the requestor accepted signals for the dead id.
func TestReportDropsListedRawSession(t *testing.T) {
	t.Parallel()
	f := newPSFixture()
	f.svc.reported = f.svc.reconcile
	f.pastFirstBatch()
	if _, err := f.establish(t, datatype.EndpointNumber(psEndpoint), psOfferRequest(nil)); err != nil {
		t.Fatalf("establish: %v", err)
	}
	held := func(id uint16) bool {
		return slices.ContainsFunc(f.sessions(), func(s wrdef.WebRTCSessionStruct) bool { return s.Id == id })
	}
	// A report without the fresh session: it was never listed, so it stays.
	f.setCamera(datatype.EndpointNumber(psEndpoint), []sessionPeer{{3, datatype.NodeID(psServer)}})
	f.batch()
	if !held(9) {
		t.Fatal("a report that never listed the raw session removed it")
	}
	// Listed, then gone without an End (the camera restarted).
	_ = f.upsert(context.Background(), trackedSession(func(s *wrdef.WebRTCSessionStruct) {
		s.Id, s.PeerEndpointId = 4, datatype.EndpointNumber(psOtherEndpoint)
	}))
	f.setCamera(datatype.EndpointNumber(psEndpoint), []sessionPeer{{9, datatype.NodeID(psServer)}})
	f.batch()
	f.svc.w.startedUp(datatype.NodeID(psCamera))
	f.setCamera(datatype.EndpointNumber(psEndpoint), []sessionPeer{})
	f.batch()
	if held(9) {
		t.Errorf("requestor after the camera dropped the listed raw session = %+v, want it gone", f.sessions())
	}
	if _, ok := f.svc.ps.offerOf(f.svc.ps.key(target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, 9)); ok {
		t.Error("the dropped session's offer is still recorded")
	}
	if !held(4) {
		t.Error("another endpoint's entry was removed")
	}

	// The camera hands id 9 to a new session; the old one was listed. A
	// report built before the new offer lists nothing: the new session
	// starts unlisted, as a new registry life does, and stays.
	f.setCamera(datatype.EndpointNumber(psEndpoint), []sessionPeer{{9, datatype.NodeID(psServer)}})
	if _, err := f.establish(t, datatype.EndpointNumber(psEndpoint), psOfferRequest(nil)); err != nil {
		t.Fatalf("establish: %v", err)
	}
	f.batch() // lists 9: the old session's mark
	// The camera loses 9 without an End and answers a new offer with 9 …
	if _, err := f.establish(t, datatype.EndpointNumber(psEndpoint), psOfferRequest(nil)); err != nil {
		t.Fatalf("establish again: %v", err)
	}
	f.setCamera(datatype.EndpointNumber(psEndpoint), []sessionPeer{})
	f.batch() // … a report built before the new offer
	if !held(9) {
		t.Error("a report built before a new session under a reused id removed it")
	}
}

// TestReportKeepsSessionAnsweredDuringItsDrop (review II, R2-C2-conc-2202):
// a new raw session the camera answers under a listed id between the
// report's read of the mark and the drop is not removed for the older
// session's absence: the drop decides under recordMu, where learn records
// the new session unlisted.
func TestReportKeepsSessionAnsweredDuringItsDrop(t *testing.T) {
	t.Parallel()
	f := newPSFixture()
	f.svc.reported = f.svc.reconcile
	f.pastFirstBatch()
	if _, err := f.establish(t, datatype.EndpointNumber(psEndpoint), psOfferRequest(nil)); err != nil {
		t.Fatalf("establish: %v", err)
	}
	f.setCamera(datatype.EndpointNumber(psEndpoint), []sessionPeer{{9, datatype.NodeID(psServer)}})
	f.batch() // lists 9
	at := target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}
	unlisted := f.svc.ps.unlisted(at, nil, f.svc.m.sessions.knows)
	if !slices.Equal(unlisted, []sessionKey{{at, 9}}) {
		t.Fatalf("the report decided to drop %v, want the listed session", unlisted)
	}
	// The camera restarted and answers a new offer with 9 again.
	if _, err := f.establish(t, at.endpointID, psOfferRequest(nil)); err != nil {
		t.Fatalf("establish during the drop: %v", err)
	}
	if f.svc.ps.dropListed(unlisted[0]) {
		t.Error("the new session was dropped")
	}
	if !slices.ContainsFunc(f.sessions(), func(s wrdef.WebRTCSessionStruct) bool { return s.Id == 9 }) {
		t.Errorf("requestor after a report raced a new session under the id = %+v, want the new session kept", f.sessions())
	}
	if _, ok := f.svc.ps.offerOf(f.svc.ps.key(target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, 9)); !ok {
		t.Error("the new session's offer was dropped")
	}
}
