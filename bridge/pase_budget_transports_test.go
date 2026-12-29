// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// failingPaseHandler refuses every PASE message, as a wrong passcode or a
// malformed request does, and counts the calls.
type failingPaseHandler struct{ calls *atomic.Int32 }

func (h failingPaseHandler) fail() (mrp.HandshakeReply, error) {
	h.calls.Add(1)
	return mrp.HandshakeReply{}, errors.New("refused by the test")
}

func (h failingPaseHandler) ProcessPBKDFParamRequest([]byte) (mrp.HandshakeReply, error) {
	return h.fail()
}

func (h failingPaseHandler) ProcessPake1([]byte) (mrp.HandshakeReply, error) {
	return h.fail()
}

func (h failingPaseHandler) ProcessPake3([]byte) (mrp.HandshakeReply, error) {
	return h.fail()
}

// pbkdfParamRequest is an unsecured PBKDFParamRequest from source node src
// on exchange xid; its body does not matter to a handler that refuses it.
func pbkdfParamRequest(src uint64, xid datatype.ExchangeID) []byte {
	hdr := message.Header{MessageCounter: datatype.MessageCounter(xid), HasSourceNodeID: true, SourceNodeID: src}
	proto := message.ProtocolHeader{Initiator: true, Opcode: uint8(mrp.SCOpcodePBKDFParamRequest), ExchangeID: xid, ProtocolID: mrp.SecureChannelProtocolID}
	return append(headerBytes(hdr), headerBytes(proto)...)
}

// unsecuredOpcode is the secure-channel opcode of an unsecured reply.
func unsecuredOpcode(t *testing.T, msg []byte) message.ProtocolHeader {
	t.Helper()
	hdr, n, err := message.UnmarshalHeader(msg)
	if err != nil {
		t.Fatal(err)
	}
	if hdr.SessionID != 0 {
		t.Fatalf("reply on session %d, want an unsecured one", hdr.SessionID)
	}
	proto, _, err := message.UnmarshalProtocolHeader(msg[n:])
	if err != nil {
		t.Fatal(err)
	}
	return proto
}

