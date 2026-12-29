// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// Parity tests for graceful secure-session teardown on the
// Secure-Channel wire path against matter.js HEAD:
//
//   - packages/protocol/src/securechannel/SecureChannelMessenger.ts:199-204
//     sendCloseSession → StatusReport(GeneralCode=Success,
//     ProtocolCode=CloseSession, requiresAck=false).
//   - packages/types/src/protocol/definitions/secure-channel.ts:76
//     CloseSession = 0x0003.
//   - packages/protocol/src/securechannel/SecureChannelProtocol.ts:54-83
//     handleInitialStatusReport — an inbound CloseSession closes the
//     session ("Closed by peer"); any other initial StatusReport is
//     ignored with a debug log.
//   - packages/protocol/src/protocol/ExchangeManager.ts:767/:790-800 at 2fc8945be —
//     gracefulClose observer ships the report on a fresh exchange.
//   - packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:458-489
//     — prepareRuntimeShutdown closes the sessions before the exchanges
//     and the TransportSet close.

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// registryDefaults is the inert part of a [SessionRegistry] a test fake
// embeds: no fabric-wide close, no close observation, no attestation
// challenge, no adoption, no session listing. A fake that needs one of
// them defines its own.
type registryDefaults struct{}

func (registryDefaults) CloseFabric(datatype.FabricIndex) {}

func (registryDefaults) CloseFabricExcept(datatype.FabricIndex, datatype.SessionID) {}

func (registryDefaults) OnSessionClose(func(datatype.SessionID)) func() { return func() {} }

func (registryDefaults) AttestationChallengeFor(datatype.SessionID) ([]byte, bool) {
	return nil, false
}

func (registryDefaults) AdoptFabricIndex(datatype.SessionID, datatype.FabricIndex) error {
	return nil
}

func (registryDefaults) Sessions() []operational.SessionInfo { return nil }

func (registryDefaults) Own(operational.Owner) (release func(), err error) { return func() {}, nil }

// fakeSessionRegistry implements SessionRegistry and keeps its owner.
type fakeSessionRegistry struct {
	mu           sync.Mutex
	closed       []datatype.SessionID
	owner        operational.Owner
	closeAll     func(deadline time.Time) int // optional override
	closeAllRuns int
	// closeObservers counts the OnSessionClose registrations.
	closeObservers int
	// closedSig, when set before the registry is in use, receives every
	// closed session id (without blocking: a full channel drops it) — the
	// event a test on kernel sockets waits on instead of polling closed.
	closedSig chan uint16
}

func (f *fakeSessionRegistry) Close(sessionID datatype.SessionID) error {
	f.mu.Lock()
	f.closed = append(f.closed, sessionID)
	f.mu.Unlock()
	if f.closedSig != nil {
		select {
		case f.closedSig <- uint16(sessionID):
		default:
		}
	}
	return nil
}

func (f *fakeSessionRegistry) CloseAllGraceful(deadline time.Time) int {
	f.mu.Lock()
	f.closeAllRuns++
	fn := f.closeAll
	f.mu.Unlock()
	if fn != nil {
		return fn(deadline)
	}
	return 0
}

// OnSessionClose records the observer; the fake's Close does not run it
// (a test that needs the observers uses an operational.Manager).
func (f *fakeSessionRegistry) OnSessionClose(fn func(datatype.SessionID)) (stop func()) {
	f.mu.Lock()
	f.closeObservers++
	f.mu.Unlock()
	return func() {}
}

// CloseFabric closes nothing: the fake holds no sessions by fabric.
func (f *fakeSessionRegistry) CloseFabric(datatype.FabricIndex) {}

// CloseFabricExcept closes nothing, as CloseFabric.
func (f *fakeSessionRegistry) CloseFabricExcept(datatype.FabricIndex, datatype.SessionID) {}

// AttestationChallengeFor names none: the fake holds no session keys.
func (f *fakeSessionRegistry) AttestationChallengeFor(datatype.SessionID) ([]byte, bool) {
	return nil, false
}

// AdoptFabricIndex moves nothing.
func (f *fakeSessionRegistry) AdoptFabricIndex(datatype.SessionID, datatype.FabricIndex) error {
	return nil
}

// Sessions lists none.
func (f *fakeSessionRegistry) Sessions() []operational.SessionInfo { return nil }

func (f *fakeSessionRegistry) Own(o operational.Owner) (release func(), err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owner = o
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.owner = operational.Owner{}
	}, nil
}

