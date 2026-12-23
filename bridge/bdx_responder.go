// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"iter"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/sessionturn"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// BDXResponder serves the BDX exchanges a peer opens on a secure session —
// matter.js's BdxProtocol, the protocol handler ExchangeManager hands the
// first message of a new BDX exchange (BdxProtocol.ts:166-270, onNewExchange;
// ExchangeManager.ts:440-489, at effbe2151). *bdx.Responder implements it.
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
	// mu guards responder and active.
	mu        sync.RWMutex
	responder BDXResponder
	// exchanges holds every one under its session, exchange id and role: a
	// peer and this node may use the same id.
	exchanges table[mrp.ExchangeKey, *initiatedSecureExchange]
	// active counts the responder goroutines running an exchange; idle,
	// on mu, signals it reached zero, which Stop waits for
	// (waitBDXResponders).
	active int
	idle   sync.Cond
	// activity numbers the messages of every secure exchange in the order
	// they pass ([initiatedSecureExchange.touch]).
	activity atomic.Uint64
}

// onSession yields the exchanges of sessionID.
func (r *bdxRouting) onSession(sessionID datatype.SessionID) iter.Seq[*initiatedSecureExchange] {
	return func(yield func(*initiatedSecureExchange) bool) {
		for key, ex := range r.exchanges.All() {
			if key.SessionID == sessionID && !yield(ex) {
				return
			}
		}
	}
}

// maxExchangesPerSession bounds the open exchanges of one secure session
// that this node opened or answers as a BDX responder — the exchanges the
// bridge keeps a table of ([Bridge.boundSessionExchanges]); past it the
// least recently active one ends. matter.js keeps at most 30 non-closed
// exchanges per secure session (packages/protocol/src/protocol/ExchangeManager.ts:62,
// :587-604 at effbe2151); the retransmit table keeps the same bound per
// session ([secureExchangeLimit]). Review II, R2-P6-bound-0307.
const maxExchangesPerSession = 30

