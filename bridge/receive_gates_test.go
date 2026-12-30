// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// gateExchange is the exchange the datagrams of the receive-gate tests name.
const gateExchange = datatype.ExchangeID(0x51)

// gateRig is a started bridge with a PASE session, an acknowledgement tracker
// whose window never ends in a test, and the peer's socket.
type gateRig struct {
	b    *Bridge
	peer *channel.Session
	acks *mrp.AckTracker
	conn *memnet.Conn
	src  udpRoute
}

func newGateRig(t *testing.T) *gateRig {
	t.Helper()
	b, nw := newStartedBridgeNet(t)
	r := &gateRig{b: b, peer: attachPASETestPeer(t, b), acks: mrp.NewAckTracker(time.Hour)}
	b.AttachAckTracker(r.acks)
	r.conn, r.src = openPeerSocket(t, nw)
	return r
}

// datagram seals payload behind proto on the PASE session.
func (r *gateRig) datagram(t *testing.T, proto message.ProtocolHeader, payload []byte) []byte {
	t.Helper()
	return sealTestDatagram(t, r.peer, headerBytes(proto), payload)
}

// receive hands the bridge a datagram from the peer's socket.
func (r *gateRig) receive(datagram []byte) error {
	return r.b.dispatch(context.Background(), datagram, r.src)
}

// owes reports whether the bridge owes the peer an acknowledgement on
// [gateExchange], which the peer opened or, with ours, the bridge.
func (r *gateRig) owes(ours bool) bool {
	return r.acks.Owes(mrp.ExchangeKey{SessionID: paseTestSessionID, ExchangeID: gateExchange, Initiator: ours})
}

// reply is a message the bridge sent the peer.
type reply struct {
	proto message.ProtocolHeader
	// status is the StatusResponse's, when it is one.
	status contract.Status
}

// replies are the messages waiting on the peer's socket.
func (r *gateRig) replies(t *testing.T) []reply {
	t.Helper()
	var out []reply
	for {
		if err := r.conn.SetReadDeadline(time.Now().Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1500)
		n, _, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			return out
		}
		hdr, hdrLen, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		plain, _, err := r.peer.Decrypt(&hdr, buf[hdrLen:n])
		if err != nil {
			t.Fatal(err)
		}
		proto, protoLen, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatal(err)
		}
		m := reply{proto: proto}
		if proto.ProtocolID == im.InteractionModelProtocolID && proto.Opcode == im.OpcodeStatusResponse {
			sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(plain[protoLen:]))
			if err != nil {
				t.Fatal(err)
			}
			m.status = sr.Status
		}
		out = append(out, m)
	}
}

