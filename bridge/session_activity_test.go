// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// White-box tests for the session-activity chokepoints feeding the
// operational idle reaper, mirroring matter.js at 2fc8945be:
//
//   - packages/protocol/src/session/Session.ts:142-148
//     notifyActivity(messageReceived) — `timestamp` refreshes in both
//     directions, `activeTimestamp` only on receive.
//   - packages/protocol/src/protocol/ExchangeManager.ts:353-363 —
//     notifyActivity(true) runs for EVERY decoded message, after the
//     duplicate check and whatever its result, so MRP retransmits count
//     as activity.
//   - packages/protocol/src/protocol/MessageExchange.ts:428-431 —
//     #notifySent calls notifyActivity(false) for every new message
//     (:723) and every retransmission (:1011).

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/message"
)

// markingSessionLookup is a SessionLookup that records every mark call.
type markingSessionLookup struct {
	*OperationalSessionLookup // nil: knows no session

	session *channel.Session

	mu sync.Mutex
	rx []uint16
	tx []uint16
}

func (f *markingSessionLookup) Lookup(_ datatype.SessionID) (*channel.Session, bool) {
	return f.session, f.session != nil
}

func (f *markingSessionLookup) MarkActiveRx(sessionID datatype.SessionID) {
	f.mu.Lock()
	f.rx = append(f.rx, uint16(sessionID))
	f.mu.Unlock()
}

func (f *markingSessionLookup) MarkActiveTx(sessionID datatype.SessionID) {
	f.mu.Lock()
	f.tx = append(f.tx, uint16(sessionID))
	f.mu.Unlock()
}

func (f *markingSessionLookup) marks() (rx, tx []uint16) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint16(nil), f.rx...), append([]uint16(nil), f.tx...)
}

// activitySessionPair builds the bridge-side and peer-side halves of an
// established secure session (same key material, mirrored directions).
func activitySessionPair(t *testing.T, peerSessionID datatype.SessionID) (bridgeSess, peerSess *channel.Session) {
	t.Helper()
	encKey := make([]byte, 16) // bridge → peer
	decKey := make([]byte, 16) // peer → bridge
	for i := range encKey {
		encKey[i] = byte(i)
		decKey[i] = byte(i + 16)
	}
	bridgeSess, err := channel.New(channel.Config{
		EncryptKey: encKey, DecryptKey: decKey,
		LocalNodeID: 0xB0B, PeerNodeID: 0xA11,
		PeerSessionID: peerSessionID, InitialCounter: 100,
	})
	if err != nil {
		t.Fatalf("channel.New (bridge): %v", err)
	}
	peerSess, err = channel.New(channel.Config{
		EncryptKey: decKey, DecryptKey: encKey,
		LocalNodeID: 0xA11, PeerNodeID: 0xB0B,
		InitialCounter: 100,
	})
	if err != nil {
		t.Fatalf("channel.New (peer): %v", err)
	}
	return bridgeSess, peerSess
}

// encryptInboundIMDatagram seals an IM ReadRequest from the peer for the
// bridge-local session id and returns the full wire datagram.
func encryptInboundIMDatagram(t *testing.T, peerSess *channel.Session, localSessionID datatype.SessionID) []byte {
	t.Helper()
	body := buildDatagram(nil,
		buildProtocolHeader(im.InteractionModelProtocolID, im.OpcodeReadRequest),
		buildIMReadRequestPayload(t))
	hdr := message.Header{SessionID: localSessionID}
	enc, err := peerSess.Encrypt(&hdr, body)
	if err != nil {
		t.Fatalf("peer Encrypt: %v", err)
	}
	return buildDatagram(headerBytes(hdr), enc, nil)
}

// TestDispatch_AuthenticatedInboundMarksRxActivity verifies the single
// inbound chokepoint: a message that decrypts + authenticates refreshes Rx
// activity for the LOCAL session id — and an MRP retransmit (authentic
// duplicate) counts too, exactly like matter.js ExchangeManager.ts:353-363 at
// 2fc8945be notifying activity for a duplicate too. Without the duplicate
// half, a controller stuck retransmitting into a slow exchange would be
// reaped as idle while demonstrably alive.
func TestDispatch_AuthenticatedInboundMarksRxActivity(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		const localSessionID datatype.SessionID = 7
		bridgeSess, peerSess := activitySessionPair(t, 0x1234)
		lookup := &markingSessionLookup{session: bridgeSess}
		b.AttachSessionLookup(lookup)

		datagram := encryptInboundIMDatagram(t, peerSess, localSessionID)

		if err := b.dispatch(context.Background(), datagram, loopbackSrc()); err != nil {
			t.Fatalf("dispatch (fresh): %v", err)
		}
		rx, tx := lookup.marks()
		if len(rx) != 1 || datatype.SessionID(rx[0]) != localSessionID {
			t.Fatalf("rx marks after fresh message = %v, want [%d]", rx, localSessionID)
		}
		// The Read produced a ReportData reply through the outbound
		// chokepoint — every Tx mark must carry the LOCAL session id.
		for _, id := range tx {
			if datatype.SessionID(id) != localSessionID {
				t.Fatalf("tx marks = %v, want only the local id %d", tx, localSessionID)
			}
		}

		// Same datagram again: authenticates but is a duplicate — still marks.
		if err := b.dispatch(context.Background(), datagram, loopbackSrc()); err != nil {
			t.Fatalf("dispatch (duplicate): %v", err)
		}
		rx, _ = lookup.marks()
		if len(rx) != 2 {
			t.Fatalf("rx marks after duplicate = %v, want 2 entries (duplicates count as activity)", rx)
		}
	})
}

