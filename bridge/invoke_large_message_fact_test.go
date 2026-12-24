// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/channel"
)

// largeMessageFactServer records the Large Message fact its command ran
// with: 1 true, 0 false, -1 unstated.
type largeMessageFactServer struct {
	countingInvokeServer
	fact atomic.Int32
}

func (s *largeMessageFactServer) MatterInvoke(ctx context.Context, cmd datatype.CommandID, fields any) (any, error) {
	switch large, known := contract.SubjectOf(ctx).LargeMessage, contract.SubjectOf(ctx).IsPeer(); {
	case !known:
		s.fact.Store(-1)
	case large:
		s.fact.Store(1)
	default:
		s.fact.Store(0)
	}
	return s.countingInvokeServer.MatterInvoke(ctx, cmd, fields)
}

// bleLikeConn is a reliable connection that is not TCP, as a BTP one.
type bleLikeConn struct{ fakeConn }

type bleAddr struct{}

func (bleAddr) Network() string { return "ble" }
func (bleAddr) String() string  { return "ble" }

func (*bleLikeConn) Remote() net.Addr { return bleAddr{} }

// TestInvokeStatesWhetherTheSessionCarriesLargeMessages: the bridge states
// the session fact the invoke path's Large Message gate reads
// (contract.Subject.LargeMessage) — false over UDP, true over a TCP
// connection — so a Large Message command on a UDP session answers
// InvalidTransportType (matter.js CommandInvokeResponse.ts:281-285 at
// effbe2151, connectedhomeip SecureSession.h:163 at 043d5633).
func TestInvokeStatesWhetherTheSessionCarriesLargeMessages(t *testing.T) {
	t.Parallel()
	path := im.ConcreteCommandPath{Endpoint: 0, Cluster: 0x0006, Command: 0x01}

	t.Run("UDP", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, nw := newStartedBridgeNet(t)
			srv := &largeMessageFactServer{countingInvokeServer: countingInvokeServer{id: 0x0006}}
			srv.fact.Store(-2)
			mustAttachRoot(t, b, []contract.ClusterServer{srv})
			peerConn := memPeer(t, nw)
			proto := buildProtocolHeader(im.InteractionModelProtocolID, im.OpcodeInvokeRequest)
			if err := b.dispatch(context.Background(), secureTestDatagram(t, b, proto, encodeTimedTestInvokeRequest(t, false, path)), routeOf(peerConn.LocalAddr())); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			if got := srv.fact.Load(); got != 0 {
				t.Errorf("fact %d, want 0 (stated: no large messages)", got)
			}
		})
	})

	t.Run("TCP", func(t *testing.T) {
		t.Parallel()
		h := newTCPHarness(t)
		srv := &largeMessageFactServer{countingInvokeServer: countingInvokeServer{id: 0x0006}}
		srv.fact.Store(-2)
		mustAttachRoot(t, h.bridge, []contract.ClusterServer{srv})
		conn, replies := h.dial()
		if err := conn.Send(h.sealedInvoke(0x341)); err != nil {
			t.Fatal(err)
		}
		waitReply(t, "TCP", replies)
		if got := srv.fact.Load(); got != 1 {
			t.Errorf("fact %d, want 1 (stated: large messages)", got)
		}
	})
}

// TestRouteCarriesLargeMessages: a TCP connection does, a UDP address, a
// reliable connection that is not TCP (BTP) and no route do not.
func TestRouteCarriesLargeMessages(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridgeWithSnapshotter(t, wbEmptySnapshotter)
		if carriesLargeMessages(routeOf(&net.UDPAddr{IP: net.IPv6loopback, Port: 5540})) {
			t.Error("a UDP route carries large messages")
		}
		if !carriesLargeMessages(b.routeFor(&fakeConn{})) {
			t.Error("a TCP connection does not carry large messages")
		}
		if carriesLargeMessages(b.routeFor(&bleLikeConn{})) {
			t.Error("a BTP connection carries large messages")
		}
		if carriesLargeMessages(nil) {
			t.Error("no route carries large messages")
		}
	})
}

// sessionIdentityServer records the session identity its command ran with.
type sessionIdentityServer struct {
	countingInvokeServer
	got atomic.Pointer[channel.Session]
	id  atomic.Uint32
}

func (s *sessionIdentityServer) MatterInvoke(ctx context.Context, cmd datatype.CommandID, fields any) (any, error) {
	if sess, ok := core.InvokeSessionFromContext(ctx).(*channel.Session); ok {
		s.got.Store(sess)
	}
	s.id.Store(uint32(core.InvokeSessionIDFromContext(ctx)))
	return s.countingInvokeServer.MatterInvoke(ctx, cmd, fields)
}

// TestInvokeStampsTheSessionIdentity: the bridge names the invoking session
// both by its registry id and by its identity — the session itself — so a
// CSR binds to it as to a session of another stack.
func TestInvokeStampsTheSessionIdentity(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		path := im.ConcreteCommandPath{Endpoint: 0, Cluster: 0x0006, Command: 0x01}
		b, nw := newStartedBridgeNet(t)
		srv := &sessionIdentityServer{countingInvokeServer: countingInvokeServer{id: 0x0006}}
		mustAttachRoot(t, b, []contract.ClusterServer{srv})
		peerConn := memPeer(t, nw)
		proto := buildProtocolHeader(im.InteractionModelProtocolID, im.OpcodeInvokeRequest)
		if err := b.dispatch(context.Background(), secureTestDatagram(t, b, proto, encodeTimedTestInvokeRequest(t, false, path)), routeOf(peerConn.LocalAddr())); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		id := uint16(srv.id.Load())
		if id == 0 {
			t.Fatal("no session id stamped")
		}
		if want := b.lookupSession(datatype.SessionID(id)); want == nil || srv.got.Load() != want {
			t.Errorf("identity %p, want the session of id %d (%p)", srv.got.Load(), id, want)
		}
	})
}
