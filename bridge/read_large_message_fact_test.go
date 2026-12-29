// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// largeMessageReadServer records the Large Message fact its last read ran
// with: 1 true, 0 false, -1 no read yet.
type largeMessageReadServer struct{ fact atomic.Int32 }

func newLargeMessageReadServer() *largeMessageReadServer {
	s := &largeMessageReadServer{}
	s.fact.Store(-1)
	return s
}

func (s *largeMessageReadServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if contract.SubjectOf(ctx).LargeMessage {
		s.fact.Store(1)
	} else {
		s.fact.Store(0)
	}
	return attrID == 0, true
}

func (*largeMessageReadServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*largeMessageReadServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (*largeMessageReadServer) MatterDescribe() contract.ClusterDescription {
	return paritytest.Describe(0x0006)
}

var largeMessageReadPath = im.ConcreteAttributePath{Endpoint: 1, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, Attribute: 0, HasAttribute: true}

// tcpTestRoute is a route over a reliable TCP connection, which carries
// Large Messages ([carriesLargeMessages]).
func tcpTestRoute() net.Addr { return &connRoute{conn: &fakeConn{}} }

// TestReadStatesWhetherTheSessionCarriesLargeMessages: a Read's subject
// says whether its session carries Large Messages — false over UDP, true
// over a TCP connection — so a server whose answer depends on the
// transport (TlsCertificateManagement's certificate fields, Core
// §14.4.5.2, §14.4.5.4; TC_TLSCERT_2_2.py:126-132 at 043d5633) reads it,
// as the invoke path's subject does
// (TestInvokeStatesWhetherTheSessionCarriesLargeMessages).
func TestReadStatesWhetherTheSessionCarriesLargeMessages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		tcp  bool
		want int32
	}{{"UDP", false, 0}, {"TCP", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				const sessionID datatype.SessionID = 94
				b, nw := newStartedBridgeNet(t)
				_, _, peerAddr := chunkTestPeer(t, b, nw, sessionID)
				markPASE(b, sessionID)
				srv := newLargeMessageReadServer()
				d := scopeDispatcher(srv)
				var src net.Addr = peerAddr
				if tc.tcp {
					src = tcpTestRoute()
				}
				hdr := &message.Header{SessionID: sessionID, MessageCounter: 5100}
				proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest, ExchangeID: 0x2211, Initiator: true}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				if err := b.dispatchReadRequest(ctx, inbound{src: routeOf(src), hdr: hdr, proto: proto}, d, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{largeMessageReadPath}}); err != nil {
					t.Fatalf("dispatchReadRequest: %v", err)
				}
				if got := srv.fact.Load(); got != tc.want {
					t.Errorf("fact %d, want %d", got, tc.want)
				}
			})
		})
	}
}

// TestSubscriptionReportsStateWhetherTheirRouteCarriesLargeMessages: a
// subscription's priming report reads for the transport of its Subscribe,
// and every later report for the route it goes out on
// ([Bridge.reportSubject]), as a Read does.
func TestSubscriptionReportsStateWhetherTheirRouteCarriesLargeMessages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		tcp  bool
		want int32
	}{{"UDP", false, 0}, {"TCP", true, 1}} {
		t.Run(tc.name+"/priming", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				srv := newLargeMessageReadServer()
				b, nw := newStartedBridgeNet(t)
				mustAttachRoot(t, b, []contract.ClusterServer{srv})
				if err := b.Reassemble(context.Background()); err != nil {
					t.Fatalf("Reassemble: %v", err)
				}
				b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, slog.New(slog.DiscardHandler)))
				attachPASETestPeer(t, b)
				_, peerAddr := newSubscribeTestPeer(t, nw)
				var src net.Addr = peerAddr
				if tc.tcp {
					src = tcpTestRoute()
				}
				hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 120}
				proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 2, Initiator: true}
				path := largeMessageReadPath
				path.Endpoint = 0
				// Nobody answers the priming report: the subscription is
				// abandoned once the wait ends. What is measured is the
				// read that built the report.
				_ = b.handleSubscribeRequest(context.Background(), inbound{src: routeOf(src), hdr: hdr, proto: proto}, im.SubscribeRequest{AttributeRequests: []im.ConcreteAttributePath{path}, MaxIntervalCeiling: 60})
				if got := srv.fact.Load(); got != tc.want {
					t.Errorf("priming fact %d, want %d", got, tc.want)
				}
			})
		})
		t.Run(tc.name+"/report", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				srv := newLargeMessageReadServer()
				d := scopeDispatcher(srv)
				b := newStartedBridge(t)
				var src net.Addr = &net.UDPAddr{IP: net.IPv6loopback, Port: 5540}
				if tc.tcp {
					src = tcpTestRoute()
				}
				attachPASETestPeer(t, b)
				sub := &subscription.Subscription{
					AttributePaths: []im.ConcreteAttributePath{largeMessageReadPath},
					State:          b.newReportState(nil, subTarget{src: routeOf(src), sessionID: paseTestSessionID, subject: contract.Subject{AuthMode: datatype.AuthModePASE}}),
				}
				target, ok := b.reportTarget(sub)
				if !ok {
					t.Fatal("no target")
				}
				if reports := b.subscriptionAttributeReports(context.Background(), d, target, sub, []im.ConcreteAttributePath{largeMessageReadPath}); len(reports) != 1 {
					t.Fatalf("reports %+v, want one", reports)
				}
				if got := srv.fact.Load(); got != tc.want {
					t.Errorf("report fact %d, want %d", got, tc.want)
				}
			})
		})
	}
}