// TestPASEFailuresShareOneBudgetAcrossTransports: a PASE failure counts
// against the one budget of [paseMaxErrors] whichever transport carried it
// — UDP, TCP or BLE all enter Bridge.receive — and the lockout a failure on
// one transport engages refuses PASE on the others (matter.js counts every
// failed pairing of its one PaseServer against the open window,
// PaseServer.ts:102-120 and DeviceCommissioner.ts:181-199, :251 at
// 2fc8945be, whatever channel the exchange came over; docs/security.md
// states the shared budget).
func TestPASEFailuresShareOneBudgetAcrossTransports(t *testing.T) {
	p := &bletest.Peripheral{Address: "C0:FF:EE:00:00:22", Discriminator: 3840, VendorID: 0xFFF1, ProductID: 0x8001}
	h := newConnHarness(t, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", TCP: TCPConfig{Incoming: true}, GATT: p.Radio()})
	b := h.bridge
	if err := b.StartBLE(context.Background(), bleWindow); err != nil {
		t.Fatalf("StartBLE: %v", err)
	}
	pollWall(t, "the GATT service served", func() bool { s, _ := p.Radio().Serving(); return s })
	var calls atomic.Int32
	b.attachSharedPaseHandler(failingPaseHandler{calls: &calls})

	// Each failure is answered with a StatusReport on the transport it
	// came over, and moves the one counter.
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udp.Close() })
	bridgeAddr := bridgeUDPAddr(t, b)
	if _, err := udp.WriteToUDP(pbkdfParamRequest(0xA001, 0x101), bridgeAddr); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	n := readFromPeer(t, udp, bridgeAddr, buf, "no reply over UDP")
	if proto := unsecuredOpcode(t, buf[:n]); mrp.SCOpcode(proto.Opcode) != mrp.SCOpcodeStatusReport || proto.ExchangeID != 0x101 {
		t.Fatalf("UDP reply opcode 0x%02X on exchange 0x%X, want the StatusReport of 0x101", proto.Opcode, proto.ExchangeID)
	}
	// The StatusReport goes out before the failure is counted and the
	// single-active-PASE claim released, so both are
	// awaited: a PBKDFParamRequest that arrives while the failed
	// handshake still holds the claim is dropped pase_busy, and a BLE or
	// TCP central does not retransmit it (#654).
	paseFailureSettled(t, b, 1, "after UDP")

	tcpConn, tcpReplies := h.dial()
	if err := tcpConn.Send(pbkdfParamRequest(0xA002, 0x102)); err != nil {
		t.Fatal(err)
	}
	if proto := unsecuredOpcode(t, recvWall(t, tcpReplies, "no reply over TCP")); mrp.SCOpcode(proto.Opcode) != mrp.SCOpcodeStatusReport || proto.ExchangeID != 0x102 {
		t.Fatalf("TCP reply opcode 0x%02X on exchange 0x%X, want the StatusReport of 0x102", proto.Opcode, proto.ExchangeID)
	}
	paseFailureSettled(t, b, 2, "after TCP")

	central := dialRadio(t, p)
	if err := central.s.Send(pbkdfParamRequest(0xA003, 0x103)); err != nil {
		t.Fatal(err)
	}
	if proto := unsecuredOpcode(t, recvWall(t, central.replies, "no reply over BLE")); mrp.SCOpcode(proto.Opcode) != mrp.SCOpcodeStatusReport || proto.ExchangeID != 0x103 {
		t.Fatalf("BLE reply opcode 0x%02X on exchange 0x%X, want the StatusReport of 0x103", proto.Opcode, proto.ExchangeID)
	}
	paseFailureSettled(t, b, 3, "after BLE")

	// The last failure of the budget arrives over UDP and engages the
	// lockout, which starts the counter over (attemptCounter.fail).
	for b.gate.attempts() < paseMaxErrors-1 {
		b.recordFailedAttempt(context.Background(), attemptPASEPairing)
	}
	if _, err := udp.WriteToUDP(pbkdfParamRequest(0xA001, 0x104), bridgeAddr); err != nil {
		t.Fatal(err)
	}
	readFromPeer(t, udp, bridgeAddr, buf, "no reply over UDP")
	pollWall(t, "the lockout", b.paseLockedOut)

	// TCP and BLE refuse PASE now: the PBKDFParamRequest reaches no
	// handler and gets no reply. A connection hands its messages to the
	// bridge in order, so the reply to the invoke sent after it is the
	// first reply, and by then the request was dispatched.
	before := calls.Load()
	for _, leg := range []struct {
		name    string
		send    func([]byte) error
		replies <-chan []byte
		xid     datatype.ExchangeID
	}{
		{"TCP", tcpConn.Send, tcpReplies, 0x105},
		{"BLE", central.s.Send, central.replies, 0x106},
	} {
		if err := leg.send(pbkdfParamRequest(0xA002, leg.xid)); err != nil {
			t.Fatal(err)
		}
		if err := leg.send(h.sealedInvoke(leg.xid + 0x100)); err != nil {
			t.Fatal(err)
		}
		reply := recvWall(t, leg.replies, "no reply over "+leg.name)
		if hdr, _, err := message.UnmarshalHeader(reply); err == nil && hdr.SessionID == 0 {
			t.Fatalf("%s: the PBKDFParamRequest was answered under the lockout (opcode 0x%02X)", leg.name, unsecuredOpcode(t, reply).Opcode)
		}
		if proto := h.open(reply); proto.Opcode != im.OpcodeInvokeResponse || proto.ExchangeID != leg.xid+0x100 {
			t.Fatalf("%s: first reply opcode 0x%02X on exchange 0x%X, want the InvokeResponse of 0x%X", leg.name, proto.Opcode, proto.ExchangeID, leg.xid+0x100)
		}
		if got := calls.Load(); got != before {
			t.Fatalf("%s: the PASE handler ran %d times under the lockout", leg.name, got-before)
		}
		if got := b.gate.attempts(); got != 0 {
			t.Fatalf("%s: failures = %d under the lockout, want 0", leg.name, got)
		}
	}
}

// paseFailureSettled waits until the bridge counted n failed PASE
// attempts and the failed handshake released the single-active-PASE
// claim — both follow the StatusReport the test saw.
func paseFailureSettled(t *testing.T, b *Bridge, n int32, after string) {
	t.Helper()
	pollWall(t, fmt.Sprintf("failure %d counted and its claim released %s", n, after), func() bool {
		b.mu.Lock()
		free := !b.sc.paseClaimHeld()
		b.mu.Unlock()
		return free && b.gate.attempts() == n
	})
}
