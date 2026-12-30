// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fabrictest

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestR2P6Sec3320Replay: a Sigma1 replayed after its resume was accepted
// never resumes again. Node a resumes with node b after a restart; the
// genuine resuming Sigma1 is held back from b and sent to it from another
// address instead, then sent again on another exchange with another
// initiator session id (a field the resume MIC does not cover). The first is
// answered with Sigma2_Resume. A copy sent while b holds that handshake's
// record is acknowledged and not answered: it has the same initiator random.
// A copy sent after the initiator's Success ended the record is answered with
// Sigma2, the full path.
func TestR2P6Sec3320Replay(t *testing.T) {
	rig := newResumeReplayRig(t)
	rig.send(rig.copyOn(0x7001, 1000, 0, 0))
	rig.await(0x7001, mrp.SCOpcodeSigma2Resume)
	rig.send(rig.copyOn(0x7002, 1001, 0x5002, 0))
	rig.acknowledged(0x7002)
	rig.succeed(0x7001, 1002, 0)
	rig.fullPath(0x7200, 1003, 0)
	rig.unanswered(0x7002)
}

// TestR2P6Sec3320Concurrent: copies of one resuming Sigma1 sent at
// once, each on its own exchange with its own initiator session id and
// source node id (fields the resume MIC does not cover), resume exactly
// once; every other copy is acknowledged and not answered, and a copy sent
// after the resumed handshake ended takes the full path.
func TestR2P6Sec3320Concurrent(t *testing.T) {
	rig := newResumeReplayRig(t)
	const copies = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range uint16(copies) {
		c := rig.copyOn(datatype.ExchangeID(0x7100+i), datatype.MessageCounter(2000+uint32(i)), datatype.SessionID(0x5100+i), uint64(i)+1)
		wg.Go(func() {
			<-start
			rig.send(c)
		})
	}
	close(start)
	wg.Wait()
	resumed := -1
	if err := rig.site.Eventually(context.Background(), "a resumption and an acknowledgement of every other copy", func() bool {
		heard := 0
		for i := range uint16(copies) {
			ops := rig.opcodes(datatype.ExchangeID(0x7100 + i))
			if len(ops) > 0 {
				heard++
			}
			if slices.Contains(ops, mrp.SCOpcodeSigma2Resume) {
				resumed = int(i)
			}
		}
		return resumed >= 0 && heard == copies
	}); err != nil {
		t.Fatal(err)
	}
	rig.succeed(datatype.ExchangeID(0x7100+resumed), 3000, uint64(resumed)+1)
	rig.fullPath(0x7200, 3001, copies+1)
	for i := range copies {
		if i != resumed {
			rig.unanswered(datatype.ExchangeID(0x7100 + i))
		}
	}
}

// resumeReplayRig holds node b's genuine resuming Sigma1 from node a and
// the opcodes b answered, per exchange, to copies of it sent from another
// address.
type resumeReplayRig struct {
	t       *testing.T
	site    *Site
	b       *Device
	other   *net.UDPAddr
	genuine []byte
	hdr     message.Header
	n       int
	mu      *sync.Mutex
	answers map[uint16][]mrp.SCOpcode
	// resumes holds the message counter of the Sigma2_Resume b sent, per
	// exchange.
	resumes map[uint16]datatype.MessageCounter
}

