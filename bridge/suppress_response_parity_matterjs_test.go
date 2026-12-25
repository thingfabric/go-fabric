// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// SuppressResponse also suppresses error statuses — matter.js
// packages/protocol/src/interaction/InteractionMessenger.ts
// InteractionServerMessenger (:320-356 at effbe2151): #decodeRequest records a
// Write or Invoke request's SuppressResponse, falling back to
// suppressResponseOf(payload) when the full decode fails, and the sendStatus
// override sends nothing while it is set. Each case below fails the request
// before dispatch; with SuppressResponse the bridge sends nothing, without
// it the error StatusResponse goes out.

func encodeInvokeWith(t *testing.T, suppress, timed bool, paths ...im.CommandPath) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(0), suppress)
	enc.PutBool(tlv.ContextTag(1), timed)
	enc.StartArray(tlv.ContextTag(2))
	for _, p := range paths {
		enc.StartStruct(tlv.AnonymousTag())
		p.MarshalTLV(enc, tlv.ContextTag(0))
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// dispatchReply dispatches one Interaction Model datagram and returns the
// bridge's reply, nil when it sent none within the wait.
func dispatchReply(t *testing.T, b *Bridge, nw *memnet.Network, opcode uint8, payload []byte, counter datatype.MessageCounter) []byte {
	t.Helper()
	peer := memPeer(t, nw)
	buf := secureTestDatagram(t, b, buildProtocolHeader(im.InteractionModelProtocolID, opcode), payload)
	_ = b.dispatch(context.Background(), buf, routeOf(peer.LocalAddr().(*net.UDPAddr)))
	_ = peer.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	rbuf := make([]byte, 1500)
	n, _, err := peer.ReadFromUDP(rbuf)
	if err != nil {
		return nil
	}
	return openTestReplyFor(t, b, rbuf[:n])
}

func TestParityMatterJS_SuppressResponseSuppressesErrorStatuses(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		path := im.ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 0x02}
		malformedInvoke := func(suppress bool) []byte {
			// SuppressResponse readable, InvokeRequests not an array.
			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutBool(tlv.ContextTag(0), suppress)
			enc.PutUint(tlv.ContextTag(2), 7)
			_ = enc.EndContainer()
			body, _ := enc.Bytes()
			return body
		}
		cases := []struct {
			name    string
			opcode  uint8
			payload func(suppress bool) []byte
			status  contract.Status
		}{
			{
				// Timed flag without a preceding TimedRequest:
				// TIMED_REQUEST_MISMATCH (InteractionServer.ts handleInvokeRequest).
				name: "timed mismatch", opcode: im.OpcodeInvokeRequest,
				payload: func(s bool) []byte { return encodeInvokeWith(t, s, true, path) },
				status:  contract.StatusTimedRequestMismatch,
			},
			{
				// A wildcard-endpoint path in a batch: InvalidAction
				// (process, CommandInvokeResponse.ts:78-84 at effbe2151).
				name: "batch reject", opcode: im.OpcodeInvokeRequest,
				payload: func(s bool) []byte {
					return encodeInvokeWith(t, s, false, path, im.WildcardCommandPath{Cluster: 0x0006, Command: 0x02})
				},
				status: contract.StatusInvalidAction,
			},
			{
				// SuppressResponseTest.ts:384-397 answers the unexpected error
				// of an unsuppressed request with FAILURE; its Go form is the
				// request the bridge cannot decode.
				name: "undecodable invoke", opcode: im.OpcodeInvokeRequest,
				payload: malformedInvoke,
				status:  contract.StatusFailure,
			},
			{
				// SuppressResponseTest.ts:230-240: one path more than
				// MaxPathsPerInvoke is InvalidAction.
				name: "too many paths", opcode: im.OpcodeInvokeRequest,
				payload: func(s bool) []byte {
					paths := make([]im.CommandPath, im.DefaultMaxPathsPerInvoke+1)
					for i := range paths {
						paths[i] = im.ConcreteCommandPath{Endpoint: datatype.EndpointNumber(i), Cluster: 0x0006, Command: 0x01}
					}
					return encodeInvokeWith(t, s, false, paths...)
				},
				status: contract.StatusInvalidAction,
			},
			{
				// SuppressResponseTest.ts:278-282: SuppressResponse and nothing
				// else (ONLY_SUPPRESS_RESPONSE, :55-57).
				name: "invoke of SuppressResponse alone", opcode: im.OpcodeInvokeRequest,
				payload: onlySuppressResponse,
				status:  suppressedOnly,
			},
			{
				// SuppressResponseTest.ts:284-288, the same for a write.
				name: "write of SuppressResponse alone", opcode: im.OpcodeWriteRequest,
				payload: onlySuppressResponse,
				status:  suppressedOnly,
			},
		}
		counter := uint32(100)
		for _, c := range cases {
			counter++
			if c.status == suppressedOnly {
				counter++
				if reply := dispatchReply(t, b, nw, c.opcode, c.payload(true), datatype.MessageCounter(counter)); reply != nil {
					t.Errorf("%s with SuppressResponse: the bridge sent a %d-byte reply, want none", c.name, len(reply))
				}
				continue
			}
			reply := dispatchReply(t, b, nw, c.opcode, c.payload(false), datatype.MessageCounter(counter))
			if reply == nil {
				t.Errorf("%s without SuppressResponse: no StatusResponse", c.name)
			} else if got := decodeWriteChunkedStatusResponse(t, reply); got != c.status && c.status != anyStatus {
				t.Errorf("%s without SuppressResponse: status %v, want %v", c.name, got, c.status)
			}
			counter++
			if reply := dispatchReply(t, b, nw, c.opcode, c.payload(true), datatype.MessageCounter(counter)); reply != nil {
				t.Errorf("%s with SuppressResponse: the bridge sent a %d-byte reply, want none", c.name, len(reply))
			}
		}
	})
}

