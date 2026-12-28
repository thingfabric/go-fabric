// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// memStorage is a bdx.Storage over named byte slices.
type memStorage map[string][]byte

func (s memStorage) Open(_ context.Context, name string) (bdx.Blob, error) {
	b, ok := s[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return bytes.NewReader(b), nil
}

// bdxPeer is the fake peer's side of the routing test: it records every
// BDX-related message the device sends on the secure session.
type bdxPeerLog struct {
	got chan bdx.Message
}

func newBDXSessionHarness(t *testing.T, responder BDXResponder) (*fakeController, *bdxPeerLog) {
	t.Helper()
	fab := newResumeFabric(t)
	nw := newTestNet()
	peer := newFakeController(t, nw, fab)
	log := &bdxPeerLog{got: make(chan bdx.Message, 32)}
	peer.mu.Lock()
	peer.secureHook = func(_ *message.Header, proto message.ProtocolHeader, payload []byte) bool {
		if proto.ProtocolID == bdx.ProtocolID || (proto.ProtocolID == bdx.SecureChannelProtocolID && proto.Opcode == bdx.OpcodeStatusReport) {
			log.got <- bdx.Message{ProtocolID: proto.ProtocolID, Opcode: proto.Opcode, Payload: append([]byte(nil), payload...)}
			return true
		}
		return false
	}
	peer.mu.Unlock()
	dev := startResumeDevice(t, nw, newMemSubscriptionStore(), func(br *Bridge, sessions *operational.Manager) {
		br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
		br.AttachOperationalResolver(staticResolver{addr: peer.addr})
		if responder != nil {
			br.AttachBDXResponder(responder)
		}
	})
	peer.setBridge(dev.addr(t))
	// The device opens the CASE session to the peer, as an OTA requestor
	// reaches its provider; the peer then opens BDX exchanges on it.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := connectPeerForTest(ctx, dev.br, resumeFabricIndex, datatype.NodeID(resumeCtrlNode)); err != nil {
		t.Fatalf("CASE to the peer: %v", err)
	}
	return peer, log
}

// sendBDX sends a BDX message as the initiator of exchange id.
func sendBDX(peer *fakeController, exchangeID datatype.ExchangeID, t bdx.MessageType, payload []byte) {
	peer.sendSecure(message.ProtocolHeader{Initiator: false, ExchangeID: exchangeID, ProtocolID: bdx.ProtocolID}, uint8(t), payload)
}

func (l *bdxPeerLog) next(t *testing.T) bdx.Message {
	t.Helper()
	m, _ := recvWithin(t, l.got, 5*time.Second, "the device sent no BDX message")
	return m
}