// TestDispatch_FailedDecryptDoesNotMarkActivity verifies unauthenticated
// traffic cannot keep a session alive: a datagram that fails AEAD
// authentication must not refresh the activity timestamp, or a spoofing
// peer could pin a dead session in memory forever.
func TestDispatch_FailedDecryptDoesNotMarkActivity(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		bridgeSess, peerSess := activitySessionPair(t, 0x1234)
		lookup := &markingSessionLookup{session: bridgeSess}
		b.AttachSessionLookup(lookup)

		datagram := encryptInboundIMDatagram(t, peerSess, 7)
		// Corrupt the last ciphertext byte — AEAD authentication must fail.
		datagram[len(datagram)-1] ^= 0xFF

		if err := b.dispatch(context.Background(), datagram, loopbackSrc()); err == nil {
			t.Fatal("dispatch accepted a corrupted datagram")
		}
		rx, tx := lookup.marks()
		if len(rx) != 0 || len(tx) != 0 {
			t.Fatalf("marks after failed decrypt = rx %v / tx %v, want none", rx, tx)
		}
	})
}

// TestSendReplyOpts_SecureReplyMarksTxActivity verifies the single outbound
// chokepoint ([Bridge.encryptSecureOutbound]): a secure IM reply refreshes
// Tx activity keyed on the BRIDGE-LOCAL session id — not the peer's view
// stamped into the outbound header (matter.js MessageExchange.ts:428-431, :723
// at 2fc8945be).
func TestSendReplyOpts_SecureReplyMarksTxActivity(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		const (
			localSessionID datatype.SessionID = 7
			peerSessionID  datatype.SessionID = 0x1234
		)
		bridgeSess, _ := activitySessionPair(t, peerSessionID)
		lookup := &markingSessionLookup{session: bridgeSess}
		b.AttachSessionLookup(lookup)

		requestHdr := &message.Header{SessionID: localSessionID, MessageCounter: 42}
		requestProto := message.ProtocolHeader{
			Initiator:  true,
			ExchangeID: 1,
			ProtocolID: im.InteractionModelProtocolID,
		}
		body, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: contract.StatusSuccess})
		if err != nil {
			t.Fatalf("EncodeStatusResponse: %v", err)
		}
		if err := b.sendReply(inbound{src: loopbackSrc(), hdr: requestHdr, proto: requestProto}, im.OpcodeStatusResponse, body); err != nil {
			t.Fatalf("sendReplyOpts: %v", err)
		}

		rx, tx := lookup.marks()
		if len(tx) != 1 || datatype.SessionID(tx[0]) != localSessionID {
			t.Fatalf("tx marks = %v, want [%d] (local id, not the peer's %#x)", tx, localSessionID, peerSessionID)
		}
		if len(rx) != 0 {
			t.Fatalf("rx marks after outbound-only traffic = %v, want none", rx)
		}
	})
}

// TestSendReplyOpts_EncryptFailureDoesNotMarkTx verifies the failure
// direction: when the seal fails (keys already zeroised — a session racing
// its own teardown), no Tx activity is recorded, so a dying session cannot
// refresh itself out of the reaper's window.
func TestSendReplyOpts_EncryptFailureDoesNotMarkTx(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		bridgeSess, _ := activitySessionPair(t, 0x1234)
		bridgeSess.Close() // zeroise keys → Encrypt must fail
		lookup := &markingSessionLookup{session: bridgeSess}
		b.AttachSessionLookup(lookup)

		requestHdr := &message.Header{SessionID: 7, MessageCounter: 42}
		requestProto := message.ProtocolHeader{ExchangeID: 1, ProtocolID: im.InteractionModelProtocolID}
		err := b.sendReply(inbound{src: loopbackSrc(), hdr: requestHdr, proto: requestProto}, im.OpcodeStatusResponse, []byte{0x15, 0x18})
		if err == nil {
			t.Fatal("sendReplyOpts succeeded on a closed session")
		}
		_, tx := lookup.marks()
		if len(tx) != 0 {
			t.Fatalf("tx marks after failed encrypt = %v, want none", tx)
		}
	})
}

// TestOperationalSessionLookup_ActivityMarkers pins the adapter half: a
// message in and one out move the marks of the session's entry, the peer's
// activity by the first alone.
func TestOperationalSessionLookup_ActivityMarkers(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	mgr := operational.NewManager()
	mgr.SetClock(clk)
	e, err := openPaseFresh(mgr, 1, 2, 0, make([]byte, 16))
	if err != nil {
		t.Fatal(err)
	}
	l := NewOperationalSessionLookup(mgr)
	clk.Advance(time.Second)
	l.MarkActiveRx(e.SessionID())
	heard := clk.Now()
	if !e.LastPeerActivity().Equal(heard) || !e.LastActivity().Equal(heard) {
		t.Errorf("after a message in: activity %v, peer's %v; want %v", e.LastActivity(), e.LastPeerActivity(), heard)
	}
	clk.Advance(time.Second)
	l.MarkActiveTx(e.SessionID())
	if !e.LastPeerActivity().Equal(heard) || !e.LastActivity().Equal(clk.Now()) {
		t.Errorf("after a message out: activity %v, peer's %v; want %v, %v", e.LastActivity(), e.LastPeerActivity(), clk.Now(), heard)
	}
}