func (f *fakeSessionRegistry) closedSessions() []datatype.SessionID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]datatype.SessionID(nil), f.closed...)
}

// closeSessionStatusReportBody encodes the exact wire payload matter.js
// emits for sendCloseSession: GeneralCode=Success (0x0000), ProtocolID=
// SecureChannel (0x00000000), ProtocolCode=CloseSession (0x0003).
func closeSessionStatusReportBody() []byte {
	return secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusCloseSession)
}

// TestAttachSessionRegistry_OwnsTheRegistry: the attach gives the registry
// everything the bridge does for its sessions. It
// mirrors matter.js ExchangeManager.ts:767 at 2fc8945be observing
// session.gracefulClose at session-add time.
func TestAttachSessionRegistry_OwnsTheRegistry(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		reg := &fakeSessionRegistry{}
		b.AttachSessionRegistry(reg)
		reg.mu.Lock()
		defer reg.mu.Unlock()
		if o := reg.owner; o.SendCloseSession == nil || o.PASEClosed == nil || o.Reannounce == nil || o.KeepsIdle == nil {
			t.Errorf("owner = %+v, want every function", o)
		}
	})
}

// TestInboundCloseSessionStatusReport_ClosesSession verifies the
// Secure-Channel router closes the session an authenticated
// CloseSession StatusReport rides on — mirrors matter.js
// SecureChannelProtocol.ts:79-82 ("Closed by peer" →
// session.handlePeerClose) — while every other StatusReport shape is
// ignored (SecureChannelProtocol.ts:71-77).
func TestInboundCloseSessionStatusReport_ClosesSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		reg := &fakeSessionRegistry{}
		b.AttachSessionRegistry(reg)

		hdr := &message.Header{SessionID: 9, MessageCounter: 1}
		proto := scProto(mrp.SCOpcodeStatusReport, 5, false, 0)

		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: hdr, proto: proto}, closeSessionStatusReportBody()); err != nil {
			t.Fatalf("dispatchSecureChannel(CloseSession): %v", err)
		}
		if got := reg.closedSessions(); len(got) != 1 || got[0] != 9 {
			t.Fatalf("registry Close calls = %v, want [9]", got)
		}

		// A failure StatusReport must NOT close anything.
		failure := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: &message.Header{SessionID: 9, MessageCounter: 2}, proto: proto}, failure); err != nil {
			t.Fatalf("dispatchSecureChannel(failure report): %v", err)
		}
		// A CloseSession on the unsecured session 0 is meaningless and
		// must be ignored.
		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: proto}, closeSessionStatusReportBody()); err != nil {
			t.Fatalf("dispatchSecureChannel(session 0): %v", err)
		}
		// A truncated report must not panic nor close.
		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: &message.Header{SessionID: 9, MessageCounter: 3}, proto: proto}, []byte{0x00, 0x00}); err != nil {
			t.Fatalf("dispatchSecureChannel(truncated): %v", err)
		}
		if got := reg.closedSessions(); len(got) != 1 {
			t.Errorf("registry Close calls after ignore cases = %v, want still [9]", got)
		}
	})
}

