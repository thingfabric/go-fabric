// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// taggedSessions is a [supersessionRegistry] whose sessions carry CATs.
type taggedSessions struct {
	*supersessionRegistry
	cats map[datatype.SessionID][]uint32
}

func (r taggedSessions) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	d, ok := r.supersessionRegistry.DescriptorFor(id)
	d.PeerCATs = r.cats[id]
	return d, ok
}

// movedSubscription subscribes over session former, whose peer reads the
// attribute by its CAT alone, and lets session newer supersede it. The newer
// session's peer is the same node with newerCATs.
func movedSubscription(t *testing.T, newerCATs []uint32) (b *Bridge, sub *subscription.Subscription, newer datatype.SessionID) {
	t.Helper()
	const former, tag = datatype.SessionID(50), uint32(0xABCD_0002)
	newer = former + 1
	peer := datatype.NodeID(readsNothingSubject)
	acl := &switchableACL{}
	acl.set(contract.ACLEntry{
		FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE,
		Subjects: []uint64{0xFFFF_FFFD_0000_0000 | uint64(tag)},
	})
	b = readsNothingBridge(t, acl, &countingOnOff{})
	b.AttachSessionLookup(taggedSessions{
		&supersessionRegistry{
			live:     map[uint16]bool{uint16(former): true, uint16(newer): true},
			subjects: map[uint16]datatype.NodeID{uint16(former): peer, uint16(newer): peer},
		},
		map[datatype.SessionID][]uint32{former: {tag}, newer: newerCATs},
	})
	m := subscription.NewManager(subscription.Config{}, nil)
	b.AttachSubscriptionManager(m)
	sub, err := m.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: peer, SessionID: former, MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{rootOnOffPath()},
	})
	if err != nil {
		t.Fatal(err)
	}
	b.reports.storeTarget(sub.ID, subTarget{src: loopbackSrc(), sessionID: former, subject: b.sessionSubject(former, true)})
	if n := len(reportedAttributes(b, sub)); n != 1 {
		t.Fatalf("%d attributes reported on the former session, want 1: its peer has the tag", n)
	}
	b.SessionSuperseded(former, newer)
	return b, sub, newer
}

// reportedAttributes is what a report of sub's attribute carries now.
func reportedAttributes(b *Bridge, sub *subscription.Subscription) []im.AttributeReport {
	target, ok := b.subscriptionTargetOf(sub)
	if !ok {
		return nil
	}
	return b.subscriptionAttributeReports(context.Background(), b.Dispatcher(), target, sub, sub.AttributePaths)
}

// TestAReportOfAMovedSubscriptionReadsAsTheNewSessionsSubject pins how a report
// reads after its subscription moved to a session of the same node without the
// tag the access rests on: as the subject captured at the Subscribe, whose tag
// still grants it. The subject derived from the session for each report turns
// this expectation round.
func TestAReportOfAMovedSubscriptionReadsAsTheNewSessionsSubject(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, sub, newer := movedSubscription(t, nil)
		if sub.CurrentSessionID() != newer {
			t.Fatalf("the subscription is on session %d", sub.CurrentSessionID())
		}
		if subject := b.sessionSubject(newer, true); len(subject.CATs) != 0 {
			t.Fatalf("the newer session has the tags %v", subject.CATs)
		}
		target, _ := b.subscriptionTargetOf(sub)
		target.subject = b.sessionSubject(newer, true)
		if n := len(b.subscriptionAttributeReports(t.Context(), b.Dispatcher(), target, sub, sub.AttributePaths)); n != 0 {
			t.Fatalf("the newer session's own subject reads %d attributes, want none", n)
		}
		if n := len(reportedAttributes(b, sub)); n != 1 {
			t.Errorf("%d attributes reported, want 1: today's report keeps the captured subject", n)
		}
	})
}

// TestSupersessionOntoOtherCATs pins the bridge's check of a superseding
// session: it compares the fabric and the node and leaves the tags to the
// session registry, so a session with other tags takes the subscription too.
func TestSupersessionOntoOtherCATs(t *testing.T) {
	t.Parallel()
	for name, cats := range map[string][]uint32{"the same": {0xABCD_0002}, "a newer version": {0xABCD_0003}, "another": {0x1234_0001}, "none": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				_, sub, newer := movedSubscription(t, cats)
				if sub.IsClosed() || sub.CurrentSessionID() != newer {
					t.Errorf("closed %v, on %d; want open on %d", sub.IsClosed(), sub.CurrentSessionID(), newer)
				}
			})
		})
	}
}
