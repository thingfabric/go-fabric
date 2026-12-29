// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestEventInThePrimingReportIsNotReportedAgain: an event fired after
// the subscription was admitted and before its priming report read the
// log goes out in the priming report; the SubscribeResponse hands the
// report's last event number to the subscription, and the first report
// after the priming does not carry the event again.
func TestEventInThePrimingReportIsNotReportedAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newACLTestBridgeNet(t, &aclStoreFake{})
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		attachSpied(b, mgr)
		attachPASETestPeer(t, b)
		var mu sync.Mutex
		var later []im.EventReport
		spyEvents(mgr, func(_ context.Context, _ *subscription.Subscription, events []im.EventReport, _ []im.ConcreteAttributePath) {
			mu.Lock()
			later = append(later, events...)
			mu.Unlock()
		})

		_, src := newSubscribeTestPeer(t, nw)
		hdr := &message.Header{SessionID: paseTestSessionID}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, ExchangeID: 7, Initiator: true}
		req := im.SubscribeRequest{
			AttributeRequests:  []im.ConcreteAttributePath{accessControlACLPath()},
			EventRequests:      []im.ConcreteEventPath{{}},
			MaxIntervalCeiling: 60,
			KeepSubscriptions:  true,
		}
		sub, err := b.registerSubscription(inbound{src: src, hdr: hdr}, req, b.sessionSubject(hdr.SessionID, false), nil)
		if err != nil {
			t.Fatal(err)
		}
		// The event fires while the priming data is being collected.
		b.EmitEvent(context.Background(), 0, 0x0028, 0x00, nil, contract.EventPriorityCritical)
		subCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
		primed, _ := b.primingReport(subCtx, b.Dispatcher(), req)
		if len(primed.EventReports) != 1 {
			t.Fatalf("the priming report carries %d events, want the one fired", len(primed.EventReports))
		}
		primed.HasSubscription, primed.SubscriptionID = true, sub.ID
		if err := b.sendSubscribeResponse(context.Background(), inbound{src: src, hdr: hdr, proto: proto}, req, sub.ID, primed); err != nil {
			t.Fatalf("sendSubscribeResponse: %v", err)
		}
		subscriptionseam.Of(mgr).Tick(context.Background(), b.clk().Now().Add(2*time.Second))
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range later {
			if ev.Number == primed.EventReports[0].Number {
				t.Fatalf("event %d was in the priming report and is reported again after it", ev.Number)
			}
		}
	})
}

// TestReestablishedSubscriptionEventInThePrimingReportIsNotReportedAgain:
// the re-establishment of a former subscription after a restart ends its
// priming as a SubscribeRequest's does — an event fired after the
// subscription was restored and before its priming report read the log
// goes out in the priming report and is not reported again by the engine
// afterwards. matter.js runs the same activation on this path
// (establishFormerSubscription, InteractionServer.ts:857 at 2fc8945be:
// :911 sendInitialReport, then :916 subscription.activate()).
func TestReestablishedSubscriptionEventInThePrimingReportIsNotReportedAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const fabric, subject = 1, 0x1234 // caseOnFabricLookup's subject
		b, nw := newStartedBridgeNet(t)
		srv := &changingOnRead{}
		// The event fires while the priming report reads the attribute, so
		// after the restore and before the report reads the event log.
		srv.onChange = func() { b.EmitEvent(context.Background(), 0, 0x0006, 0x00, nil, contract.EventPriorityCritical) }
		acl := &aclStoreFake{entries: []store.ACLEntry{{FabricIndex: fabric, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE}}}
		ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: acl})
		if err != nil {
			t.Fatal(err)
		}
		mustAttachRoot(t, b, []contract.ClusterServer{ac, srv})
		b.AttachACLLister(core.StoredACL{Store: acl})
		if err := b.Reassemble(context.Background()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		attachSpied(b, mgr)
		lookup, peerSess := newPASETestSessions(t)
		b.AttachSessionLookup(caseOnFabricLookup{SessionLookup: lookup, id: uint16(paseTestSessionID), fabric: fabric})
		var mu sync.Mutex
		var later []im.EventReport
		spyEvents(mgr, func(_ context.Context, _ *subscription.Subscription, events []im.EventReport, _ []im.ConcreteAttributePath) {
			mu.Lock()
			later = append(later, events...)
			mu.Unlock()
		})

		// The peer answers every chunk of the priming report.
		peerConn, peerAddr := newSubscribeTestPeer(t, nw)
		go func() {
			rbuf := make([]byte, 1500)
			for {
				_ = peerConn.SetReadDeadline(time.Now().Add(5 * time.Second))
				n, _, err := peerConn.ReadFromUDP(rbuf)
				if err != nil {
					return
				}
				hdr, hdrLen, err := message.UnmarshalHeader(rbuf[:n])
				if err != nil {
					continue
				}
				plain, _, err := peerSess.Decrypt(&hdr, rbuf[hdrLen:n])
				if err != nil {
					continue
				}
				rproto, _, err := message.UnmarshalProtocolHeader(plain)
				if err == nil && rproto.Opcode == im.OpcodeReportData {
					b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: rproto.ExchangeID, Initiator: rproto.Initiator}, contract.StatusSuccess)
				}
			}
		}()
		rec := subscription.PeerSubscription{
			SubscriptionID: 0x5150, FabricIndex: fabric, PeerNodeID: subject,
			AttributeRequests:  []im.ConcreteAttributePath{changingPath()},
			EventRequests:      []im.ConcreteEventPath{{}},
			MaxIntervalCeiling: 60, MaxInterval: 60,
		}
		if err := b.establishFormerSubscription(context.Background(), rec, peerLink{sessionID: paseTestSessionID, addr: peerAddr}); err != nil {
			t.Fatalf("establishFormerSubscription: %v", err)
		}
		// The priming report read the log after the event fired, under the
		// subject the re-establishment reads for: the same read now returns it.
		readCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: subject})
		primed, _ := b.primingReport(readCtx, b.Dispatcher(), im.SubscribeRequest{EventRequests: rec.EventRequests})
		if len(primed.EventReports) != 1 {
			t.Fatalf("the event log holds %d events for the subscriber, want the one fired during the priming read", len(primed.EventReports))
		}
		sub, err := mgr.Get(rec.SubscriptionID)
		if err != nil {
			t.Fatal(err)
		}
		// Past the send interval the engine reports whatever is owed.
		subscriptionseam.Of(mgr).Tick(context.Background(), b.clk().Now().Add(sub.SendInterval()+time.Second))
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range later {
			if ev.Number == primed.EventReports[0].Number {
				t.Fatalf("event %d was in the priming report and is reported again after it", ev.Number)
			}
		}
	})
}