// TestSendCloseSessionReport_WireShapeMatchesMatterJS decrypts the
// farewell datagram with the peer's half of the session and pins the
// wire shape to matter.js SecureChannelMessenger.ts:199-204 at 2fc8945be (sendCloseSession
// → #sendStatusReport(Success, CloseSession, suppressAck: true)) on a
// fresh bridge-initiated exchange (ExchangeManager.ts:790-800 at 2fc8945be).
func TestSendCloseSessionReport_WireShapeMatchesMatterJS(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		encKey := make([]byte, 16) // bridge → peer
		decKey := make([]byte, 16) // peer → bridge
		for i := range encKey {
			encKey[i] = byte(i)
			decKey[i] = byte(i + 16)
		}
		const (
			localSessionID datatype.SessionID = 7
			peerSessionID  datatype.SessionID = 0x1234
		)
		bridgeSess, err := channel.New(channel.Config{
			EncryptKey: encKey, DecryptKey: decKey,
			LocalNodeID: 0xB0B, PeerNodeID: 0xA11,
			PeerSessionID: peerSessionID, InitialCounter: 100,
		})
		if err != nil {
			t.Fatalf("channel.New (bridge): %v", err)
		}
		peerSess, err := channel.New(channel.Config{
			EncryptKey: decKey, DecryptKey: encKey,
			LocalNodeID: 0xA11, PeerNodeID: 0xB0B,
			InitialCounter: 100,
		})
		if err != nil {
			t.Fatalf("channel.New (peer): %v", err)
		}

		// Teach the bridge the peer's address the same way production
		// does: an authenticated Secure-Channel datagram on the session.
		ackProto := scProto(mrp.StandaloneAckOpcode, 3, true, 1)
		if err := b.dispatchSecureChannel(inbound{src: peerAddr, hdr: &message.Header{SessionID: localSessionID, MessageCounter: 1}, proto: ackProto}, nil); err != nil {
			t.Fatalf("dispatchSecureChannel(StandaloneAck): %v", err)
		}

		b.sendCloseSessionReport(localSessionID, bridgeSess)

		if err := peerConn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 512)
		n, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP: %v (no CloseSession datagram received)", err)
		}
		datagram := buf[:n]

		rxHdr, hdrLen, err := message.UnmarshalHeader(datagram)
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		if rxHdr.SessionID != peerSessionID {
			t.Errorf("SessionID = %#x, want the peer's view %#x", rxHdr.SessionID, peerSessionID)
		}
		plain, duplicate, err := peerSess.Decrypt(&rxHdr, datagram[hdrLen:])
		if err != nil {
			t.Fatalf("peer Decrypt: %v", err)
		}
		if duplicate {
			t.Fatal("peer Decrypt flagged the farewell as a duplicate")
		}
		rxProto, protoLen, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if rxProto.ProtocolID != mrp.SecureChannelProtocolID {
			t.Errorf("ProtocolID = %#x, want SecureChannel (0x0000)", rxProto.ProtocolID)
		}
		if mrp.SCOpcode(rxProto.Opcode) != mrp.SCOpcodeStatusReport {
			t.Errorf("Opcode = %#x, want StatusReport (0x40)", rxProto.Opcode)
		}
		if !rxProto.Initiator {
			t.Error("Initiator = false, want true — the farewell rides a fresh bridge-initiated exchange")
		}
		if rxProto.NeedsAck {
			t.Error("NeedsAck = true, want false — matter.js sends CloseSession with requiresAck=false")
		}
		body := plain[protoLen:]
		if len(body) != 8 {
			t.Fatalf("StatusReport body length = %d, want 8", len(body))
		}
		if general := mrp.GeneralStatusCode(binary.LittleEndian.Uint16(body[0:2])); general != mrp.GeneralStatusSuccess {
			t.Errorf("GeneralCode = %#x, want Success (0x0000)", general)
		}
		if protocolID := binary.LittleEndian.Uint32(body[2:6]); protocolID != uint32(mrp.SecureChannelProtocolID) {
			t.Errorf("ProtocolID field = %#x, want 0x00000000", protocolID)
		}
		if code := mrp.SecureChannelStatusCode(binary.LittleEndian.Uint16(body[6:8])); code != mrp.SecureChannelStatusCloseSession {
			t.Errorf("ProtocolCode = %#x, want CloseSession (0x0003)", code)
		}
	})
}

// TestResolveSessionPeerAddr_FallbackChain verifies the sources of a
// session's address, each on a session of its own: the SC-learned
// record, the subscription routing target and the owed-ack exchange
// table; an unknown
// session resolves to nil (the sender skips — best-effort like the
// try/catch in matter.js #sendCloseSession, ExchangeManager.ts:790-800
// at 2fc8945be).
func TestResolveSessionPeerAddr_FallbackChain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)

		_, scAddr := openPeerSocket(t, nw)
		_, subAddr := openPeerSocket(t, nw)
		_, exchAddr := openPeerSocket(t, nw)

		// SC-learned record for session 41.
		b.routes.storePeer(datatype.SessionID(41), scAddr)
		// Subscription target for session 42.
		b.plantTarget(7, subTarget{src: subAddr, sessionID: 42})
		// Owed-ack exchange record for session 43.
		b.routing.exchangeSrcs.Store(
			mrp.ExchangeKey{SessionID: 43, ExchangeID: 1},
			exchangeReplyTarget{src: exchAddr, sessionID: 43},
		)

		if got := b.resolveSessionPeerAddr(41); got != scAddr {
			t.Errorf("resolve(41) = %v, want SC-learned %v", got, scAddr)
		}
		if got := b.resolveSessionPeerAddr(42); got != subAddr {
			t.Errorf("resolve(42) = %v, want subscription target %v", got, subAddr)
		}
		if got := b.resolveSessionPeerAddr(43); got != exchAddr {
			t.Errorf("resolve(43) = %v, want exchange record %v", got, exchAddr)
		}
		if got := b.resolveSessionPeerAddr(44); got != nil {
			t.Errorf("resolve(44) = %v, want nil for an unknown session", got)
		}
	})
}

