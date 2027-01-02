// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake_test

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// captureSigma1 is the first datagram a node's CASE initiator sends to an
// address that answers nothing — a Sigma1 the controller never saw.
func captureSigma1(t *testing.T, r *responderRig) []byte {
	t.Helper()
	sink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = handshake.CASE(ctx, r.nodeMgr, route.FromUDPAddr(sink.LocalAddr().(*net.UDPAddr)), r.nodeFabric, controllerNodeID, handshake.CASEOptions{})
	}()
	defer func() { cancel(); <-done }()
	_ = sink.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := sink.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("no Sigma1 captured: %v", err)
	}
	return append([]byte(nil), buf[:n]...)
}

// replay sends sigma1 count times from conn to the controller, each under
// a fresh source node id and message counter, and returns the distinct
// Sigma2s that came back.
//
// At most replayWindow of them are unanswered at a time. Every repeat is
// acknowledged as its handler ends, and its session goes with it; a burst of
// as many as the controller holds sessions for
// (client/exchange/manager.go maxInboundUnsecuredSessions, 256) would have
// all of them open at once where the handlers are scheduled behind the
// reads, as on one processor, and the last would close the oldest session,
// whatever the responder does with the repeats.
func replay(ctx context.Context, conn *net.UDPConn, to *net.UDPAddr, sigma1 []byte, count, base uint64) (sigma2s map[datatype.MessageCounter]bool, err error) {
	hdr, hl, err := message.UnmarshalHeader(sigma1)
	if err != nil {
		return nil, err
	}
	const replayWindow = 32
	sigma2s = map[datatype.MessageCounter]bool{}
	waiting := map[datatype.MessageCounter][]byte{}
	buf := make([]byte, 2048)
	for next := uint64(0); next < count || len(waiting) > 0; {
		for ; next < count && len(waiting) < replayWindow; next++ {
			h := hdr
			h.SourceNodeID = base + next
			h.MessageCounter = datatype.MessageCounter(base + next) //nolint:gosec // a test counter
			d := append(headerBytes(h), sigma1[hl:]...)
			waiting[h.MessageCounter] = d
			if _, err := conn.WriteToUDP(d, to); err != nil {
				return nil, err
			}
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		n, _, err := conn.ReadFromUDP(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() == nil {
			// The socket lost a repeat or its acknowledgement: again.
			for _, d := range waiting {
				if _, err := conn.WriteToUDP(d, to); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err != nil {
			return nil, errors.Join(err, ctx.Err())
		}
		h, hl, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			return nil, err
		}
		proto, _, err := message.UnmarshalProtocolHeader(buf[hl:n])
		if err != nil {
			return nil, err
		}
		if proto.HasAck {
			delete(waiting, proto.AckCounter)
		}
		if mrp.SCOpcode(proto.Opcode) == mrp.SCOpcodeSigma2 {
			sigma2s[h.MessageCounter] = true
		}
	}
	return sigma2s, nil
}

// lateSigma2s adds to seen the distinct Sigma2 messages conn receives until
// none came for quiet.
func lateSigma2s(conn *net.UDPConn, seen map[datatype.MessageCounter]bool, quiet time.Duration) {
	buf := make([]byte, 2048)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(quiet))
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if op, _, ok := unsecuredMessage(buf[:n]); ok && op == mrp.SCOpcodeSigma2 {
			h, _, _ := message.UnmarshalHeader(buf[:n])
			seen[h.MessageCounter] = true
		}
	}
}

// TestCASEServerAnswersASigma1Once: the responder runs one handshake per
// Sigma1 — the initiator random a destination id was computed with — so
// one Sigma1 sent again under fresh source node ids is answered once, the
// repeats with nothing.
func TestCASEServerAnswersASigma1Once(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	sigma1 := captureSigma1(t, r)
	if op, _, ok := unsecuredMessage(sigma1); !ok || op != mrp.SCOpcodeSigma1 {
		t.Fatalf("captured opcode %#x, want Sigma1", op)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	const repeats = 300
	answers, err := replay(t.Context(), conn, r.serverAddr, sigma1, repeats, 0x1000)
	if err != nil {
		t.Fatal(err)
	}
	lateSigma2s(conn, answers, 2*time.Second)
	if len(answers) != 1 {
		t.Fatalf("one Sigma1 sent under %d source node ids was answered with %d Sigma2s; want 1", repeats, len(answers))
	}
}

// TestCASEServerCompletesAHandshakeWhileASigma1IsRepeated: a node's CASE
// to the controller completes while one Sigma1 is sent again under fresh
// source node ids between the node's Sigma2 and its Sigma3, as many as the
// controller holds sessions for — the repeats keep no session that could take
// the node's place in the table. The relay between node and controller holds
// the node's first Sigma3 until every repeat was answered.
func TestCASEServerCompletesAHandshakeWhileASigma1IsRepeated(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	captured := captureSigma1(t, r)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	relayed := make(chan error, 1) // what replay returned
	done := make(chan struct{})
	defer func() { _ = relay.Close(); <-done }()
	go func() {
		defer close(done)
		var node *net.UDPAddr
		repeated := false
		buf := make([]byte, 4096)
		for {
			n, from, err := relay.ReadFromUDP(buf)
			if err != nil {
				return
			}
			d := buf[:n]
			if from.Port == r.serverAddr.Port {
				if node != nil {
					_, _ = relay.WriteToUDP(d, node)
				}
				continue
			}
			node = from
			if op, _, ok := unsecuredMessage(d); ok && op == mrp.SCOpcodeSigma3 && !repeated {
				repeated = true
				_, err := replay(ctx, conn, r.serverAddr, captured, 256, 0x9000)
				relayed <- err
			}
			_, _ = relay.WriteToUDP(d, r.serverAddr)
		}
	}()
	_, _, err = handshake.CASE(ctx, r.nodeMgr, route.FromUDPAddr(relay.LocalAddr().(*net.UDPAddr)), r.nodeFabric, controllerNodeID, handshake.CASEOptions{})
	select {
	case rerr := <-relayed:
		if rerr != nil {
			t.Fatalf("the repeats were not all answered: %v", rerr)
		}
	default:
		t.Error("no Sigma3 reached the relay: nothing was repeated")
	}
	if err != nil {
		t.Fatalf("the node's CASE to the controller failed while a Sigma1 was repeated: %v", err)
	}
}

// TestCASEServerAnswersASigma1WhoseAnswerNeverLeft: a Sigma1 whose Sigma2
// the socket refused left nothing on the wire, so the node's retransmission
// of that Sigma1 — which arrives on a new unsecured session once the
// responder closed the one the handshake ran on — starts the handshake
// again, and the node's CASE completes. The socket refuses the standalone
// acknowledgements too: one of them ends the node's retransmission, and a
// responder that takes long over its Sigma2 sends one first.
func TestCASEServerAnswersASigma1WhoseAnswerNeverLeft(t *testing.T) {
	t.Parallel()
	for name, slow := range map[string]bool{"Sigma2 at once": false, "Sigma2 after the acknowledgement was due": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newResponderRig(t)
			refused, ackDue := refuseFirst(r.serverRec, mrp.SCOpcodeSigma2)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if slow {
				r.resolveAfter(ctx, ackDue)
			}
			if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
				t.Fatalf("the node's CASE after the controller's first Sigma2 was refused by its socket: %v; the controller sent %v, the node %v", err, r.serverRec.opcodesSent(), r.nodeRec.opcodesSent())
			}
			if !refused.Load() {
				t.Fatal("no Sigma2 was refused: the test did not run the path it names")
			}
		})
	}
}