func newResumeReplayRig(t *testing.T) *resumeReplayRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	site := NewSite(t, Options{Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler)})
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("b:1"), Name: "b"})
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(PairOptions{Device: Topology{Bridged: []node.Endpoint{light}}})
	b := pair.Device
	a := site.AddDevice(Topology{Configure: func(cfg *node.Config) { cfg.Client = &node.ClientConfig{} }})
	if _, err := pair.Controller.Commission(ctx, a, CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	af, err := a.Node().FabricInfos(ctx)
	if err != nil || len(af) != 1 {
		t.Fatalf("a's fabrics %v, %v", af, err)
	}
	bf, err := b.Node().FabricInfos(ctx)
	if err != nil || len(bf) != 1 {
		t.Fatalf("b's fabrics %v, %v", bf, err)
	}
	addr := exchange.PeerAddress{FabricIndex: af[0].FabricIndex, NodeID: bf[0].NodeID}
	connect := func(ctx context.Context) error {
		return site.Run(ctx, func(ctx context.Context) error {
			pr, err := a.Node().Peers().For(addr)
			if err != nil {
				return err
			}
			_, err = pr.Connect(ctx, peer.ConnectOptions{})
			return err
		})
	}
	if err := connect(ctx); err != nil {
		t.Fatal(err)
	}
	// b saves its record after the establishment, a before its connect
	// returns: the resume below needs b's (matter.js CaseServer.ts:341,
	// :366-367 and CaseClient.ts:336-384 at 2fc8945be; #578).
	mine, err := a.Node().Store().GetResumptionByPeer(ctx, af[0].FabricIndex, bf[0].NodeID)
	if err != nil {
		t.Fatalf("a's resumption record of b: %v", err)
	}
	if err := site.Eventually(ctx, "b's resumption record of a", func() bool {
		theirs, err := b.Node().Store().GetResumptionByPeer(ctx, bf[0].FabricIndex, af[0].NodeID)
		return err == nil && bytes.Equal(theirs.ResumptionID, mine.ResumptionID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := site.Run(ctx, a.Restart); err != nil {
		t.Fatal(err)
	}

	other := &net.UDPAddr{IP: net.ParseIP("fe80::77"), Port: 5540}
	var (
		mu       sync.Mutex
		captured []byte
		answers  = map[uint16][]mrp.SCOpcode{} // exchange id → opcodes b sent to other
		resumes  = map[uint16]datatype.MessageCounter{}
	)
	bAddr := b.Addr().String()
	site.Net().Filter(func(d Datagram) bool {
		h, n, err := message.UnmarshalHeader(d.Payload)
		if err != nil || h.SessionID != 0 || len(d.Payload) < n+4 {
			return true
		}
		op := mrp.SCOpcode(d.Payload[n+1])
		mu.Lock()
		defer mu.Unlock()
		if d.To.String() == bAddr && op == mrp.SCOpcodeSigma1 && d.From.String() != other.String() {
			if captured == nil {
				captured = append([]byte(nil), d.Payload...)
			}
			return false
		}
		if d.To.String() == other.String() {
			x := binary.LittleEndian.Uint16(d.Payload[n+2 : n+4])
			answers[x] = append(answers[x], op)
			if op == mrp.SCOpcodeSigma2Resume {
				resumes[x] = h.MessageCounter
			}
			return false
		}
		return true
	})
	held, stop := context.WithTimeout(ctx, 2*time.Second)
	_ = connect(held)
	stop()
	mu.Lock()
	genuine := captured
	mu.Unlock()
	if genuine == nil {
		t.Fatal("no resuming Sigma1 was sent")
	}
	hdr, n, err := message.UnmarshalHeader(genuine)
	if err != nil {
		t.Fatal(err)
	}
	return &resumeReplayRig{t: t, site: site, b: b, other: other, genuine: genuine, hdr: hdr, n: n, mu: &mu, answers: answers, resumes: resumes}
}

// copyOn is the genuine Sigma1 on exchange with a later counter, and —
// when not zero — another initiator session id and another source node id.
func (r *resumeReplayRig) copyOn(xid datatype.ExchangeID, counter datatype.MessageCounter, sessionID datatype.SessionID, sourceDelta uint64) []byte {
	t, n := r.t, r.n
	t.Helper()
	{
		c := append([]byte(nil), r.genuine...)
		binary.LittleEndian.PutUint32(c[4:8], uint32(r.hdr.MessageCounter+counter))
		binary.LittleEndian.PutUint16(c[n+2:n+4], uint16(xid))
		if sourceDelta != 0 && r.hdr.HasSourceNodeID {
			binary.LittleEndian.PutUint64(c[8:16], r.hdr.SourceNodeID+sourceDelta)
		}
		if sessionID != 0 {
			// Decoded and encoded again, not patched in place: TLV encodes
			// the genuine id at its minimal width, one byte below 256, and
			// a byte scan for its tag also matches inside the randoms.
			sigma1, err := sigma.UnmarshalSigma1(c[n+6:])
			if err != nil {
				t.Fatalf("the genuine Sigma1: %v", err)
			}
			sigma1.InitiatorSessionID = sessionID
			c = append(c[:n+6:n+6], sigma1.Marshal()...)
		}
		return c
	}
}

// send hands datagram to b from the other address.
func (r *resumeReplayRig) send(datagram []byte) { r.site.net.send(r.other, r.b.Addr(), datagram) }

// succeed sends b the initiator's Success for the Sigma2_Resume b sent on
// exchange, which it acknowledges too: the resumed handshake ends, and b's
// record of its Sigma1 with it. sourceDelta is that of the exchange's copy
// ([resumeReplayRig.copyOn]).
func (r *resumeReplayRig) succeed(xid datatype.ExchangeID, counter datatype.MessageCounter, sourceDelta uint64) {
	r.t.Helper()
	r.mu.Lock()
	acked, ok := r.resumes[uint16(xid)]
	r.mu.Unlock()
	if !ok {
		r.t.Fatalf("exchange %#x has no Sigma2_Resume to succeed", xid)
	}
	ph, err := message.ProtocolHeader{Initiator: true, HasAck: true, AckCounter: acked, ExchangeID: xid, Opcode: uint8(mrp.SCOpcodeStatusReport)}.MarshalPayload()
	if err != nil {
		r.t.Fatal(err)
	}
	// The message header is that of the exchange's copy of the Sigma1.
	header := r.copyOn(xid, counter, 0, sourceDelta)[:r.n]
	r.send(slices.Concat(header, ph, mrp.StatusReport{}.Encode()))
}

// fullPath sends copies of the genuine Sigma1, one after another on
// exchanges from xid on with counters from counter on, until b answers one
// with Sigma2, and fails when it answers one with anything else or none of
// them. More than one, since b takes the Success before them on another
// exchange, in no order with them: a copy that overtakes it is acknowledged
// alone.
func (r *resumeReplayRig) fullPath(xid datatype.ExchangeID, counter datatype.MessageCounter, sourceDelta uint64) {
	r.t.Helper()
	const attempts = 50
	for i := range uint16(attempts) {
		x := xid + datatype.ExchangeID(i)
		r.send(r.copyOn(x, counter+datatype.MessageCounter(i), datatype.SessionID(x), sourceDelta))
		if err := r.site.Eventually(context.Background(), fmt.Sprintf("a message on exchange %#x", x), func() bool {
			return len(r.opcodes(x)) > 0
		}); err != nil {
			r.t.Fatal(err)
		}
		for _, op := range r.opcodes(x) {
			switch op {
			case mrp.SCOpcodeSigma2:
				return
			case mrp.StandaloneAckOpcode:
			default:
				r.t.Fatalf("exchange %#x answered with opcode %#x, want Sigma2", x, op)
			}
		}
	}
	r.t.Fatalf("none of %d copies after the resumed handshake was answered with Sigma2", attempts)
}

// opcodes returns the opcodes b sent on exchange so far.
func (r *resumeReplayRig) opcodes(xid datatype.ExchangeID) []mrp.SCOpcode {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.answers[uint16(xid)])
}

// acknowledged waits until b sent something on exchange, and fails unless
// it was acknowledgements alone.
func (r *resumeReplayRig) acknowledged(xid datatype.ExchangeID) {
	r.t.Helper()
	if err := r.site.Eventually(context.Background(), fmt.Sprintf("an acknowledgement on exchange %#x", xid), func() bool {
		return len(r.opcodes(xid)) > 0
	}); err != nil {
		r.t.Fatal(err)
	}
	r.unanswered(xid)
}

// unanswered fails when b sent anything but acknowledgements on exchange.
func (r *resumeReplayRig) unanswered(xid datatype.ExchangeID) {
	r.t.Helper()
	for _, op := range r.opcodes(xid) {
		if op != mrp.StandaloneAckOpcode {
			r.t.Fatalf("exchange %#x answered with opcode %#x, want an acknowledgement alone", xid, op)
		}
	}
}

// answer is the first opcode other than an acknowledgement b answered on
// exchange, waited for under the site's quiet protocol ([Site.Eventually],
// bounded by [Options].Wait).
func (r *resumeReplayRig) answer(xid datatype.ExchangeID) mrp.SCOpcode {
	r.t.Helper()
	var answered mrp.SCOpcode
	err := r.site.Eventually(context.Background(), fmt.Sprintf("an answer on exchange %#x", xid), func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, op := range r.answers[uint16(xid)] {
			if op != mrp.StandaloneAckOpcode {
				answered = op
				return true
			}
		}
		return false
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return answered
}

// await fails unless b answered exchange with want.
func (r *resumeReplayRig) await(xid datatype.ExchangeID, want mrp.SCOpcode) {
	r.t.Helper()
	if op := r.answer(xid); op != want {
		r.t.Fatalf("exchange %#x answered with opcode %#x, want %#x", xid, op, want)
	}
}