// TestStop_DrainsSessionsGracefully runs the full production chain
// with a real operational manager: Stop must ship a decryptable
// CloseSession StatusReport to the peer BEFORE the listener goes away
// and leave the session table empty. Mirrors matter.js's shutdown
// ordering (prepareRuntimeShutdown closes the sessions before the
// TransportSet, ServerNetworkRuntime.ts:458-489 at 2fc8945be).
func TestStop_DrainsSessionsGracefully(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		opMgr := operational.NewManager()
		b.AttachSessionRegistry(opMgr)

		const (
			localNodeID   datatype.NodeID    = 0xB0B
			peerNodeID    datatype.NodeID    = 0xA11
			peerSessionID datatype.SessionID = 0x4321
		)
		secret := []byte("stop-drain-shared-secret")
		entry, err := openPaseFresh(opMgr, localNodeID, peerNodeID, peerSessionID, secret)
		if err != nil {
			t.Fatalf("OpenFromPase: %v", err)
		}

		// Peer-side keys: same HKDF split as OpenFromPase — I2R (peer
		// encrypt) || R2I (peer decrypt) per Matter §4.14.1.2.
		derived, err := hkdf.Key(sha256.New, secret, nil, "SessionKeys", 48)
		if err != nil {
			t.Fatalf("hkdf: %v", err)
		}
		peerSess, err := channel.New(channel.Config{
			EncryptKey:  derived[0:16],
			DecryptKey:  derived[16:32],
			LocalNodeID: peerNodeID,
			PeerNodeID:  localNodeID,
		})
		if err != nil {
			t.Fatalf("channel.New (peer): %v", err)
		}

		// Teach the bridge the peer's address via the SC receive path.
		ackProto := scProto(mrp.StandaloneAckOpcode, 3, true, 1)
		if err := b.dispatchSecureChannel(inbound{src: peerAddr, hdr: &message.Header{SessionID: entry.SessionID(), MessageCounter: 1}, proto: ackProto}, nil); err != nil {
			t.Fatalf("dispatchSecureChannel(StandaloneAck): %v", err)
		}

		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := b.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if active := opMgr.Active(); active != 0 {
			t.Errorf("operational sessions after Stop = %d, want 0", active)
		}

		if err := peerConn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 512)
		n, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP: %v (Stop shipped no CloseSession farewell)", err)
		}
		rxHdr, hdrLen, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		if rxHdr.SessionID != peerSessionID {
			t.Errorf("SessionID = %#x, want the peer's view %#x", rxHdr.SessionID, peerSessionID)
		}
		plain, _, err := peerSess.Decrypt(&rxHdr, buf[hdrLen:n])
		if err != nil {
			t.Fatalf("peer Decrypt: %v", err)
		}
		rxProto, protoLen, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if mrp.SCOpcode(rxProto.Opcode) != mrp.SCOpcodeStatusReport || rxProto.ProtocolID != mrp.SecureChannelProtocolID {
			t.Fatalf("farewell = protocol %#x opcode %#x, want SC StatusReport", rxProto.ProtocolID, rxProto.Opcode)
		}
		body := plain[protoLen:]
		if len(body) < 8 || mrp.SecureChannelStatusCode(binary.LittleEndian.Uint16(body[6:8])) != mrp.SecureChannelStatusCloseSession {
			t.Fatalf("StatusReport body = %x, want ProtocolCode CloseSession (0x0003)", body)
		}
	})
}

// TestStop_SessionCloseBudgetCapsShutdown verifies a wedged registry
// cannot stall Stop past the hard cap: the drain runs on its own
// goroutine and Stop proceeds once the budget elapses.
func TestStop_SessionCloseBudgetCapsShutdown(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		release := make(chan struct{})
		reg := &fakeSessionRegistry{
			closeAll: func(time.Time) int {
				<-release // wedged until the test ends
				return 0
			},
		}
		t.Cleanup(func() { close(release) })
		b.AttachSessionRegistry(reg)

		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		if err := b.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if elapsed := time.Since(start); elapsed > stopSessionCloseBudget+2*time.Second {
			t.Errorf("Stop took %v — the %v session-close budget did not cap the wedged drain", elapsed, stopSessionCloseBudget)
		}
		reg.mu.Lock()
		runs := reg.closeAllRuns
		reg.mu.Unlock()
		if runs != 1 {
			t.Errorf("CloseAllGraceful runs = %d, want 1", runs)
		}
	})
}

