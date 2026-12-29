// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"reflect"
	"runtime"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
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

// The sessions and the tag of the tests below: the attribute is readable by the
// tag alone, on fabric 1 and on fabric 2.
const (
	taggedFormer = datatype.SessionID(50)
	taggedNewer  = datatype.SessionID(51)
	readingTag   = uint32(0xABCD_0002)
)

// taggedSubscription is a subscription on session former, whose peer has
// readingTag, beside a newer session of the same node; sessions' entries may be
// changed.
func taggedSubscription(t *testing.T) (*Bridge, *subscription.Subscription, taggedSessions) {
	t.Helper()
	peer := datatype.NodeID(readsNothingSubject)
	acl := &switchableACL{}
	reads := func(fabric datatype.FabricIndex) contract.ACLEntry {
		return contract.ACLEntry{
			FabricIndex: fabric, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE,
			Subjects: []uint64{0xFFFF_FFFD_0000_0000 | uint64(readingTag)},
		}
	}
	acl.set(reads(1), reads(2))
	b := readsNothingBridge(t, acl, &countingOnOff{})
	sessions := taggedSessions{
		&supersessionRegistry{
			live:     map[uint16]bool{uint16(taggedFormer): true, uint16(taggedNewer): true},
			subjects: map[uint16]datatype.NodeID{uint16(taggedFormer): peer, uint16(taggedNewer): peer},
			pase:     map[uint16]bool{},
		},
		map[datatype.SessionID][]uint32{taggedFormer: {readingTag}, taggedNewer: {readingTag}},
	}
	b.AttachSessionLookup(sessions)
	m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	b.AttachSubscriptionManager(m)
	sub, err := m.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: peer, SessionID: taggedFormer, MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{rootOnOffPath()},
		State:          b.newReportState(m, subTarget{src: loopbackSrc(), sessionID: taggedFormer, subject: b.sessionSubject(taggedFormer, true)}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := reportedAttributes(b, sub); n != 1 {
		t.Fatalf("%d attributes reported on the former session, want 1: its peer has the tag", n)
	}
	return b, sub, sessions
}

// ended is what [reportedAttributes] says of a subscription without a next report.
const ended = -1

// reportedAttributes counts what a report of sub's attribute carries now.
func reportedAttributes(b *Bridge, sub *subscription.Subscription) int {
	target, ok := b.reportTarget(sub)
	if !ok {
		return ended
	}
	return len(b.subscriptionAttributeReports(context.Background(), b.Dispatcher(), target, sub, sub.AttributePaths))
}

// TestAReportReadsAsItsSessionsSubject: a report is judged by the subject of the
// session it goes out on at that moment, tags included, not by a copy taken at
// the Subscribe. matter.js reads an update as the actor of the exchange it opens
// on the subscription's session
// (packages/node/src/node/server/ServerSubscription.ts:890-895 at 2fc8945be).
// What the session's id names has to be the subscriber still, or the
// subscription ends.
func TestAReportReadsAsItsSessionsSubject(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(s taggedSessions)
		want   int
	}{
		{"nothing changed", func(taggedSessions) {}, 1},
		{"the session lost the tag", func(s taggedSessions) { s.cats[taggedFormer] = nil }, 0},
		{"the session has another version of the tag", func(s taggedSessions) { s.cats[taggedFormer] = []uint32{readingTag - 1} }, 0},
		{"the id names another node", func(s taggedSessions) { s.subjects[uint16(taggedFormer)] = 0xCCCC }, ended},
		{"the id names another fabric's session", func(s taggedSessions) { s.fabrics = map[datatype.SessionID]uint8{taggedFormer: 2} }, ended},
		{"the id names a PASE session", func(s taggedSessions) { s.pase[uint16(taggedFormer)] = true }, ended},
		{"the session is gone", func(s taggedSessions) { s.live[uint16(taggedFormer)] = false }, ended},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, sub, sessions := taggedSubscription(t)
				c.change(sessions)
				if n := reportedAttributes(b, sub); n != c.want {
					t.Errorf("%d attributes reported, want %d", n, c.want)
				}
				if sub.IsClosed() != (c.want == ended) {
					t.Errorf("closed %v, want %v", sub.IsClosed(), c.want == ended)
				}
			})
		})
	}
}

// TestAPASESubscriptionKeepsItsSubject: a subscription made over PASE reads as
// the commissioner after AddNOC put its session onto a fabric.
func TestAPASESubscriptionKeepsItsSubject(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, _, sessions := taggedSubscription(t)
		sessions.pase[uint16(taggedFormer)] = true
		captured := contract.Subject{AuthMode: datatype.AuthModePASE}
		sub := b.plantTarget(77, subTarget{src: loopbackSrc(), sessionID: taggedFormer, subject: captured})
		if target, ok := b.reportTarget(sub); !ok || !reflect.DeepEqual(target.subject, captured) {
			t.Errorf("routed %v, reads as %+v; want %+v", ok, target.subject, captured)
		}
		sessions.pase[uint16(taggedFormer)] = false // the id names a CASE session now
		if target, ok := b.reportTarget(sub); ok {
			t.Errorf("on a session that is not PASE it reads as %+v, want no report", target.subject)
		}
	})
}