// boundSessionExchanges ends the least recently active exchanges of
// sessionID, never keep — the one just opened — while the session holds
// more than [maxExchangesPerSession] open exchanges, the ones the peer opened
// for BDX and the ones this node opened. An ended
// exchange's Receive and Send return [ErrExchangeClosed].
func (b *Bridge) boundSessionExchanges(sessionID datatype.SessionID, keep *initiatedSecureExchange) {
	for {
		var (
			open   int
			oldest *initiatedSecureExchange
		)
		for ex := range b.bdx.onSession(sessionID) {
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
// session having closed: a pending Receive and every
// later Send return [ErrExchangeClosed], and a later session given the same
// id finds none of them (review II, R2-P6-sec-0302).
func (b *Bridge) endSessionExchanges(sessionID datatype.SessionID) {
	for ex := range b.bdx.onSession(sessionID) {
		ex.fail(errExchangeSessionGone)
	}
}

// failRespondedExchange ends the BDX exchange the peer opened on
// (sessionID, exchangeID) because a message it sent was given up: its
// responder's Receive returns at once instead of at the transfer's idle
// timeout, as one this node opened does ([Bridge.handleInitiatedPeerLoss]);
// review II, R2-P6-bound-0307.
func (b *Bridge) failRespondedExchange(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) {
	if ex, ok := b.bdx.exchanges.Load(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID}); ok {
		ex.fail(mrp.ErrMaxRetransmissionsReached)
	}
}

// goResponder runs fn, one exchange's responder, on a goroutine the
// bridge owns: Stop waits for it after the handler context's cancel.
func (b *Bridge) goResponder(fn func()) {
	b.bdx.mu.Lock()
	b.bdx.active++
	b.bdx.mu.Unlock()
	go func() {
		defer func() {
			b.bdx.mu.Lock()
			b.bdx.active--
			if b.bdx.active == 0 {
				b.bdx.idle.Broadcast()
			}
			b.bdx.mu.Unlock()
		}()
		fn()
	}()
}

// waitBDXResponders waits, bounded by ctx, until no responder goroutine
// runs; it reports whether none does.
func (b *Bridge) waitBDXResponders(ctx context.Context) bool {
	idle := make(chan struct{})
	go func() {
		b.bdx.mu.Lock()
		if b.bdx.idle.L == nil {
			b.bdx.idle.L = &b.bdx.mu
		}
		for b.bdx.active > 0 {
			b.bdx.idle.Wait()
		}
		b.bdx.mu.Unlock()
		close(idle)
	}()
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
// effbe2151 for a protocol without a handler (a message that requires an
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
	// is not this message's; the message is that session's (R2-P6-sec-0302).
	if ex, ok := b.bdx.exchanges.Load(key); ok && ex.boundTo(sess, live) {
		turn := make(chan struct{})
		switch {
		case ex.enqueue(msg, turn):
			ex.awaitTurn(turn)
		case !ex.ended():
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
		// any session; R2-P6-sec-0302).
		return false
	}
	peer, ok := b.bdxPeer(hdr.SessionID)
	if !ok {
		return false
	}
	ex := &initiatedSecureExchange{
		b: b, sessionID: hdr.SessionID, addr: b.currentPeerAddr(hdr.SessionID, nil), exchangeID: proto.ExchangeID, session: sess,
		createdAt: b.clk().Now(), responder: true, in: make(chan receivedMessage, 16), done: make(chan struct{}),
	}
	turn := make(chan struct{})
	ex.begins(turn) // the *Init, which the responder gets with the exchange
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
	ex.awaitTurn(turn)
	return true
}

// responderTurnBound is the longest a session's next message waits for the
// BDX responder to finish with the previous one ([initiatedSecureExchange.awaitTurn]).
const responderTurnBound = 2 * time.Second

// receivedMessage is a message on its way to an exchange's Receive. turn, on an
// exchange the peer opened, is closed once the reader is through with it.
type receivedMessage struct {
	bdx.Message
	turn chan struct{}
}

// awaitTurn waits until the responder is through with the message turn is of, the
// exchange ended, or [responderTurnBound] passed.
//
// It keeps a session's messages in order across the responder's goroutine:
// matter.js handles a BDX message on its event loop, where the flow runs to its
// next await before the session's next message is looked at. So an OTA requestor's
// BlockAckEof completes the transfer — WaitForApply — before its
// ApplyUpdateRequest, sent right after on the same session, is handled
// (OtaSoftwareUpdateProviderServer.ts:286, :423-430, and :338-347, at
// effbe2151). The session order (transport/udp
// ServeOrdered, message.SessionOrderKey) and the flow's finish at the
// BlockAckEof's arrival (bdx.ReceiveNotifier) now carry that guarantee for
// BDX; the turn remains for the order of the responder's own replies.
func (e *initiatedSecureExchange) awaitTurn(turn <-chan struct{}) {
	bound := e.b.clk().NewTimer(responderTurnBound)
	defer bound.Stop()
	select {
	case <-turn:
	case <-e.done:
	case <-bound.C():
	}
}

// begins makes turn the message the reader works on.
func (e *initiatedSecureExchange) begins(turn chan struct{}) { e.reading.Store(&turn) }

// through ends the turn of the message the reader worked on: it waits for the
// next one, or, in a Send, for the peer.
func (e *initiatedSecureExchange) through() {
	if turn := e.reading.Swap(nil); turn != nil && *turn != nil {
		close(*turn)
	}
}

// bdxPeer resolves the peer of a secure session: its node id and the
// fabric the session runs on (matter.js exchange.session.peerAddress,
// BdxProtocol.ts:187).
func (b *Bridge) bdxPeer(sessionID datatype.SessionID) (bdx.Peer, bool) {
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
	peer := bdx.Peer{NodeID: sess.PeerNodeID(), SessionID: sessionID}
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