// TestTriggerSessionReannounce_NoEventAfterStop: once the bridge stopped
// the trigger is a no-op (ServerNetworkRuntime.ts:450-453 at 2fc8945be —
// no re-announces during teardown).
func TestTriggerSessionReannounce_NoEventAfterStop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, adv, _, _ := startedEventBridge(t, newTestNet())
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		if err := b.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		b.triggerSessionReannounce(1)
		// A re-announce runs on a goroutine the trigger counts in
		// reannounces; once that has none, an event the trigger started
		// has happened.
		b.reannounces.Wait()
		if d, _ := adv.events(); len(d) != 0 {
			t.Errorf("disconnected events %v after Stop — the trigger must be a no-op during teardown", d)
		}
	})
}

// TestSendCloseSessionReport_ForgetsPeerAddrEvenWhenTheFarewellFails
// pins that the per-session peer address is released on every graceful
// close, not only when the farewell datagram made it out. The session
// is gone either way — keeping the entry leaves a stale address that
// only a session-id wrap can overwrite. The failure modelled here is
// real: the reaper zeroises the keys, so the farewell's Encrypt fails.
func TestSendCloseSessionReport_ForgetsPeerAddrEvenWhenTheFarewellFails(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		_, peerAddr := openPeerSocket(t, nw)

		const sessionID datatype.SessionID = 51
		b.routes.storePeer(sessionID, peerAddr)

		key := make([]byte, 16)
		sess, err := channel.New(channel.Config{
			EncryptKey: key, DecryptKey: key,
			LocalNodeID: 0xB0B, PeerNodeID: 0xA11,
			InitialCounter: 100,
		})
		if err != nil {
			t.Fatalf("channel.New: %v", err)
		}
		sess.Close()

		b.sendCloseSessionReport(sessionID, sess)

		if _, ok := b.routes.loadPeer(sessionID); ok {
			t.Error("peer address for the closed session survived the failed farewell")
		}
	})
}

// TestDiagnosticEventsRecordSessionAndDiscoveryKinds pins that the two
// non-pairing kinds the trace declares are actually produced. A declared
// kind no producer ever records reads to an operator as "nothing
// happened", which is indistinguishable from a healthy quiet bridge.
func TestDiagnosticEventsRecordSessionAndDiscoveryKinds(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		ring := diagevent.NewRing(64)
		b.AttachDiagnosticEvents(ring)

		// A peer closing its secure session records KindSession.
		reg := &fakeSessionRegistry{}
		b.AttachSessionRegistry(reg)
		closeBody := secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusCloseSession)
		hdr := scHdr()
		hdr.SessionID = 42
		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: hdr, proto: scProto(mrp.SCOpcodeStatusReport, 3, false, 0)}, closeBody); err != nil {
			t.Fatalf("dispatchSecureChannel(CloseSession): %v", err)
		}

		// The mDNS re-announce that follows a teardown records KindDiscovery
		// for a fabric with an announced operational service.
		b.AnnounceFabric(t.Context(), 1, [8]byte{0x01}, 0x11)
		b.triggerSessionReannounce(1)

		kinds := map[diagevent.Kind]bool{}
		for _, ev := range b.DiagnosticEvents() {
			kinds[ev.Kind] = true
		}
		for _, want := range []diagevent.Kind{diagevent.KindSession, diagevent.KindDiscovery} {
			if !kinds[want] {
				t.Errorf("no %q event recorded; the kind is declared and surfaced but never produced", want)
			}
		}
	})
}

// eventAdvertiser records the responder's broadcast events.
type eventAdvertiser struct {
	*mdns.Noop
	mu             sync.Mutex
	disconnected   []string
	retransmission []string
}

func (a *eventAdvertiser) ServiceDisconnected(instance, serviceType string) {
	a.mu.Lock()
	a.disconnected = append(a.disconnected, instance+"|"+serviceType)
	a.mu.Unlock()
}

