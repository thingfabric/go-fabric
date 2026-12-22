// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/sessionturn"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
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

// bdxRouting is the attached responder and the exchanges peers opened on
// it, keyed by session and exchange id.
type bdxRouting struct {
	// mu guards responder and active.
	mu        sync.RWMutex
	responder BDXResponder
	exchanges sync.Map // secureExchangeKey → *initiatedSecureExchange (responder role)
	// active counts the responder goroutines running an exchange; idle,
	// on mu, signals it reached zero, which Stop waits for
	// (waitBDXResponders).
	active int
	idle   sync.Cond
	// activity numbers the messages of every secure exchange in the order
	// they pass ([initiatedSecureExchange.touch]).
	activity atomic.Uint64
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
// more than [maxExchangesPerSession] open exchanges in the two tables
// (peer-opened BDX exchanges and the ones this node opened). An ended
// exchange's Receive and Send return [ErrExchangeClosed].
func (b *Bridge) boundSessionExchanges(sessionID datatype.SessionID, keep *initiatedSecureExchange) {
	for {
		var (
			open   int
			oldest *initiatedSecureExchange
		)
		visit := func(k, v any) bool {
			key, ok := k.(secureExchangeKey)
			ex, isEx := v.(*initiatedSecureExchange)
			if !ok || !isEx || key.sessionID != sessionID || ex.ended() {
				return true
			}
			open++
			if ex != keep && (oldest == nil || ex.lastActive.Load() < oldest.lastActive.Load()) {
				oldest = ex
			}
			return true
		}
		b.bdx.exchanges.Range(visit)
		b.resumption.initiated.Range(visit)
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

// endSessionExchanges ends every exchange of the secure session sessionID
// in the two tables, the session having closed: a pending Receive and every
// later Send return [ErrExchangeClosed], and a later session given the same
// id finds none of them (review II, R2-P6-sec-0302).
func (b *Bridge) endSessionExchanges(sessionID datatype.SessionID) {
	var gone []*initiatedSecureExchange
	visit := func(k, v any) bool {
		if key, ok := k.(secureExchangeKey); ok && key.sessionID == sessionID {
			if ex, ok := v.(*initiatedSecureExchange); ok {
				gone = append(gone, ex)
			}
		}
		return true
	}
	b.bdx.exchanges.Range(visit)
	b.resumption.initiated.Range(visit)
	for _, ex := range gone {
		ex.fail(errExchangeSessionGone)
	}
}

// failRespondedExchange ends the BDX exchange the peer opened on
// (sessionID, exchangeID) because a message it sent was given up: its
// responder's Receive returns at once instead of at the transfer's idle
// timeout, as one this node opened does ([Bridge.handleInitiatedPeerLoss]);
// review II, R2-P6-bound-0307.
func (b *Bridge) failRespondedExchange(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) {
	if raw, ok := b.bdx.exchanges.Load(secureExchangeKey{sessionID: sessionID, exchangeID: exchangeID}); ok {
		if ex, ok := raw.(*initiatedSecureExchange); ok {
			ex.fail(mrp.ErrMaxRetransmissionsReached)
		}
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
	key := secureExchangeKey{sessionID: hdr.SessionID, exchangeID: proto.ExchangeID}
	msg := bdx.Message{ProtocolID: proto.ProtocolID, Opcode: proto.Opcode, Payload: append([]byte(nil), payload...)}
	sess, live := b.sessionNow(hdr.SessionID)
	if raw, ok := b.bdx.exchanges.Load(key); ok {
		// An exchange of a session that closed, whose id names another
		// session now, ends here; the message is that session's
		// (R2-P6-sec-0302).
		if ex, ok := raw.(*initiatedSecureExchange); ok && ex.boundTo(sess, live) {
			k := ex.turn.deliver()
			switch {
			case ex.enqueue(msg):
				ex.turn.await(k, ex.done)
			case !ex.ended():
				b.logger.DebugContext(ctx, "matter.exchange.bdx.overflow",
					slog.Int("session_id", int(hdr.SessionID)), slog.Int("exchange_id", int(proto.ExchangeID)))
			}
			return true
		}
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
		createdAt: b.clk().Now(), responder: true, turn: newResponderTurn(b.clk()), in: make(chan bdx.Message, 16), done: make(chan struct{}),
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
	// The *Init is message 0: the responder has answered it once it waits
	// for the next.
	ex.turn.await(0, ex.done)
	return true
}

// responderTurnBound is the longest a session's next message waits for the
// BDX responder to finish with the previous one ([responderTurn]).
const responderTurnBound = 2 * time.Second

// responderTurn keeps a session's messages in order across the responder's
// goroutine. matter.js handles a BDX message on its event loop: the flow
// resumes on it and runs to its next await before the session's next
// message is looked at (ExchangeManager #receiveMessage, the flow's
// `await this.messenger.read…`). So an OTA requestor's BlockAckEof
// completes the transfer — WaitForApply — before its ApplyUpdateRequest,
// sent right after on the same session, is handled
// (OtaSoftwareUpdateProviderServer.ts:286, :423-430, and :338-347, at
// effbe2151). Here the responder runs on a goroutine of its own; the dispatch
// of a message to it waits, bounded, until the responder has taken it and is
// waiting for the next one or has finished. The session order (transport/udp
// ServeOrdered, message.SessionOrderKey) and the flow's finish at the
// BlockAckEof's arrival (bdx.ReceiveNotifier) now carry that guarantee for
// BDX; the turn remains for the order of the responder's own replies.
type responderTurn struct {
	// mu guards changed, delivered, idleAt and taken.
	mu        sync.Mutex
	delivered int64
	taken     int64
	// idleAt is how many messages the responder had taken when it last
	// waited for one; -1 before it first waited.
	idleAt  int64
	changed chan struct{}
	// clock bounds await.
	clock clock.Clock
}

func newResponderTurn(clk clock.Clock) *responderTurn {
	return &responderTurn{idleAt: -1, changed: make(chan struct{}), clock: clock.Or(clk)}
}

// waiting records that the responder waits for its next message, having
// taken all it took.
func (t *responderTurn) waiting() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.idleAt = t.taken
	close(t.changed)
	t.changed = make(chan struct{})
	t.mu.Unlock()
}

// took records that the responder took a message.
func (t *responderTurn) took() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.taken++
	t.mu.Unlock()
}

// deliver numbers the next message handed to the responder; the first,
// handed over with the exchange, is message 0.
func (t *responderTurn) deliver() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.delivered++
	return t.delivered
}

// await waits until the responder took message k and waits again, the
// exchange ended, or [responderTurnBound] passed.
func (t *responderTurn) await(k int64, done <-chan struct{}) {
	timer := t.clock.NewTimer(responderTurnBound)
	defer timer.Stop()
	for {
		t.mu.Lock()
		reached, ch := t.idleAt >= k, t.changed
		t.mu.Unlock()
		if reached {
			return
		}
		select {
		case <-ch:
		case <-done:
			return
		case <-timer.C():
			return
		}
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