// anyStatus marks a case whose unsuppressed answer is a StatusResponse of
// whatever status the decoder's refusal carries; suppressedOnly a case
// matter.js states only with SuppressResponse set.
const (
	anyStatus      contract.Status = 0xFF
	suppressedOnly contract.Status = 0xFE
)

// onlySuppressResponse is a request of the SuppressResponse field alone —
// ONLY_SUPPRESS_RESPONSE of SuppressResponseTest.ts:55-57 when suppress.
func onlySuppressResponse(suppress bool) []byte {
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(0), suppress)
	_ = enc.EndContainer()
	body, _ := enc.Bytes()
	return body
}

// unreadableSuppressResponse is UNREADABLE_SUPPRESS_RESPONSE
// (SuppressResponseTest.ts:59-61): tag 0 an unsigned integer.
func unreadableSuppressResponse() []byte {
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(0), 1)
	_ = enc.EndContainer()
	body, _ := enc.Bytes()
	return body
}

// TestSuppressResponseErrorPathsParityMatterJS ports further cases of
// matter.js packages/node/test/endpoint/server/SuppressResponseTest.ts at
// effbe2151: an expired timed window, a chunked write, a write without
// SuppressResponse, and the requests whose SuppressResponse cannot be read;
// each subtest names its case. Among the cases not ported are those on the
// status log line: "logs a suppressed status with the suppressed mark",
// "logs a sent status with the outbound mark" and "logs a suppressed
// failure of an unexpected error" (SuppressResponseTest.ts:345-382), and
// the absent log line of SuppressResponseTest.ts:384-397.
func TestSuppressResponseErrorPathsParityMatterJS(t *testing.T) {
	t.Parallel()
	nodeLabel := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x0028, Attribute: 5, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	onOff := im.ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 0x01}

	// SuppressResponseTest.ts:220-228: the TimedRequest window expired
	// before the suppressed invoke — TIMEOUT, not sent. The window is
	// seeded expired on the test session's exchange (buildProtocolHeader
	// uses exchange 1), as the gate tests do.
	t.Run("sends nothing for a suppressed invoke after the timed window expired", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, nw := newStartedBridgeNet(t)
			b.routing.timedDeadlines.Store(mrp.ExchangeKey{SessionID: paseTestSessionID, ExchangeID: 1}, time.Now().Add(-time.Millisecond))
			if reply := dispatchReply(t, b, nw, im.OpcodeInvokeRequest, encodeInvokeWith(t, true, true, onOff), 1); reply != nil {
				t.Fatalf("the bridge sent a %d-byte reply, want none", len(reply))
			}
			if _, ok := b.routing.timedDeadlines.Load(mrp.ExchangeKey{SessionID: paseTestSessionID, ExchangeID: 1}); ok {
				t.Fatal("the expired window was not consumed")
			}
		})
	})

	// SuppressResponseTest.ts:251-260: MoreChunkedMessages with
	// SuppressResponse is InvalidAction, not sent.
	t.Run("sends nothing for a suppressed write rejected with InvalidAction", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, nw := newStartedBridgeNet(t)
			if reply := dispatchReply(t, b, nw, im.OpcodeWriteRequest, encodeWriteChunkedTestRequest(t, true, false, true, nodeLabel), 1); reply != nil {
				t.Fatalf("the bridge sent a %d-byte reply, want none", len(reply))
			}
		})
	})

	// SuppressResponseTest.ts:329-335: a write whose SuppressResponse is
	// absent is answered — TimedRequestMismatch for its timed flag.
	t.Run("answers a write without SuppressResponse", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, nw := newStartedBridgeNet(t)
			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutBool(tlv.ContextTag(1), true) // TimedRequest, SuppressResponse absent
			enc.StartArray(tlv.ContextTag(2))
			enc.StartStruct(tlv.AnonymousTag())
			nodeLabel.MarshalTLV(enc, tlv.ContextTag(1))
			enc.PutUTF8(tlv.ContextTag(2), "written")
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			body, _ := enc.Bytes()
			reply := dispatchReply(t, b, nw, im.OpcodeWriteRequest, body, 1)
			if reply == nil {
				t.Fatal("no StatusResponse")
			}
			if got := decodeWriteChunkedStatusResponse(t, reply); got != contract.StatusTimedRequestMismatch {
				t.Fatalf("status %v, want TIMED_REQUEST_MISMATCH", got)
			}
		})
	})

	// SuppressResponseTest.ts:337-343 and :399-403: a SuppressResponse that
	// cannot be read does not suppress — the request is answered with a
	// StatusResponse.
	for _, c := range []struct {
		name   string
		opcode uint8
	}{
		{"answers an invoke whose SuppressResponse cannot be read", im.OpcodeInvokeRequest},
		{"answers a write whose SuppressResponse cannot be read", im.OpcodeWriteRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeNet(t)
				reply := dispatchReply(t, b, nw, c.opcode, unreadableSuppressResponse(), 1)
				if reply == nil {
					t.Fatal("no reply")
				}
				decodeWriteChunkedStatusResponse(t, reply) // fails unless a StatusResponse
			})
		})
	}
}