func (a *eventAdvertiser) ServiceRetransmission(instance, serviceType string) {
	a.mu.Lock()
	a.retransmission = append(a.retransmission, instance+"|"+serviceType)
	a.mu.Unlock()
}

func (a *eventAdvertiser) events() (disconnected, retransmission []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.disconnected), slices.Clone(a.retransmission)
}

// startedEventBridge starts a bridge on an eventAdvertiser with two
// fabrics' operational services announced and one commissionable
// service published; it returns the two operational instance names.
func startedEventBridge(t *testing.T, n *memnet.Network) (b *Bridge, adv *eventAdvertiser, op1, op2 string) {
	t.Helper()
	adv = &eventAdvertiser{Noop: mdns.NewNoop()}
	b, err := New(wbEmptySnapshotter, adv, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveOn(t, b, n)
	serveOn(t, b, n)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	skipRequiredPortCheck(b)
	if err := b.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = b.Stop(context.Background()) })
	b.AnnounceFabric(ctx, 1, [8]byte{0x01}, 0x11)
	b.AnnounceFabric(ctx, 2, [8]byte{0x02}, 0x22)
	if err := adv.Publish(ctx, mdns.Service{InstanceName: "co", ServiceType: mdns.ServiceTypeCommissionable, HostName: "h", Port: 5540}, mdns.EventStartup); err != nil {
		t.Fatal(err)
	}
	op1, _ = b.operationalInstanceFor(1)
	op2, _ = b.operationalInstanceFor(2)
	if op1 == "" || op2 == "" || op1 == op2 {
		t.Fatalf("operational instances %q, %q: want two distinct", op1, op2)
	}
	return b, adv, op1, op2
}

// TestTriggerSessionReannounce_ReconnectEvent: on an advertiser with the
// broadcast events (mdns.Responder) the session-teardown trigger is
// matter.js's "reconnect" event for the session's fabric's operational
// service only — packages/protocol/src/protocol/DeviceAdvertiser.ts:138-157
// at 2fc8945be, advertisementForFabric(fabric).serviceDisconnected()
// (Advertiser.ts:69-75). Index 0 (no fabric) and a fabric without an
// announced service reach nothing.
func TestTriggerSessionReannounce_ReconnectEvent(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		nw := newTestNet()
		b, adv, _, op2 := startedEventBridge(t, nw)

		b.triggerSessionReannounce(2)
		b.triggerSessionReannounce(0)
		b.triggerSessionReannounce(9)
		b.reannounces.Wait()

		d, r := adv.events()
		if want := []string{op2 + "|" + mdns.ServiceTypeOperational}; !slices.Equal(d, want) {
			t.Errorf("disconnected events %v, want %v — fabric 2's service only", d, want)
		}
		if len(r) != 0 {
			t.Errorf("retransmission events %v, want none", r)
		}
	})
}

// TestTickOutboundReliable_RetransmitEvent: a re-sent message of a
// secure session with a fabric starts matter.js's "retransmit" event for
// that fabric's operational service; a session without a resolvable
// fabric starts none (the sessions.retry observer,
// packages/protocol/src/protocol/DeviceAdvertiser.ts:171-179 at
// 2fc8945be, which runs at every retry). The bridge starts it once per
// fabric and tick, however many of its sessions retransmitted.
func TestTickOutboundReliable_RetransmitEvent(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		nw := newTestNet()
		b, adv, op1, op2 := startedEventBridge(t, nw)
		b.AttachSessionLookup(fabricResolvingLookup{fabricMap: map[datatype.SessionID]uint8{
			0x10: 1, 0x11: 1, 0x20: 2,
		}})
		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		outbound := newTestTracker(nil, nil)
		now := time.Now()
		for i, sid := range []uint16{0x10, 0x11, 0x20, 0x30} {
			outbound.Track(datatype.MessageCounter(100+i), datatype.SessionID(sid), datatype.ExchangeID(i+1), []byte{0x00}, peerAddr, now)
		}
		b.tickOutboundReliable(outbound, now.Add(time.Hour))

		d, r := adv.events()
		slices.Sort(r)
		want := []string{op1 + "|" + mdns.ServiceTypeOperational, op2 + "|" + mdns.ServiceTypeOperational}
		slices.Sort(want)
		if !slices.Equal(r, want) {
			t.Errorf("retransmission events %v, want %v — one per fabric", r, want)
		}
		if len(d) != 0 {
			t.Errorf("disconnected events %v, want none", d)
		}
	})
}
