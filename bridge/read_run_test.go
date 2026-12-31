// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// caseLookup describes every session of an attached lookup as the CASE
// session of the tests' subject on fabric 1.
type caseLookup struct{ SessionLookup }

func (caseLookup) DescriptorFor(datatype.SessionID) (SessionDescriptor, bool) {
	return SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: 1, PeerNodeID: datatype.NodeID(readsNothingSubject)}, true
}

func markCASE(b *Bridge) {
	b.mu.RLock()
	inner := b.sessions
	b.mu.RUnlock()
	b.AttachSessionLookup(caseLookup{inner})
}

func (s *switchableACL) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// TestOneReadListsTheACLOncePerChunk: a read, a subscribe and a report ask
// the ACL source a fixed number of times, however many paths they name and
// however many locations those resolve to.
func TestOneReadListsTheACLOncePerChunk(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 71
		b, nw := newStartedBridgeNet(t)
		acl := &switchableACL{}
		acl.set(otherAdminEntry(0xA0AD))
		mustAttachRoot(t, b, []contract.ClusterServer{&countingOnOff{}, &countingLevel{}})
		b.AttachACLLister(acl)
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		_, _, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		markCASE(b)
		events := make([]im.ConcreteEventPath, 20)
		for i := range events {
			events[i] = im.ConcreteEventPath{HasEndpoint: true, HasCluster: true, Cluster: 0x0028, HasEvent: true, Event: datatype.EventID(i)}
		}
		counter := datatype.MessageCounter(5000)
		rx := func(opcode uint8) inbound {
			counter++
			return inbound{src: peerAddr, hdr: &message.Header{SessionID: sessionID, MessageCounter: counter}, proto: message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: opcode, ExchangeID: datatype.ExchangeID(counter), Initiator: true}}
		}
		listings := func(what string, atMost int, run func()) {
			t.Helper()
			before := acl.count()
			run()
			if got := acl.count() - before; got == 0 || got > atMost {
				t.Errorf("%s listed the ACL %d times, want 1 to %d", what, got, atMost)
			}
		}
		listings("a read", 1, func() {
			req := im.ReadRequest{AttributeRequests: repeatedWildcardPaths(200), EventRequests: events}
			if err := b.dispatchReadRequest(t.Context(), rx(im.OpcodeReadRequest), b.Dispatcher(), req); err != nil {
				t.Errorf("dispatchReadRequest: %v", err)
			}
		})
		listings("a subscribe", 2, func() {
			req := im.SubscribeRequest{AttributeRequests: repeatedWildcardPaths(200), EventRequests: events, MaxIntervalCeiling: 60}
			_ = b.subscribeWith(t.Context(), b.Dispatcher(), rx(im.OpcodeSubscribeRequest), req)
		})
		target, sub := readsNothingSubscription(repeatedWildcardPaths(200)...)
		listings("a report", 1, func() { b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) })
	})
}

// TestAnACLChangeTakesEffectAtTheNextChunk: a grant withdrawn while a read
// waits for the answer to a chunk is gone for the chunk after it.
func TestAnACLChangeTakesEffectAtTheNextChunk(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 72
		b, nw := newStartedBridgeNet(t)
		acl := &switchableACL{}
		acl.set(viewEntry())
		mustAttachRoot(t, b, []contract.ClusterServer{&countingOnOff{}, &countingLevel{}})
		b.AttachACLLister(acl)
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		markCASE(b)
		done := make(chan error, 1)
		go func() {
			done <- b.dispatchReadRequest(t.Context(), inbound{
				src: peerAddr, hdr: &message.Header{SessionID: sessionID, MessageCounter: 5000},
				proto: message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest, ExchangeID: 0x2301, Initiator: true},
			}, b.Dispatcher(), im.ReadRequest{AttributeRequests: repeatedWildcardPaths(200)})
		}()
		hdr, proto, reports, more := readReportChunk(t, peerConn, peerSess)
		if reports == 0 || !more {
			t.Fatalf("first chunk: %d reports, more %t; want a full chunk with more to follow", reports, more)
		}
		acl.set(otherAdminEntry(0xA0AD))
		b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: proto.ExchangeID, Initiator: proto.Initiator}, contract.StatusSuccess)
		// The entry that did not fit the first chunk goes out as it was read.
		if _, _, reports, more = readReportChunk(t, peerConn, peerSess); reports > 1 || more {
			t.Errorf("the chunk after the grant was withdrawn: %d reports, more %t; want at most the one read before", reports, more)
		}
		if err := <-done; err != nil {
			t.Errorf("dispatchReadRequest: %v", err)
		}
	})
}