// TestReceiveGatesInOrder pins, for each gate a datagram passes from the socket
// to a handler, what a message that stops there leaves: the error, whether an
// acknowledgement is owed, whether the session's route is the sender's, and the
// answer. A later gate's effect with an earlier gate's refusal would be a gate
// that moved.
func TestReceiveGatesInOrder(t *testing.T) {
	t.Parallel()
	imRequest := func(opcode uint8) message.ProtocolHeader {
		return message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: opcode, ExchangeID: gateExchange, Initiator: true, NeedsAck: true}
	}
	status := func(t *testing.T, s contract.Status) []byte {
		t.Helper()
		body, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: s})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	for _, c := range []struct {
		name string
		// datagram builds the message; nil for the sealed one of proto and body.
		datagram func(t *testing.T, r *gateRig) []byte
		proto    message.ProtocolHeader
		body     func(t *testing.T) []byte
		before   func(t *testing.T, r *gateRig)
		fails    bool
		err      error // when known by identity
		owed     bool
		bound    bool
		answers  []contract.Status
	}{
		{name: "a unicast frame with the privacy bit", fails: true, datagram: func(t *testing.T, r *gateRig) []byte {
			t.Helper()
			d := r.datagram(t, imRequest(im.OpcodeReadRequest), buildIMReadRequestPayload(t))
			d[3] |= 0x80
			return d
		}},
		{name: "a header cut short", fails: true, datagram: func(*testing.T, *gateRig) []byte { return []byte{0, 1} }},
		{name: "a session nobody knows", fails: true, err: ErrSessionMissing, datagram: func(t *testing.T, r *gateRig) []byte {
			t.Helper()
			d := r.datagram(t, imRequest(im.OpcodeReadRequest), buildIMReadRequestPayload(t))
			binary.LittleEndian.PutUint16(d[1:], 0x7777)
			return d
		}},
		{name: "a body that does not decrypt", fails: true, datagram: func(t *testing.T, r *gateRig) []byte {
			t.Helper()
			d := r.datagram(t, imRequest(im.OpcodeReadRequest), buildIMReadRequestPayload(t))
			d[len(d)-1] ^= 1
			return d
		}},
		{name: "nothing after the message header", bound: true, datagram: func(t *testing.T, r *gateRig) []byte {
			t.Helper()
			return sealTestDatagram(t, r.peer, nil, nil)
		}},
		{name: "a protocol header cut short", fails: true, bound: true, datagram: func(t *testing.T, r *gateRig) []byte {
			t.Helper()
			return sealTestDatagram(t, r.peer, []byte{0x05}, nil)
		}},
		{
			name: "without the acknowledgement the exchange waits for", proto: imRequest(im.OpcodeReadRequest), body: buildIMReadRequestPayload,
			before: func(t *testing.T, r *gateRig) {
				t.Helper()
				if err := r.b.outboundReliable.TrackOnExchange(900, paseTestSessionID, gateExchange, false, []byte{1}, r.src, r.b.clk().Now()); err != nil {
					t.Fatal(err)
				}
			},
			fails: true, err: errPreviousAckMissing, bound: true,
		},
		{
			name:  "a vendor's protocol",
			proto: message.ProtocolHeader{HasVendorID: true, VendorID: 0xFFF1, ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest, ExchangeID: gateExchange, Initiator: true, NeedsAck: true},
			body:  buildIMReadRequestPayload, fails: true, err: ErrUnknownProtocol, owed: true, bound: true,
		},
		{
			name:  "a protocol without a handler",
			proto: message.ProtocolHeader{ProtocolID: 0x0077, ExchangeID: gateExchange, Initiator: true, NeedsAck: true},
			fails: true, err: ErrUnknownProtocol, owed: true, bound: true,
		},
		{
			name: "a response opcode as a request", proto: imRequest(im.OpcodeReportData), bound: true,
			answers: []contract.Status{contract.StatusInvalidAction},
		},
		{
			name:  "a response opcode from the responder",
			proto: message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReportData, ExchangeID: gateExchange, NeedsAck: true},
			fails: true, err: ErrUnsupportedOpcode, owed: false, bound: true,
		},
		{
			name: "a StatusResponse nobody waits for, from the initiator", proto: imRequest(im.OpcodeStatusResponse),
			body:  func(t *testing.T) []byte { t.Helper(); return status(t, contract.StatusSuccess) },
			bound: true, answers: []contract.Status{contract.StatusInvalidAction},
		},
		{
			name: "a request that does not decode", proto: imRequest(im.OpcodeReadRequest),
			body: func(*testing.T) []byte { return []byte{0x15, 0x04} }, fails: true, err: im.ErrInvalidReadRequest, bound: true,
			answers: []contract.Status{contract.StatusFailure},
		},
		{
			name: "a write with the Timed flag and no window", proto: imRequest(im.OpcodeWriteRequest),
			body: func(t *testing.T) []byte {
				t.Helper()
				return writePayload(t, 0, func(r *im.WriteRequest) { r.TimedRequest = true })
			},
			bound: true, answers: []contract.Status{contract.StatusTimedRequestMismatch},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newGateRig(t)
				if c.before != nil {
					c.before(t, r)
				}
				var datagram []byte
				if c.datagram != nil {
					datagram = c.datagram(t, r)
				} else {
					var body []byte
					if c.body != nil {
						body = c.body(t)
					}
					datagram = r.datagram(t, c.proto, body)
				}
				err := r.receive(datagram)
				if (err != nil) != c.fails || c.err != nil && !errors.Is(err, c.err) {
					t.Errorf("error %v, want one: %v (%v)", err, c.fails, c.err)
				}
				if owed := r.owes(false); owed != c.owed {
					t.Errorf("acknowledgement owed %v, want %v", owed, c.owed)
				}
				if _, bound := r.b.routes.peerAddr(paseTestSessionID); bound != c.bound {
					t.Errorf("route bound %v, want %v", bound, c.bound)
				}
				got := r.replies(t)
				if len(got) != len(c.answers) {
					t.Fatalf("answered %+v, want %v", got, c.answers)
				}
				for i, m := range got {
					if m.status != c.answers[i] || m.proto.Opcode != im.OpcodeStatusResponse || !m.proto.HasAck {
						t.Errorf("answer %+v, want a StatusResponse %v that carries the acknowledgement", m, c.answers[i])
					}
				}
			})
		})
	}
}

