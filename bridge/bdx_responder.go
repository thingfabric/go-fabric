// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/sessionturn"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// BDXResponder serves the BDX exchanges a peer opens on a secure session —
// matter.js's BdxProtocol, the protocol handler ExchangeManager hands the
// first message of a new BDX exchange (BdxProtocol.ts:166-270, onNewExchange;
// ExchangeManager.ts:440-489, at 2fc8945be). *bdx.Responder implements it.
//
// HandleExchange runs on a goroutine of its own, one per exchange, with the
// first message already taken off the exchange; the exchange's later
// messages arrive through ex. It closes ex when it is done.
type BDXResponder interface {
	HandleExchange(ctx context.Context, peer bdx.Peer, first bdx.Message, ex bdx.Exchange)
}

// bdxRouting is the attached responder and the exchanges of the secure sessions
// that are not the receive path's own: the ones a peer opened for BDX, which the
// responder answers, and the ones this node opened.
type bdxRouting struct {
	// mu guards responder, active and idle.
	mu        sync.RWMutex
	responder BDXResponder
	// exchanges holds every one under its session, exchange id and role: a
	// peer and this node may use the same id.
	exchanges table[mrp.ExchangeKey, *initiatedSecureExchange]
	// active counts the responder goroutines running an exchange; idle is
	// open while there are any and closed by the last, which Stop waits for
	// (waitBDXResponders).
	active int
	idle   chan struct{}
	// activity numbers the messages of every secure exchange in the order
	// they pass ([initiatedSecureExchange.touch]).
	activity atomic.Uint64
}

// maxExchangesPerSession bounds the open exchanges of one secure session
// that this node opened or answers as a BDX responder — the exchanges the
// bridge keeps a table of ([Bridge.boundSessionExchanges]); past it the
// least recently active one ends. matter.js keeps at most 30 non-closed
// exchanges per secure session (packages/protocol/src/protocol/ExchangeManager.ts:62,
// :587-604 at 2fc8945be); the retransmit table keeps the same bound per
// session ([secureExchangeLimit]).
const maxExchangesPerSession = 30

// boundSessionExchanges ends the least recently active exchanges of
// sessionID, never keep — the one just opened — while the session holds
// more than [maxExchangesPerSession] open exchanges, the ones the peer opened
// for BDX and the ones this node opened. An ended exchange's Receive and Send
// return [ErrExchangeClosed].
func (b *Bridge) boundSessionExchanges(sessionID datatype.SessionID, keep *initiatedSecureExchange) {
	for {
		var (
			open   int
			oldest *initiatedSecureExchange
		)
		for _, ex := range onSession(&b.bdx.exchanges, sessionID) {
			if ex.ended() {
				continue
			}
			open++
			if ex != keep && (oldest == nil || ex.lastActive.Load() < oldest.lastActive.Load()) {
				oldest = ex
			}
		}
		if open <= maxExchangesPerSession || oldest == nil {
			return
		}
		b.logger.Debug("matter.exchange.evicted",
			slog.Int("session_id", int(sessionID)),
			slog.Int("exchange_id", int(oldest.exchangeID)),
			slog.Bool("responder", oldest.responder),
			slog.Int("max", maxExchangesPerSession))
		oldest.fail(errExchangeEvicted)
	}
}

// endSessionExchanges ends every exchange of the secure session sessionID, the
// session having closed: a pending Receive and every later Send return
// [ErrExchangeClosed], and a later session given the same id finds none of
// them.
func (b *Bridge) endSessionExchanges(sessionID datatype.SessionID) {
	for _, ex := range onSession(&b.bdx.exchanges, sessionID) {
		ex.fail(errExchangeSessionGone)
	}
}

// failRespondedExchange ends the BDX exchange the peer opened on
// (sessionID, exchangeID) because a message it sent was given up: its
// responder's Receive returns at once instead of at the transfer's idle
// timeout, as one this node opened does ([Bridge.handleInitiatedPeerLoss]);
func (b *Bridge) failRespondedExchange(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) {
	if ex, ok := b.bdx.exchanges.Load(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID}); ok {
		ex.fail(mrp.ErrMaxRetransmissionsReached)
	}
}

// goResponder runs fn, one exchange's responder, on a goroutine the
// bridge owns: Stop waits for it after the handler context's cancel. A panic
// of it — a peer's blocks and the host's reader or writer meet there — ends
// the exchange, not the process.
func (b *Bridge) goResponder(fn func()) {
	b.bdx.mu.Lock()
	if b.bdx.active == 0 {
		b.bdx.idle = make(chan struct{})
	}
	b.bdx.active++
	b.bdx.mu.Unlock()
	go func() {
		defer func() {
			b.bdx.mu.Lock()
			b.bdx.active--
			if b.bdx.active == 0 {
				close(b.bdx.idle)
			}
			b.bdx.mu.Unlock()
		}()
		b.contain("bdx_responder", fn)
	}()
}

// waitBDXResponders waits, bounded by ctx, until no responder goroutine
// runs; it reports whether none does.
func (b *Bridge) waitBDXResponders(ctx context.Context) bool {
	b.bdx.mu.RLock()
	running, idle := b.bdx.active > 0, b.bdx.idle
	b.bdx.mu.RUnlock()
	if !running {
		return true
	}
	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}