// TestBDXResponder_RoutesReceiveInit: a ReceiveInit a peer opens on a
// secure session reaches the attached responder, which serves the file as
// the following sender on the same exchange — ReceiveAccept, a Block per
// BlockQuery, the last as BlockEof — the way matter.js's ExchangeManager
// hands a new exchange to BdxProtocol.onNewExchange
// (ExchangeManager.ts:456-489, BdxProtocol.ts:166-270 at 2fc8945be).
func TestBDXResponder_RoutesReceiveInit(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		image := bytes.Repeat([]byte{0xA5, 0x5A, 0x01}, 700) // 2100 bytes
		responder := bdx.NewResponder(nil)
		peer, log := newBDXSessionHarness(t, responder)
		responder.EnablePeerForScope(bdx.Peer{FabricIndex: resumeFabricIndex, NodeID: datatype.NodeID(resumeCtrlNode)}, "ota", memStorage{"image.bin": image},
			bdx.ScopeConfig{PreferredDriverModes: []bdx.DriverMode{bdx.ReceiverDrive}})

		const exchangeID = 0x4242
		served := make(chan bdx.Peer, 1)
		defer responder.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, _ string) { served <- s.Peer() })()
		init, err := bdx.Init{
			TransferControl: bdx.TransferControl{ReceiverDrive: true},
			MaxBlockSize:    1024,
			FileDesignator:  []byte("ota/image.bin"),
		}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		sendBDX(peer, exchangeID, bdx.MessageReceiveInit, init)
		m := log.next(t)
		if bdx.MessageType(m.Opcode) != bdx.MessageReceiveAccept {
			t.Fatalf("first answer %s, want ReceiveAccept", bdx.MessageType(m.Opcode))
		}
		if p := <-served; p.ExchangeID != exchangeID || p.SessionID == 0 || p.NodeID != datatype.NodeID(resumeCtrlNode) || p.FabricIndex != resumeFabricIndex {
			t.Fatalf("the transfer's peer %+v, want the exchange it runs on", p)
		}
		accept, err := bdx.DecodeReceiveAccept(m.Payload)
		if err != nil || !accept.TransferControl.ReceiverDrive || accept.MaxBlockSize != 1024 {
			t.Fatalf("ReceiveAccept %+v, %v", accept, err)
		}
		var got []byte
		for counter := uint32(0); ; counter++ {
			sendBDX(peer, exchangeID, bdx.MessageBlockQuery, bdx.CounterOnly{BlockCounter: counter}.Encode())
			m := log.next(t)
			blk, err := bdx.DecodeBlock(m.Payload)
			if err != nil || blk.BlockCounter != counter {
				t.Fatalf("block %d: %+v, %v", counter, blk, err)
			}
			got = append(got, blk.Data...)
			if bdx.MessageType(m.Opcode) == bdx.MessageBlockEOF {
				sendBDX(peer, exchangeID, bdx.MessageBlockAckEOF, bdx.CounterOnly{BlockCounter: counter}.Encode())
				break
			}
			if bdx.MessageType(m.Opcode) != bdx.MessageBlock {
				t.Fatalf("answer %s, want Block", bdx.MessageType(m.Opcode))
			}
		}
		if !bytes.Equal(got, image) {
			t.Fatalf("received %d bytes, served %d", len(got), len(image))
		}
		settle(t, "the BDX session's end after BlockAckEof", func() bool {
			return responder.SessionFor(bdx.Peer{FabricIndex: resumeFabricIndex, NodeID: datatype.NodeID(resumeCtrlNode)}, "ota") == nil
		})
	})
}

// TestBDXResponder_RefusedWithoutResponder: without an attached responder a
// BDX exchange a peer opens is not answered — the bridge takes it as a
// protocol it has no handler for (matter.js ExchangeManager.ts:490-510:
// acknowledged when it asks for it, then dropped).
func TestBDXResponder_RefusedWithoutResponder(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		peer, log := newBDXSessionHarness(t, nil)
		init, _ := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("ota/x")}.Encode()
		sendBDX(peer, 0x4343, bdx.MessageReceiveInit, init)
		quietFor(t, log.got, 500*time.Millisecond, "a bridge without a BDX responder answered")

		// The dispatch itself: no responder, the message is not taken, and
		// the protocol switch reports it unknown.
		b := newStartedBridge(t)
		hdr := message.Header{SessionID: 7}
		proto := message.ProtocolHeader{Initiator: true, ExchangeID: 1, ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit)}
		if b.deliverRespondedBDX(context.Background(), &hdr, proto, init) {
			t.Fatal("a bridge without a responder took a BDX exchange")
		}
		buf := buildDatagram(buildHeader(0, 3), headerBytes(proto), init)
		if err := b.dispatch(context.Background(), buf, nil); !errors.Is(err, ErrUnknownProtocol) {
			t.Fatalf("dispatch = %v, want ErrUnknownProtocol", err)
		}
	})
}

// TestBDXResponder_UnknownScope: a ReceiveInit naming a scope the peer is
// not enabled for is answered with a FileDesignatorUnknown StatusReport
// (BdxProtocol.ts:186-199, :255-262 at 2fc8945be).
func TestBDXResponder_UnknownScope(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		responder := bdx.NewResponder(nil)
		peer, log := newBDXSessionHarness(t, responder)
		init, _ := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("ota/x")}.Encode()
		sendBDX(peer, 0x4444, bdx.MessageReceiveInit, init)
		m := log.next(t)
		if m.ProtocolID != bdx.SecureChannelProtocolID || m.Opcode != bdx.OpcodeStatusReport {
			t.Fatalf("answer %+v, want a StatusReport", m)
		}
		sr, ok := mrp.DecodeStatusReport(m.Payload)
		if !ok || sr.General != mrp.GeneralStatusFailure || bdx.StatusCode(sr.Protocol) != bdx.StatusFileDesignatorUnknown || sr.ProtocolID != bdx.ProtocolID {
			t.Fatalf("StatusReport %+v, %v", sr, ok)
		}
	})
}