// closingOnOff closes the session of the read that reaches it.
type closingOnOff struct {
	countingOnOff
	close func()
}

func (c *closingOnOff) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	v, ok := c.countingOnOff.MatterRead(ctx, attrID)
	if ok {
		c.close()
	}
	return v, ok
}

// TestAReadEndsWithItsSession: a walk over the node ends once the session
// it runs on has closed, and sends nothing.
func TestAReadEndsWithItsSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 73
		b, nw := newStartedBridgeNet(t)
		acl := &switchableACL{}
		acl.set(viewEntry())
		srv := &closingOnOff{close: func() { b.SessionClosed(sessionID) }}
		mustAttachRoot(t, b, []contract.ClusterServer{srv})
		b.AttachACLLister(acl)
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		markCASE(b)
		err := b.dispatchReadRequest(t.Context(), inbound{
			src: peerAddr, hdr: &message.Header{SessionID: sessionID, MessageCounter: 5000},
			proto: message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest, ExchangeID: 0x2302, Initiator: true},
		}, b.Dispatcher(), im.ReadRequest{AttributeRequests: repeatedWildcardPaths(200)})
		if !errors.Is(err, errChunkWaitAborted) {
			t.Errorf("dispatchReadRequest: %v, want %v", err, errChunkWaitAborted)
		}
		if n := srv.reads.Load(); n != 1 {
			t.Errorf("the server was read %d times, want 1: the session closed with the first", n)
		}
		synctest.Wait()
		if proto, _, got := readOneIMDatagram(t, peerConn, peerSess, time.Second); got {
			t.Errorf("opcode %#x went out on the closed session", proto.Opcode)
		}
	})
}

// TestAHeldClusterIsNotRead: a cluster the DataVersionFilters of a read or
// a subscribe name at its version is not read; the subscribe is
// established by it all the same, and a filter of another version changes
// nothing.
//
// Mirrors matter.js packages/protocol/src/action/server/AttributeReadResponse.ts:276-281, skipVersion,
// :367-386, readClusterForWildcard at 2fc8945be: the version is compared before the state is read.
func TestAHeldClusterIsNotRead(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		acl := &switchableACL{}
		acl.set(viewEntry())
		srv := &countingOnOff{}
		b := readsNothingBridge(t, acl, srv)
		d := b.Dispatcher()
		version, ok := d.CurrentDataVersion(t.Context(), 0, 0x0006)
		if !ok {
			t.Fatal("no DataVersion of the cluster")
		}
		target, _ := readsNothingSubscription()
		ctx := contract.WithSubject(t.Context(), target.subject)
		paths := []im.ConcreteAttributePath{rootOnOffPath(), {HasCluster: true, Cluster: 0x0006}}
		for _, held := range []bool{true, false} {
			filter := im.DataVersionFilter{Cluster: 0x0006, DataVersion: version}
			if !held {
				filter.DataVersion++
			}
			filters := []im.DataVersionFilter{filter}
			before := srv.reads.Load()
			rd := im.HandleReadRequest(ctx, d, target.subject, im.ReadRequest{AttributeRequests: paths, DataVersionFilters: filters})
			req := im.SubscribeRequest{AttributeRequests: paths, DataVersionFilters: filters}
			subCtx := withReadAuthority(ctx, d)
			source := b.newPrimingSource(subCtx, d, req)
			primed := 0
			for _, more := source.next(); more; _, more = source.next() {
				primed++
			}
			if reads := srv.reads.Load() - before; held != (reads == 0) {
				t.Errorf("held %t: the server was read %d times", held, reads)
			}
			if held != (len(rd.Reports) == 0) || held != (primed == 0) {
				t.Errorf("held %t: %d reports of the read, %d of the priming", held, len(rd.Reports), primed)
			}
			if !b.primingMatches(subCtx, d, req) {
				t.Errorf("held %t: the subscribe matches nothing", held)
			}
		}
	})
}