// AttachBDXResponder installs the responder for the BDX exchanges peers
// open — an OTA requestor's ReceiveInit, say, for the provider's image.
// Without one the bridge refuses them as it refuses any protocol it has no
// handler for: the message is acknowledged when it asks for it and dropped
// with [ErrUnknownProtocol], matter.js ExchangeManager.ts:490-510 at
// 2fc8945be for a protocol without a handler (a message that requires an
// acknowledgement is acknowledged and its exchange closed, :490-500; any
// other is logged as "message for an unsupported protocol" and dropped,
// :502-509). nil
// detaches it. Attach before or after Start.
func (b *Bridge) AttachBDXResponder(r BDXResponder) {
	b.bdx.mu.Lock()
	b.bdx.responder = r
	b.bdx.mu.Unlock()
}

func (b *Bridge) bdxResponder() BDXResponder {
	b.bdx.mu.RLock()
	defer b.bdx.mu.RUnlock()
	return b.bdx.responder
}

// deliverRespondedBDX takes a message the peer sends as the initiator on a
// secure session: one of a BDX exchange it opened earlier goes to that
// exchange, and the first message of a new BDX exchange opens one and
// starts the responder on it. It returns false — leaving the message to the
// ordinary dispatch — for every other message, and for a new BDX exchange
// while no responder is attached. The responder runs under ctx, the
// bridge's handler context the datagram is dispatched on.
//
// The dispatch does not wait for the responder. The session's messages are in
// order with it by the session's turn (session_order.go) and the exchange's
// [bdx.ReceiveNotifier], which acts on a message before this returns: an OTA
// requestor's BlockAckEof has completed the transfer when its
// ApplyUpdateRequest, sent right after it, is dispatched, as on matter.js's
// event loop, where progressFinished has set WaitForApply by then
// (packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:286,
// :338-347, :423-430 at 2fc8945be).
func (b *Bridge) deliverRespondedBDX(ctx context.Context, hdr *message.Header, proto message.ProtocolHeader, payload []byte) bool {
	if hdr.SessionID == 0 || !proto.Initiator {
		return false
	}
	if isStandaloneAck(proto) {
		return false
	}
	key := mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: proto.ExchangeID}
	msg := bdx.Message{ProtocolID: proto.ProtocolID, Opcode: proto.Opcode, Payload: append([]byte(nil), payload...)}
	sess, live := b.sessionNow(hdr.SessionID)
	// An exchange of a session that closed, whose id names another session now,
	// is not this message's; the message is that session's.
	if ex, ok := b.bdx.exchanges.Load(key); ok && ex.boundTo(sess, live) {
		if !ex.enqueue(msg) && !ex.ended() {
			b.logger.DebugContext(ctx, "matter.exchange.bdx.overflow",
				slog.Int("session_id", int(hdr.SessionID)), slog.Int("exchange_id", int(proto.ExchangeID)))
		}
		return true
	}
	if proto.ProtocolID != bdx.ProtocolID || (proto.HasVendorID && proto.VendorID != 0) {
		return false
	}
	responder := b.bdxResponder()
	if responder == nil || !live || sess == nil {
		// No session under the id at this look: no exchange is opened,
		// so none is ever stored without the session object it belongs
		// to ([initiatedSecureExchange.boundTo] would take it as bound to
		// any session).
		return false
	}
	peer, ok := b.bdxPeer(hdr.SessionID, proto.ExchangeID)
	if !ok {
		return false
	}
	ex := &initiatedSecureExchange{
		b: b, sessionID: hdr.SessionID, addr: b.currentPeerAddr(hdr.SessionID, nil), exchangeID: proto.ExchangeID, session: sess,
		createdAt: b.clk().Now(), responder: true, in: make(chan bdx.Message, 16), done: make(chan struct{}),
	}
	ex.protocol.Store(uint32(bdx.ProtocolID) + 1)
	ex.touch()
	if _, loaded := b.bdx.exchanges.LoadOrStore(key, ex); loaded {
		// A concurrent first message of the same exchange won the race;
		// this one is a duplicate the replay window did not see yet.
		return true
	}
	b.boundSessionExchanges(hdr.SessionID, ex)
	b.goResponder(func() {
		defer func() { _ = ex.Close() }()
		responder.HandleExchange(ctx, peer, msg, ex)
	})
	return true
}

// bdxPeer resolves the peer of an exchange on a secure session: its node id
// and the fabric the session runs on (matter.js exchange.session.peerAddress,
// BdxProtocol.ts:187).
func (b *Bridge) bdxPeer(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) (bdx.Peer, bool) {
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	if sessions == nil {
		return bdx.Peer{}, false
	}
	sess, ok := sessions.Lookup(sessionID)
	if !ok {
		return bdx.Peer{}, false
	}
	peer := bdx.Peer{NodeID: sess.PeerNodeID(), SessionID: sessionID, ExchangeID: exchangeID}
	if d, ok := describeSessionWith(sessions, sessionID); ok {
		peer.FabricIndex = d.Fabric
	}
	return peer, true
}

// openSessionExchange is the core.BDXExchangeOpener of a session of the
// bridge ([Bridge.withInvokeSession]): a new exchange this node initiates on the secure session sessionID — the session a
// command arrived on, for the BDX transfer chip's DiagnosticLogs server
// opens there (connectedhomeip BDXDiagnosticLogsProvider.cpp:67-70 at the
// harness pin, exchangeMgr->NewContext(sessionHandle)). Called from that
// command's handler, it hands the session's turn on (session_order.go):
// the handler goes on to wait for the peer's SendAccept on this session.
func (b *Bridge) openSessionExchange(ctx context.Context, sessionID datatype.SessionID) (bdx.Exchange, error) {
	addr := b.currentPeerAddr(sessionID, nil)
	if addr == nil {
		return nil, ErrUnsolicitedSessionMissing
	}
	ex, err := b.openInitiatedExchange(peerLink{sessionID: sessionID, addr: addr})
	if err != nil {
		return nil, err
	}
	sessionturn.Leave(ctx)
	return ex, nil
}