// TestSuppressedRequestAcknowledgedParity: a reliable Write or Invoke that
// ends without a reply because of its SuppressResponse is acknowledged when
// it ends — one standalone acknowledgement and no other message. matter.js
// suppresses only the status (packages/protocol/src/interaction/InteractionMessenger.ts:331-336
// at effbe2151) and closes the exchange after the handler (:476), and the
// close sends the standalone acknowledgement of the message it still owes
// one for (packages/protocol/src/protocol/MessageExchange.ts:1172-1178). The
// tracker's grace outlasts the test, so the acknowledgement the pump sends
// is due when the request ends, not when the grace runs out.
func TestSuppressedRequestAcknowledgedParity(t *testing.T) {
	t.Parallel()
	onOff := im.ConcreteCommandPath{Endpoint: 0, Cluster: 0x0006, Command: 0x01}
	write := func(more, suppress bool, path im.ConcreteAttributePath) []byte {
		return writeRequestBytes(t, im.WriteRequest{MoreChunkedMessages: more, SuppressResponse: suppress, Writes: []im.AttributeWrite{
			{Path: path, Value: im.AttributeValue{Value: uint16(5)}},
		}})
	}
	flagged := onTimePath()
	flagged.WildcardPathFlags = 1
	for _, c := range []struct {
		name string
		// first is a message answered before the suppressed one on the
		// same exchange, whose reply carries its acknowledgement.
		first      []byte
		firstReply uint8
		opcode     uint8
		payload    []byte
		undecoded  bool // dispatch returns the decode error
	}{
		{name: "write applied", opcode: im.OpcodeWriteRequest, payload: write(false, true, onTimePath())},
		{name: "write ended at an element", opcode: im.OpcodeWriteRequest, payload: write(false, true, flagged)},
		{name: "write refused before dispatch", opcode: im.OpcodeWriteRequest, payload: write(true, true, onTimePath())},
		{name: "write undecodable", opcode: im.OpcodeWriteRequest, payload: onlySuppressResponse(true), undecoded: true},
		{name: "continuation chunk", first: write(true, false, onTimePath()), firstReply: im.OpcodeWriteResponse, opcode: im.OpcodeWriteRequest, payload: write(false, true, onTimePath())},
		{name: "invoke answered by statuses only", opcode: im.OpcodeInvokeRequest, payload: encodeInvokeWith(t, true, false, onOff)},
		{name: "invoke refused before dispatch", opcode: im.OpcodeInvokeRequest, payload: encodeInvokeWith(t, true, true, onOff)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, _, nw := onTimeBridge(t)
				b.AttachAckTracker(mrp.NewAckTracker(time.Hour)) // attached after Start: no pump
				p := newIMPeer(t, b, nw)
				const x = 0x4301
				var want []uint8
				if c.first != nil {
					if err := p.sendReliable(x, c.opcode, true, c.first); err != nil {
						t.Fatalf("dispatch: %v", err)
					}
					want = append(want, c.firstReply)
				}
				// The suppressed message acknowledges the first one's reply,
				// as a peer does (MessageExchange.ts:534-538 at effbe2151).
				proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: c.opcode, ExchangeID: x, Initiator: true, NeedsAck: true}
				if counter, ok := pendingCounterOfExchange(b, paseTestSessionID, x); ok {
					proto.HasAck, proto.AckCounter = true, datatype.MessageCounter(counter)
				}
				if err := b.dispatch(context.Background(), secureTestDatagram(t, b, headerBytes(proto), c.payload), routeOf(p.conn.LocalAddr())); (err != nil) != c.undecoded {
					t.Fatalf("dispatch: %v", err)
				}
				b.runAckPumpOnce(b.clk().Now())
				acks, others := p.received(300 * time.Millisecond)
				if acks != 1 || !slices.Equal(others, want) {
					t.Errorf("the bridge sent %d standalone acks and the messages %v, want one standalone ack and %v", acks, others, want)
				}
			})
		})
	}
}