// TestSupersessionOntoOtherCATsMovesNothing: a superseding session takes the
// former one's subscriptions only with the same CASE Authenticated Tags, as a
// set. Ports the rule of matter.js supersedes and hasEqualCats
// (packages/protocol/src/session/SessionManager.ts:1250-1258 at 2fc8945be) for
// the bridge's own check.
func TestSupersessionOntoOtherCATsMovesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		former, newer []uint32
		moves         bool
	}{
		{"the same", []uint32{readingTag}, []uint32{readingTag}, true},
		{"the same in another order, one twice", []uint32{readingTag, 0x1234_0001}, []uint32{0x1234_0001, readingTag, readingTag}, true},
		{"a newer version", []uint32{readingTag}, []uint32{readingTag + 1}, false},
		{"another", []uint32{readingTag}, []uint32{0x1234_0001}, false},
		{"one more", []uint32{readingTag}, []uint32{readingTag, 0x1234_0001}, false},
		{"one less", []uint32{readingTag, 0x1234_0001}, []uint32{readingTag}, false},
		{"none", []uint32{readingTag}, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, sub, sessions := taggedSubscription(t)
				sessions.cats[taggedFormer], sessions.cats[taggedNewer] = c.former, c.newer
				target, _ := b.plantedTarget(sub.ID)
				target.subject = b.sessionSubject(taggedFormer, true)
				b.plantTarget(sub.ID, target)
				b.SessionSuperseded(taggedFormer, taggedNewer)
				want := taggedFormer
				if c.moves {
					want = taggedNewer
				}
				target, _ = b.plantedTarget(sub.ID)
				if sub.IsClosed() || sub.CurrentSessionID() != want || target.sessionID != want {
					t.Errorf("closed %v, on %d, reports on %d; want open on %d", sub.IsClosed(), sub.CurrentSessionID(), target.sessionID, want)
				}
			})
		})
	}
}

// TestTwoSupersessionsAtOnceLeaveNoReportBehind: of two supersessions that run
// into each other, the reports follow the last. The middle session's close then
// leaves the subscription, which goes on reporting on the last one.
func TestTwoSupersessionsAtOnceLeaveNoReportBehind(t *testing.T) {
	t.Parallel()
	const last = datatype.SessionID(52)
	for range 200 {
		b, sub, sessions := taggedSubscription(t)
		sessions.mu.Lock()
		sessions.live[uint16(last)], sessions.subjects[uint16(last)] = true, datatype.NodeID(readsNothingSubject)
		sessions.cats[last] = []uint32{readingTag}
		sessions.mu.Unlock()
		var both sync.WaitGroup
		both.Go(func() { b.SessionSuperseded(taggedFormer, taggedNewer) })
		both.Go(func() {
			for sub.CurrentSessionID() != taggedNewer {
				runtime.Gosched()
			}
			b.SessionSuperseded(taggedNewer, last)
		})
		both.Wait()
		sessions.mu.Lock()
		sessions.live[uint16(taggedNewer)] = false
		sessions.mu.Unlock()
		b.SessionClosed(taggedNewer)
		if target, ok := reportStateOf(sub).current(); !ok || target.sessionID != last || sub.IsClosed() || reportedAttributes(b, sub) != 1 {
			t.Fatalf("closed %v, routed %v, reports on %d; want the attribute on %d", sub.IsClosed(), ok, target.sessionID, last)
		}
	}
}

// TestFollowReadsTheSessionUnderTheStatesLock is the interleaving the test above
// may miss: a follow that waits for the state's lock while a later supersession
// re-points the reports must find the later session.
func TestFollowReadsTheSessionUnderTheStatesLock(t *testing.T) {
	t.Parallel()
	const last = datatype.SessionID(52)
	b, sub, _ := taggedSubscription(t)
	st := reportStateOf(sub)
	st.m.MoveSession(taggedFormer, taggedNewer)
	st.mu.Lock()
	followed := make(chan bool)
	go func() { followed <- st.follow(sub) }()
	for range 10_000 {
		runtime.Gosched() // follow is at the lock by then
	}
	st.m.MoveSession(taggedNewer, last)
	st.target = b.supersededTarget(st.target, last)
	st.mu.Unlock()
	if <-followed || st.target.sessionID != last {
		t.Errorf("the reports go to %d, want %d", st.target.sessionID, last)
	}
}

// TestAReportFollowsASupersessionUnderWay: a report that finds its session gone
// before the reports were re-pointed goes on with the newer session.
func TestAReportFollowsASupersessionUnderWay(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, sub, sessions := taggedSubscription(t)
		reportStateOf(sub).m.MoveSession(taggedFormer, taggedNewer)
		sessions.live[uint16(taggedFormer)] = false
		if n := reportedAttributes(b, sub); n != 1 || sub.IsClosed() {
			t.Errorf("%d attributes reported, closed %v; want the attribute on the newer session", n, sub.IsClosed())
		}
	})
}