// notifyingResponder is a BDXResponder that installs a receive notifier on
// the exchange and reads two messages, recording whether each reached the
// notifier before Receive returned it.
type notifyingResponder struct {
	installed chan struct{}
	result    chan notifyResult
}

type notifyResult struct {
	notifier           bool
	inOrder            bool
	notified, received []uint8
}

func (r *notifyingResponder) HandleExchange(ctx context.Context, _ bdx.Peer, _ bdx.Message, ex bdx.Exchange) {
	rn, ok := ex.(bdx.ReceiveNotifier)
	if !ok {
		r.result <- notifyResult{}
		return
	}
	var mu sync.Mutex
	var notified []uint8
	rn.OnReceive(func(m bdx.Message) {
		mu.Lock()
		notified = append(notified, m.Opcode)
		mu.Unlock()
	})
	close(r.installed)
	res := notifyResult{notifier: true, inOrder: true}
	for range 2 {
		m, err := ex.Receive(ctx)
		if err != nil {
			break
		}
		res.received = append(res.received, m.Opcode)
		mu.Lock()
		if len(notified) < len(res.received) {
			res.inOrder = false
		}
		mu.Unlock()
	}
	mu.Lock()
	res.notified = slices.Clone(notified)
	mu.Unlock()
	r.result <- res
}

// TestBDXResponder_ExchangeNotifiesAtArrival: the exchange a peer opens is
// a bdx.ReceiveNotifier, and the receive path tells it of each message
// before the message is queued for Receive — the arrival at which the
// outbound flow finishes a transfer on its final BlockAckEof (issue 462).
func TestBDXResponder_ExchangeNotifiesAtArrival(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		responder := &notifyingResponder{installed: make(chan struct{}), result: make(chan notifyResult, 1)}
		peer, _ := newBDXSessionHarness(t, responder)
		const exchangeID = 0x4343
		init, err := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("ota/image.bin")}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		sendBDX(peer, exchangeID, bdx.MessageReceiveInit, init)
		settle(t, "the responder's exchange", func() bool {
			select {
			case <-responder.installed:
				return true
			default:
				return false
			}
		})
		sendBDX(peer, exchangeID, bdx.MessageBlockQuery, bdx.CounterOnly{BlockCounter: 0}.Encode())
		sendBDX(peer, exchangeID, bdx.MessageBlockAckEOF, bdx.CounterOnly{BlockCounter: 0}.Encode())
		var res notifyResult
		settle(t, "the responder's end", func() bool {
			select {
			case res = <-responder.result:
				return true
			default:
				return false
			}
		})
		want := []uint8{uint8(bdx.MessageBlockQuery), uint8(bdx.MessageBlockAckEOF)}
		if !res.notifier || !res.inOrder || !slices.Equal(res.notified, want) || !slices.Equal(res.received, want) {
			t.Fatalf("result %+v, want the notifier to see %v before Receive returned each", res, want)
		}
	})
}

// TestInitiatedSecureExchangeNotifiesOnlyQueued: the receive notifier hears
// of a message only when the exchange queues it — a full queue and an ended
// exchange drop the message without telling it, so a transfer is never
// finished on a BlockAckEof that Receive will not return
// (bdx.ReceiveNotifier).
func TestInitiatedSecureExchangeNotifiesOnlyQueued(t *testing.T) {
	t.Parallel()
	ex := &initiatedSecureExchange{in: make(chan bdx.Message, 1), done: make(chan struct{})}
	var notified []uint8
	ex.OnReceive(func(m bdx.Message) { notified = append(notified, m.Opcode) })
	first := bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageBlockQuery)}
	second := bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageBlockAckEOF)}
	if !ex.enqueue(first) || len(notified) != 1 {
		t.Fatalf("first message: queued %d, notified %v", len(ex.in), notified)
	}
	if ex.enqueue(second) || len(notified) != 1 {
		t.Fatalf("a full queue: notified %v, want the first alone", notified)
	}
	<-ex.in
	close(ex.done)
	if ex.enqueue(second) || len(notified) != 1 {
		t.Fatalf("an ended exchange: notified %v, want the first alone", notified)
	}
}
