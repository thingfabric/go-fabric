// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// readCloseSessionTargets collects the header session ids of the
// datagrams peer receives until it stays quiet for a moment.
func readCloseSessionTargets(t *testing.T, peer deadlineConn) []uint16 {
	t.Helper()
	var ids []uint16
	buf := make([]byte, 2048)
	for {
		_ = peer.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, _, err := peer.ReadFromUDP(buf)
		if err != nil {
			return ids
		}
		hdr, _, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatalf("datagram header: %v", err)
		}
		ids = append(ids, uint16(hdr.SessionID))
	}
}

// TestCloseFabricSessionsExcept_TellsEachOtherSession: the NOC-rotation
// path tells every other session of the rotated fabric with a CloseSession
// and closes it; the invoking session and another fabric's session stay
// open and are not told (matter.js Fabric.ts:441-448 at effbe2151 replaced →
// initiateClose → the gracefulClose observer, ExchangeManager.ts:767 at effbe2151,
// → ExchangeManager.ts:790-800 at effbe2151, #sendCloseSession).
func TestCloseFabricSessionsExcept_TellsEachOtherSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		nw := newTestNet()
		dev := startResumeDevice(t, nw, newMemSubscriptionStore(), nil)
		peer := memPeer(t, nw)
		peerAddr := peer.UDPAddr()
		const (
			invoking = uint16(0x0F01)
			sibling  = uint16(0x0F02)
			unrouted = uint16(0x0F03) // never carried a message: nowhere to tell it
			other    = uint16(0x0F04) // another fabric
		)
		for _, s := range []struct {
			sid    datatype.SessionID
			fabric datatype.FabricIndex
		}{{datatype.SessionID(invoking), resumeFabricIndex}, {datatype.SessionID(sibling), resumeFabricIndex}, {datatype.SessionID(unrouted), resumeFabricIndex}, {datatype.SessionID(other), resumeFabricIndex + 1}} {
			if _, err := openAt(dev.sessions, s.sid, false, s.fabric, datatype.NodeID(resumeDeviceNode), datatype.NodeID(resumeCtrlNode+uint64(s.sid)), s.sid+0x100, nil, peerLossKeys(t)); err != nil {
				t.Fatal(err)
			}
			if s.sid != datatype.SessionID(unrouted) {
				dev.br.bindSessionRoute(s.sid, routeOf(peerAddr))
			}
		}

		dev.br.CloseFabricSessionsExcept(resumeFabricIndex, datatype.SessionID(invoking))

		if got := readCloseSessionTargets(t, peer); len(got) != 1 || got[0] != sibling+0x100 {
			t.Fatalf("CloseSession sent on peer sessions %#x, want [%#x]", got, sibling+0x100)
		}
		for _, sid := range []uint16{sibling, unrouted} {
			if _, err := dev.sessions.Get(datatype.SessionID(sid)); !errors.Is(err, operational.ErrSessionNotFound) {
				t.Errorf("session %#x after the rotation: %v, want closed", sid, err)
			}
		}
		for _, sid := range []uint16{invoking, other} {
			if _, err := dev.sessions.Get(datatype.SessionID(sid)); err != nil {
				t.Errorf("session %#x must stay open: %v", sid, err)
			}
		}
	})
}

// TestEmitFabricRemoved_InvokingSessionLast: inside the command the
// other sessions are told and closed at once, the invoking session closes
// after the response without a CloseSession; outside a command every
// session is told and closed (matter.js Fabric.ts:456-466, :493-497,
// NodeSession.ts:438-453).
func TestEmitFabricRemoved_InvokingSessionLast(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		nw := newTestNet()
		dev := startResumeDevice(t, nw, newMemSubscriptionStore(), nil)
		peer := memPeer(t, nw)
		peerAddr := peer.UDPAddr()
		const (
			invoking = uint16(0x1101)
			sibling  = uint16(0x1102)
		)
		for _, sid := range []uint16{invoking, sibling} {
			if _, err := openAt(dev.sessions, datatype.SessionID(sid), false, resumeFabricIndex, datatype.NodeID(resumeDeviceNode), datatype.NodeID(resumeCtrlNode+uint64(sid)), datatype.SessionID(sid+0x100), nil, peerLossKeys(t)); err != nil {
				t.Fatal(err)
			}
			dev.br.bindSessionRoute(datatype.SessionID(sid), routeOf(peerAddr))
		}
		after := &im.AfterResponse{}
		ctx := mattercore.WithInvokeSessionID(im.WithAfterResponse(context.Background(), after), datatype.SessionID(invoking))
		dev.br.EmitFabricRemoved(ctx, resumeFabricIndex)
		if _, err := dev.sessions.Get(datatype.SessionID(sibling)); !errors.Is(err, operational.ErrSessionNotFound) {
			t.Errorf("the other session before the response: %v, want closed", err)
		}
		if _, err := dev.sessions.Get(datatype.SessionID(invoking)); err != nil {
			t.Fatalf("the invoking session closed before its response: %v", err)
		}
		after.Run()
		if _, err := dev.sessions.Get(datatype.SessionID(invoking)); !errors.Is(err, operational.ErrSessionNotFound) {
			t.Errorf("the invoking session after the response: %v, want closed", err)
		}
		if got := readCloseSessionTargets(t, peer); len(got) != 1 || got[0] != sibling+0x100 {
			t.Fatalf("CloseSession sent on peer sessions %#x, want only [%#x]", got, sibling+0x100)
		}

		// Outside a command: every session of the fabric is told.
		const lone = uint16(0x1103)
		if _, err := openAt(dev.sessions, datatype.SessionID(lone), false, resumeFabricIndex, datatype.NodeID(resumeDeviceNode), datatype.NodeID(resumeCtrlNode), datatype.SessionID(lone+0x100), nil, peerLossKeys(t)); err != nil {
			t.Fatal(err)
		}
		dev.br.bindSessionRoute(datatype.SessionID(lone), routeOf(peerAddr))
		dev.br.EmitFabricRemoved(context.Background(), resumeFabricIndex)
		if got := readCloseSessionTargets(t, peer); len(got) != 1 || got[0] != lone+0x100 {
			t.Fatalf("CloseSession outside a command on %#x, want [%#x]", got, lone+0x100)
		}
		if _, err := dev.sessions.Get(datatype.SessionID(lone)); !errors.Is(err, operational.ErrSessionNotFound) {
			t.Errorf("session outside a command: %v, want closed", err)
		}
	})
}