// TestADuplicateConsumesNoPiggybackedAck: a duplicate is acknowledged and goes no
// further, so the acknowledgement it carries clears nothing; the same message the
// first time does.
func TestADuplicateConsumesNoPiggybackedAck(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newGateRig(t)
		d := r.datagram(t, message.ProtocolHeader{ProtocolID: 0x0077, ExchangeID: gateExchange, Initiator: true, NeedsAck: true, HasAck: true, AckCounter: 900}, nil)
		track := func() {
			r.b.outboundReliable.Track(900, paseTestSessionID, gateExchange, []byte{1}, r.src, r.b.clk().Now())
		}
		track()
		if err := r.receive(d); !errors.Is(err, ErrUnknownProtocol) || r.b.outboundReliable.Pending() != 0 {
			t.Fatalf("the message: %v, %d messages pending; want its acknowledgement taken", err, r.b.outboundReliable.Pending())
		}
		track()
		if err := r.receive(d); err != nil || r.b.outboundReliable.Pending() != 1 {
			t.Errorf("the duplicate: %v, %d messages pending; want none taken", err, r.b.outboundReliable.Pending())
		}
		if got := r.replies(t); len(got) == 0 || got[len(got)-1].proto.Opcode != uint8(mrp.StandaloneAckOpcode) || r.owes(false) {
			t.Errorf("sent %+v, still owed %v; want the acknowledgement at once", got, r.owes(false))
		}
	})
}

// TestAWriteWithoutTheFlagEndsItsTimedWindow: a mismatch consumes the window, so
// the timed write after it on the exchange finds none. matter.js refuses the
// mismatch without clearing its timer (hasTimedInteraction,
// packages/node/src/node/server/InteractionServer.ts:436-441 at 2fc8945be) and
// closes the exchange after the answer (sendStatus, then exchange.close,
// packages/protocol/src/interaction/InteractionMessenger.ts:472-477), so the
// window ends there with the exchange.
func TestAWriteWithoutTheFlagEndsItsTimedWindow(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newGateRig(t)
		send := func(opcode uint8, body []byte) contract.Status {
			t.Helper()
			if err := r.receive(r.datagram(t, message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: opcode, ExchangeID: gateExchange, Initiator: true}, body)); err != nil {
				t.Fatal(err)
			}
			got := r.replies(t)
			if len(got) != 1 || got[0].proto.Opcode != im.OpcodeStatusResponse {
				t.Fatalf("answered %+v, want one StatusResponse", got)
			}
			// The peer has the answer.
			r.b.outboundReliable.DropSession(paseTestSessionID)
			return got[0].status
		}
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(0), 5000)
		_ = enc.EndContainer()
		window, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		if got := send(im.OpcodeTimedRequest, window); got != contract.StatusSuccess {
			t.Fatalf("TimedRequest: %v", got)
		}
		timed := func(on bool) []byte { return writePayload(t, 0, func(r *im.WriteRequest) { r.TimedRequest = on }) }
		for _, on := range []bool{false, true} {
			if got := send(im.OpcodeWriteRequest, timed(on)); got != contract.StatusTimedRequestMismatch {
				t.Errorf("a write with the Timed flag %v: %v, want TIMED_REQUEST_MISMATCH", on, got)
			}
		}
	})
}

// TestSessionCloseLeavesNoExchangeState: what the exchanges of a session left in
// the bridge's tables goes with it, another session's stays.
func TestSessionCloseLeavesNoExchangeState(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	b.AttachAckTracker(mrp.NewAckTracker(time.Hour))
	at := b.clk().Now()
	state := func(sid datatype.SessionID) map[string]bool {
		key := mrp.ExchangeKey{SessionID: sid, ExchangeID: gateExchange}
		_, route := b.routes.peerAddr(sid)
		return map[string]bool{
			"reply route":   b.routing.holdsReplyRoute(key),
			"chunked write": b.routing.openWriteTxs(sid) > 0,
			"timed window":  b.timedWindowRunning(sid, gateExchange),
			"chunk wait":    b.routing.holdsStatusWait(key),
			"route":         route,
		}
	}
	for _, sid := range []datatype.SessionID{7, 8} {
		b.owedInboundAck(inbound{src: loopbackSrc(), hdr: &message.Header{SessionID: sid, MessageCounter: 7}, proto: message.ProtocolHeader{ExchangeID: gateExchange, Initiator: true, NeedsAck: true}})
		b.routing.writeTransaction(mrp.ExchangeKey{SessionID: sid, ExchangeID: gateExchange}, true, time.Second)
		b.routing.timedDeadlines.Store(mrp.ExchangeKey{SessionID: sid, ExchangeID: gateExchange}, at.Add(time.Hour))
		b.armStatusResponseWait(mrp.ExchangeKey{SessionID: sid, ExchangeID: gateExchange})
		b.bindSessionRoute(sid, loopbackSrc())
	}
	b.SessionClosed(7)
	for what, held := range state(7) {
		if held {
			t.Errorf("the closed session still has its %s", what)
		}
	}
	for what, held := range state(8) {
		if !held {
			t.Errorf("the other session lost its %s", what)
		}
	}
}
