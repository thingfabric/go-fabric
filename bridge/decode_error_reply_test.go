// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestUndecodableRequestIsAnsweredWithAStatusResponse pins that an IM
// request the bridge cannot decode is answered — a StatusResponse — rather
// than left for the controller to time out, as matter.js
// InteractionMessenger.handleRequest answers any error with
// StatusResponseError.of(error)?.code ?? FAILURE. TC-ACL-2.3 waited ten
// seconds for the answer to a write it had sent.
func TestUndecodableRequestIsAnsweredWithAStatusResponse(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 91
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		for i, op := range []uint8{im.OpcodeReadRequest, im.OpcodeWriteRequest, im.OpcodeInvokeRequest, im.OpcodeSubscribeRequest} {
			request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
				Opcode: op, ExchangeID: datatype.ExchangeID(0x2200 + uint16(i)), Initiator: true,
			}, []byte{0x16, 0x18}) // an array where the request struct belongs
			_ = b.dispatch(context.Background(), request, peerAddr)
			proto, payload, ok := readOneIMDatagram(t, peerConn, peerSess, 2*time.Second)
			if !ok || proto.Opcode != im.OpcodeStatusResponse {
				t.Fatalf("opcode %#x: no StatusResponse to an undecodable request (got %#x, %v)", op, proto.Opcode, ok)
			}
			if len(payload) == 0 {
				t.Fatalf("opcode %#x: empty StatusResponse", op)
			}
		}
	})
}

// TestUnsupportedOpcodeOpeningAnExchangeIsAnsweredInvalidAction: a
// StatusResponse, a response opcode or an unassigned opcode as the first
// message of an exchange is answered StatusResponse(InvalidAction). matter.js
// packages/protocol/src/interaction/InteractionMessenger.ts:429-433, :439-474
// at effbe2151; chip src/app/InteractionModelEngine.cpp:1121-1125, :1141-1144
// at 043d5633 (an empty ReportData at :1026).
func TestUnsupportedOpcodeOpeningAnExchangeIsAnsweredInvalidAction(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 94
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		ops := []uint8{
			im.OpcodeStatusResponse, im.OpcodeSubscribeResponse, im.OpcodeReportData,
			im.OpcodeWriteResponse, im.OpcodeInvokeResponse, 0x0B, 0xFF,
		}
		for i, op := range ops {
			payload := []byte{0x15, 0x18}
			if op == im.OpcodeStatusResponse {
				payload = []byte{0x15, 0x24, 0x00, 0x00, 0x18} // Status: Success
			}
			request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
				Opcode: op, ExchangeID: datatype.ExchangeID(0x2400 + uint16(i)), Initiator: true,
			}, payload)
			_ = b.dispatch(context.Background(), request, peerAddr)
			proto, body, ok := readOneIMDatagram(t, peerConn, peerSess, 2*time.Second)
			if !ok || proto.Opcode != im.OpcodeStatusResponse {
				t.Fatalf("opcode %#x: no StatusResponse (got %#x, %v)", op, proto.Opcode, ok)
			}
			if status := decodeStatusResponseCode(t, body); status != contract.StatusInvalidAction {
				t.Errorf("opcode %#x: status = %v, want InvalidAction", op, status)
			}
		}
	})
}

// TestInvokePathWithoutClusterOrCommandIsInvalidAction: a CommandPathIB
// without its cluster or its command answers
// StatusResponse(InvalidAction) — matter.js declares both mandatory
// (TlvField, packages/types/src/protocol/types/TlvCommandPath.ts:17-18
// at effbe2151) and connectedhomeip answers InvalidAction
// (src/app/CommandHandlerImpl.cpp:282, :343-344 at 043d5633). It was
// FAILURE before.
func TestInvokePathWithoutClusterOrCommandIsInvalidAction(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 95
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		for i, path := range [][]byte{
			{0x37, 0x00, 0x24, 0x00, 0x01, 0x24, 0x02, 0x01, 0x18}, // endpoint, command, no cluster
			{0x37, 0x00, 0x24, 0x00, 0x01, 0x24, 0x01, 0x06, 0x18}, // endpoint, cluster, no command
		} {
			// InvokeRequest {0: false, 1: false, 2: [{0: path, 1: {}}]}
			payload := []byte{0x15, 0x28, 0x00, 0x28, 0x01, 0x36, 0x02, 0x15}
			payload = append(payload, path...)
			payload = append(payload, 0x35, 0x01, 0x18, 0x18, 0x18, 0x18)
			request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
				Opcode: im.OpcodeInvokeRequest, ExchangeID: datatype.ExchangeID(0x2500 + uint16(i)), Initiator: true,
			}, payload)
			_ = b.dispatch(context.Background(), request, peerAddr)
			proto, body, ok := readOneIMDatagram(t, peerConn, peerSess, 2*time.Second)
			if !ok || proto.Opcode != im.OpcodeStatusResponse {
				t.Fatalf("path %d: no StatusResponse (got %#x, %v)", i, proto.Opcode, ok)
			}
			if status := decodeStatusResponseCode(t, body); status != contract.StatusInvalidAction {
				t.Errorf("path %d: status = %v, want InvalidAction", i, status)
			}
		}
	})
}