// TestFabricSessionClosesRunThroughTheRegistry: the fabric-wide closes
// are required methods of a [SessionRegistry], so a RemoveFabric and an
// UpdateNOC reach the registry on every bridge — the removed fabric
// through CloseFabric, the rotated one through CloseFabricExcept with
// the kept session — and fabric 0 (PASE) is never told.
func TestFabricSessionClosesRunThroughTheRegistry(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		reg := &fabricClosingRegistry{}
		b.AttachSessionRegistry(reg)
		b.CloseFabricSessionsExcept(1, 7)
		b.EmitFabricRemoved(context.Background(), 2)
		if got := reg.exceptCloses(); len(got) != 1 || got[0] != [2]uint16{1, 7} {
			t.Fatalf("CloseFabricExcept calls %v, want [[1 7]]", got)
		}
		if got := reg.closedFabrics(); len(got) != 1 || got[0] != 2 {
			t.Fatalf("CloseFabric calls %v, want [2]", got)
		}
		if got := reg.closedSessions(); len(got) != 0 {
			t.Fatalf("single sessions closed: %v, want none", got)
		}
		b.notifyFabricSessionsClosing(0, 0) // fabric 0 (PASE) is never told
	})
}

// TestCloseFabricSessionsAfterUpdate_ClosesTheInvokingSessionToo: after
// UpdateNOC the invoking session closes as well — after its response
// where the IM layer defers it, at once otherwise — without a
// CloseSession, while the fabric's other sessions are told (matter.js
// Fabric.ts:441-448 replaced → initiateForceClose, NodeSession.ts:450-453, at
// effbe2151).
func TestCloseFabricSessionsAfterUpdate_ClosesTheInvokingSessionToo(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		nw := newTestNet()
		dev := startResumeDevice(t, nw, newMemSubscriptionStore(), nil)
		peer := memPeer(t, nw)
		peerAddr := peer.UDPAddr()
		const (
			invoking = uint16(0x0E01)
			sibling  = uint16(0x0E02)
		)
		for _, sid := range []uint16{invoking, sibling} {
			if _, err := openAt(dev.sessions, datatype.SessionID(sid), false, resumeFabricIndex, datatype.NodeID(resumeDeviceNode), datatype.NodeID(resumeCtrlNode+uint64(sid)), datatype.SessionID(sid+0x100), nil, peerLossKeys(t)); err != nil {
				t.Fatal(err)
			}
			dev.br.bindSessionRoute(datatype.SessionID(sid), routeOf(peerAddr))
		}
		dev.br.CloseFabricSessionsAfterUpdate(mattercore.WithInvokeSessionID(context.Background(), datatype.SessionID(invoking)), resumeFabricIndex)
		if got := readCloseSessionTargets(t, peer); len(got) != 1 || got[0] != sibling+0x100 {
			t.Fatalf("CloseSession sent on peer sessions %#x, want only the sibling's [%#x]", got, sibling+0x100)
		}
		for _, sid := range []uint16{invoking, sibling} {
			if _, err := dev.sessions.Get(datatype.SessionID(sid)); !errors.Is(err, operational.ErrSessionNotFound) {
				t.Errorf("session %#x after UpdateNOC: %v, want closed", sid, err)
			}
		}
	})
}

// establishedReporter is a handshake handler that names the session it
// established.
type establishedReporter uint16

func (e establishedReporter) establishedSession() (datatype.SessionID, bool) {
	return datatype.SessionID(e), true
}

// TestSettleHandshake_BindsUDPSessionAtEstablishment: a session a UDP
// handshake established has its peer address from the handshake on, so a
// CloseSession can reach it before it carried an authenticated message
// (matter.js creates the session on the handshake's channel,
// CaseServer.ts:186-187, :324-325 at effbe2151).
func TestSettleHandshake_BindsUDPSessionAtEstablishment(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		nw := newTestNet()
		dev := startResumeDevice(t, nw, newMemSubscriptionStore(), nil)
		src := udpRoute{&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 47000}}
		ok := secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)
		dev.br.settleHandshake(src, onExchange(0x51), resultOf(mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: ok}, nil, establishedReporter(0x0D01)), nil)
		if got := dev.br.resolveSessionPeerAddr(0x0D01); got == nil || got.String() != src.String() {
			t.Fatalf("peer address of the established UDP session = %v, want %v", got, src)
		}
		// A failed or unfinished step binds nothing.
		dev.br.settleHandshake(src, onExchange(0x52), resultOf(mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2, Payload: []byte{1}}, nil, establishedReporter(0x0D02)), nil)
		if got := dev.br.resolveSessionPeerAddr(0x0D02); got != nil {
			t.Errorf("a Sigma2 bound session 0x0D02 to %v", got)
		}
	})
}
