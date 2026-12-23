// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Parts of this file are ported from matter.js:
//   - packages/protocol/src/protocol/MessageExchange.ts: two error texts.

// outboundReliableTracker holds the reliable messages the bridge sent that
// wait for their acknowledgement, sends them again on the MRP schedule and
// gives them up. It is independent of [mrp.AckTracker], which goes in the
// opposite direction: the acknowledgements this node owes.
//
// An acknowledgement names a message by its counter (Matter §4.12.3), which is
// unique within a session only — two sessions each seed theirs from an
// independent random (Matter §4.6.1.1) — so every lookup names the session
// too, as matter.js's exchanges are kept per session
// (packages/protocol/src/protocol/ExchangeManager.ts:400 at effbe2151).
type outboundReliableTracker struct {
	cfg outboundConfig
	// mu guards what follows; it is not held while Tick sends.
	mu sync.Mutex
	// bySession holds the messages, per session the one tracked first in
	// front; the handshakes' are under the unsecured session's id 0. A session
	// has at most [secureExchangeLimit] of them, the unsecured one
	// [unsecuredEntryLimit], so a lookup walks a short list and no index has to
	// be kept beside it.
	bySession map[datatype.SessionID][]*outboundEntry
	// abandoned remembers, for a secure session, the messages [Tick] gave
	// up on, each until the instant it may be forgotten: a caller that
	// learns a message's counter only after the send — the subscription
	// reporter, which stores the report's record then — can still tell an
	// abandoned message from an acknowledged one ([Abandoned]). An entry
	// is kept for as long again as its message was pending: the message's
	// own retransmission schedule bounds the window it covers.
	abandoned map[outboundKey]time.Time
	// rtt holds the recent first-try round-trips for diagnostics.
	rtt mrpRTTWindow
}

// outboundConfig is what a tracker asks of the bridge and tells it. The
// functions may be nil; none is called with the tracker's mutex held but
// baseInterval and fixedBackoff, which must not call the tracker.
type outboundConfig struct {
	// clock stamps sentWall for the round-trip diagnostic.
	clock clock.Clock
	// baseInterval resolves the peer-appropriate MRP base interval
	// for the session (peer-advertised active/idle interval selected
	// by peer activity — matter.js MRP.ts:181 at effbe2151). nil, or a
	// session the resolver does not know, falls back to the spec idle
	// default.
	baseInterval func(sessionID datatype.SessionID, now time.Time) time.Duration
	// fixedBackoff pads every wait after the exponential
	// backoff, unamplified: an ICD's fast-poll interval (matter.js
	// MRP.ts:134-139 fixedBackoff, :188; SessionManager
	// localFixedMrpBackoff, set by IcdManagementServer.ts:257). Zero for a
	// node that is no ICD.
	fixedBackoff func() time.Duration
	// tracked follows a message's place in the table: the bridge's idle pump
	// has work ([Bridge.wakeAckPump]).
	tracked func()
	// evicted is told of a message that lost its place at its session's bound.
	// The tracker reports it itself, so no call site can track at a full table
	// unnoticed.
	evicted func(outboundMessage)
}

// outboundKey names a message: its counter within its session.
type outboundKey struct {
	sessionID datatype.SessionID
	counter   datatype.MessageCounter
}

// outboundMessage is a reliable message this node sent.
type outboundMessage struct {
	// exchange is the exchange the message went out on. Exchange ids are the
	// initiator's, so one this node opened and one the peer opened that share
	// an id are two exchanges (review II, phase 7, R2-P7-req-03). On the
	// unsecured session, id 0, the initiator's node id takes the place of the
	// role ([HandshakeKey]).
	exchange  mrp.ExchangeKey
	initiator datatype.NodeID
	counter   datatype.MessageCounter
	// datagram is the encoded message; the tracker keeps a copy.
	datagram []byte
	dest     peerRoute
	// margin joins the base interval of every (re)transmission, so the
	// backoff amplifies it: the exchange's additional MRP delay (matter.js
	// MessageExchange.ts:1281-1284 #sendAdditionalDelay, MRP.ts:162-190
	// retransmissionIntervalOf at effbe2151, `additionalDelay`). Zero for every
	// exchange but a BDX responder's that set one.
	margin time.Duration
	// peer, when set, resolves the base interval of a handshake message from
	// the peer's own session parameters and its activity instead of the
	// session resolver, which knows no unsecured session; without it such a
	// message is paced by the idle default.
	peer *handshakePeerTiming
	// installed is the secure session a reply's handshake installed before the
	// peer acknowledged the reply (a Sigma2_Resume), zero for none: [Tick]
	// reports it with the entry's give-up, and the bridge closes it
	// ([Bridge.closeUnacknowledgedResume]).
	installed datatype.SessionID
	// kick is what the liveness kick reads of the message's exchange
	// ([outboundReliableTracker.kickForLiveness]); nil for a message that is
	// never kicked.
	kick *exchangeKick
}

// handshakeMessage is a message of the handshake hk.
func handshakeMessage(hk HandshakeKey, counter datatype.MessageCounter, datagram []byte, dest peerRoute, peer *handshakePeerTiming) outboundMessage {
	return outboundMessage{
		exchange: mrp.ExchangeKey{ExchangeID: hk.ExchangeID}, initiator: hk.InitiatorNodeID,
		counter: counter, datagram: datagram, dest: dest, peer: peer,
	}
}

func (m *outboundMessage) key() outboundKey {
	return outboundKey{m.exchange.SessionID, m.counter}
}

// of reports whether the message is one of the handshake hk.
func (m *outboundMessage) of(hk HandshakeKey) bool {
	return m.exchange.SessionID == 0 && m.exchange.ExchangeID == hk.ExchangeID && m.initiator == hk.InitiatorNodeID
}

// outboundEntry is a message that waits for its acknowledgement and its
// retransmit schedule.
type outboundEntry struct {
	outboundMessage
	retries    int
	nextSendAt time.Time
	// trackedAt is when the entry was tracked, on the schedule's clock; an
	// unsecured-session entry is dropped [unsecuredEntryLifetime] after it.
	trackedAt time.Time
	// sentWall is the tracker's clock reading when the datagram first
	// left, used only to report the peer's round-trip in diagnostics. It is
	// deliberately NOT the injected `now` the retransmit schedule runs on:
	// that is a test seam and may be a fixed instant, which would make
	// every reported round-trip zero. Nothing in the MRP state machine
	// reads this field.
	sentWall time.Time
	// sentAt is the instant of the last transmission on the schedule's
	// clock (zero until the first send went out), interval the wait armed
	// at it, and inFlight marks a transmission under way — a kickable
	// message's first until [outboundReliableTracker.markSent], a
	// retransmission until its send returned.
	sentAt   time.Time
	interval time.Duration
	inFlight bool
	// freed, once a sender waits for the exchange, is closed when the entry
	// goes, by its acknowledgement or otherwise
	// ([outboundReliableTracker.waitExchangeFree]).
	freed chan struct{}
}

// exchangeKick is what the liveness kick reads of the exchange a tracked
// message belongs to: whether its protocol is BDX, the acknowledgement the
// message carries, and whether the exchange ended.
type exchangeKick struct {
	bdx        bool
	hasAck     bool
	ackCounter datatype.MessageCounter
	ended      func() bool
}

// bdxMaxRetransmissionInterval is the retransmission interval that still
// fits every transmission of a BDX message inside the 30 s after which its
// receiver gives the transfer up: that budget over
// the four waits between five transmissions, less 100 ms for the last one
// to arrive — 7.4 s.
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:63-78 at effbe2151
// (BDX_PEER_RESPONSE_BUDGET, BDX_RESPONSE_BUDGET_MARGIN, BDX_MAX_RETRANSMISSION_INTERVAL).
const bdxMaxRetransmissionInterval = 30*time.Second/mrp.MaxRetransmissions - 100*time.Millisecond

// capBDXWait caps d, the wait armed after a transmission, at
// [bdxMaxRetransmissionInterval] for a message of a BDX exchange — every
// wait, the first and each retransmission's, in either role, below the
// peer's idle interval too; any other message's wait is d.
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:1296-1319 at effbe2151
// (#backOffFor: the BDX cap is taken after the fixed backoff is added).
func capBDXWait(kick *exchangeKick, d time.Duration) time.Duration {
	if kick != nil && kick.bdx {
		return min(d, bdxMaxRetransmissionInterval)
	}
	return d
}

// newOutboundReliableTracker returns a fresh, empty tracker.
// cfg.baseInterval may be nil — every send then uses the spec idle
// default as its base interval.
func newOutboundReliableTracker(cfg outboundConfig) *outboundReliableTracker {
	cfg.clock = clock.Or(cfg.clock)
	return &outboundReliableTracker{
		cfg:       cfg,
		bySession: make(map[datatype.SessionID][]*outboundEntry),
		abandoned: make(map[outboundKey]time.Time),
	}
}

// handshakePeerTiming is what the responder knows about the initiator's
// MRP timing while a handshake runs on the unsecured session: the
// intervals the initiator stated in its PBKDFParamRequest / Sigma1
// (spec defaults for the fields it left out) and when it was last heard.
//
// Mirrors matter.js: the responder's UnsecuredSession is created with
// `setActiveTimestamp: !isInitiator` (packages/protocol/src/session/
// UnsecuredSession.ts:36), so the responder counts its peer active; its timing
// parameters are replaced by the initiator's (PaseServer.ts:160-163,
// CaseServer.ts:151-155 `session.timingParameters`; Session.ts:261-266 stores
// them), every received message refreshes the active timestamp
// (Session.ts:142-148 notifyActivity) and retransmissionIntervalOf picks
// activeInterval while the peer is active (MRP.ts:181, isPeerActive:
// Session.ts:150-152 at effbe2151).
type handshakePeerTiming struct {
	idle, active, threshold time.Duration
	// activeAt is when the request this reply answers was received.
	activeAt time.Time
}

// newHandshakePeerTiming resolves the initiator's intervals from params
// (nil when it stated none) with the spec defaults for each field it left
// out; rxAt is when its request arrived.
func newHandshakePeerTiming(params *sessionparams.Parameters, rxAt time.Time) *handshakePeerTiming {
	p := &handshakePeerTiming{
		idle:      mrp.SessionIdleIntervalDefault,
		active:    mrp.SessionActiveIntervalDefault,
		threshold: mrp.SessionActiveThresholdDefault,
		activeAt:  rxAt,
	}
	if params == nil {
		return p
	}
	if params.SessionIdleInterval != 0 {
		p.idle = time.Duration(params.SessionIdleInterval) * time.Millisecond
	}
	if params.SessionActiveInterval != 0 {
		p.active = time.Duration(params.SessionActiveInterval) * time.Millisecond
	}
	if params.SessionActiveThreshold != 0 {
		p.threshold = time.Duration(params.SessionActiveThreshold) * time.Millisecond
	}
	return p
}

// base is the MRP base interval for a (re)transmission at now: the active
// interval while the peer was heard within its active threshold, the idle
// interval after (matter.js MRP.ts:181, re-evaluated per transmission).
func (p *handshakePeerTiming) base(now time.Time) time.Duration {
	if now.Sub(p.activeAt) < p.threshold {
		return p.active
	}
	return p.idle
}

// waitLocked is how long m waits for its acknowledgement after its
// transmission number sent (0: the first) at now: the spec's backoff over the
// peer-appropriate base interval, asked anew for each transmission, as the peer
// may have gone idle since the last (Matter §4.12.2.1; matter.js
// packages/protocol/src/protocol/MRP.ts:162-190 at effbe2151).
func (t *outboundReliableTracker) waitLocked(m *outboundMessage, sent int, now time.Time) time.Duration {
	base := mrp.SessionIdleIntervalDefault
	if m.peer != nil {
		base = m.peer.base(now)
	} else if t.cfg.baseInterval != nil {
		if d := t.cfg.baseInterval(m.exchange.SessionID, now); d > 0 {
			base = d
		}
	}
	wait := mrp.BackoffDuration(base+m.margin, sent, rand.Float64)
	if t.cfg.fixedBackoff != nil {
		wait += t.cfg.fixedBackoff()
	}
	return capBDXWait(m.kick, wait)
}

// findLocked is the entry of the message counter of sessionID, nil for none.
func (t *outboundReliableTracker) findLocked(sessionID datatype.SessionID, counter datatype.MessageCounter) *outboundEntry {
	for _, p := range t.bySession[sessionID] {
		if p.counter == counter {
			return p
		}
	}
	return nil
}

// onExchangeLocked is the one message of a secure session's exchange that
// waits, nil for none.
func (t *outboundReliableTracker) onExchangeLocked(key mrp.ExchangeKey) *outboundEntry {
	if key.SessionID == 0 {
		return nil
	}
	for _, p := range t.bySession[key.SessionID] {
		if p.exchange == key {
			return p
		}
	}
	return nil
}

// ofHandshakeLocked is the entries of the handshake hk, in the order they were
// tracked.
func (t *outboundReliableTracker) ofHandshakeLocked(hk HandshakeKey) []*outboundEntry {
	var out []*outboundEntry
	for _, p := range t.bySession[0] {
		if p.of(hk) {
			out = append(out, p)
		}
	}
	return out
}

// heldLocked reports whether p still waits.
func (t *outboundReliableTracker) heldLocked(p *outboundEntry) bool {
	return slices.Contains(t.bySession[p.exchange.SessionID], p)
}

// dropLocked takes p out; every removal goes through it.
func (t *outboundReliableTracker) dropLocked(p *outboundEntry) {
	sid := p.exchange.SessionID
	i := slices.Index(t.bySession[sid], p)
	if i < 0 {
		return
	}
	if rest := slices.Delete(t.bySession[sid], i, i+1); len(rest) > 0 {
		t.bySession[sid] = rest
	} else {
		delete(t.bySession, sid)
	}
	if p.freed != nil {
		close(p.freed)
	}
}

// track records m, sent or about to be: an acknowledgement of its counter
// clears it, and until then [Tick] sends it again.
//
// A secure session's exchange has one message waiting at a time. While an
// earlier one does, track refuses m with [errExchangeAwaitsAck], tracking
// nothing, and the caller does not send it. Mirrors matter.js
// packages/protocol/src/protocol/MessageExchange.ts:715-719 at effbe2151
// (a send while #sentMessageToAck is set throws; review II, hs 4b). A handshake
// message is never refused. At its session's bound the message tracked first
// loses its place ([secureExchangeLimit], [unsecuredEntryLimit]).
func (t *outboundReliableTracker) track(m outboundMessage, now time.Time) error {
	m.datagram = slices.Clone(m.datagram)
	sid := m.exchange.SessionID
	limit := secureExchangeLimit
	if sid == 0 {
		limit = unsecuredEntryLimit
	}
	t.mu.Lock()
	if prev := t.onExchangeLocked(m.exchange); prev != nil && prev.counter != m.counter {
		t.mu.Unlock()
		return errExchangeAwaitsAck
	}
	if again := t.findLocked(sid, m.counter); again != nil {
		t.dropLocked(again) // a message tracked again takes a fresh place
	}
	delete(t.abandoned, m.key())
	var evicted []outboundMessage
	for len(t.bySession[sid]) >= limit {
		first := t.bySession[sid][0]
		t.dropLocked(first)
		evicted = append(evicted, first.outboundMessage)
	}
	wait := t.waitLocked(&m, 0, now)
	t.bySession[sid] = append(t.bySession[sid], &outboundEntry{
		outboundMessage: m,
		nextSendAt:      now.Add(wait),
		trackedAt:       now,
		sentWall:        t.cfg.clock.Now(),
		interval:        wait,
		inFlight:        m.kick != nil,
	})
	t.mu.Unlock()
	if t.cfg.evicted != nil {
		for _, gone := range evicted {
			t.cfg.evicted(gone)
		}
	}
	if t.cfg.tracked != nil {
		t.cfg.tracked() // after the unlock: the entry is in the table first
	}
	return nil
}

// markSent records the first transmission of the kickable message counter
// of sessionID as gone out at at, the instant its schedule was armed from:
// from now on a liveness kick may retransmit it. Mirrors matter.js
// packages/protocol/src/protocol/MessageExchange.ts:840-842 at effbe2151
// (#lastTransmissionAt once the first send resolved).
func (t *outboundReliableTracker) markSent(sessionID datatype.SessionID, counter datatype.MessageCounter, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.findLocked(sessionID, counter); p != nil && p.kick != nil && p.sentAt.IsZero() {
		p.sentAt, p.inFlight = at, false
	}
}

// kickForLiveness is the liveness kick on the secure session's exchange:
// when the peer sent dupCounter again —
// a duplicate requiring an acknowledgement — and [mrp.ShouldKickForLiveness]
// holds for the exchange's outstanding message, that message is
// retransmitted now through send, its acknowledgement of the duplicate
// with it, and its schedule restarts from now as a retransmission's would.
// active and threshold are the peer's active interval and threshold. It
// reports whether it retransmitted; a send that failed counts too, as
// matter.js's kick has replaced the standalone acknowledgement once it
// started the retransmission.
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:593-646 at effbe2151
// (#kickRetransmissionForLiveness),
// packages/protocol/src/protocol/MessageExchange.ts:956-1040 at effbe2151
// (#retransmitMessage: counted, stamped, re-armed after the send).
func (t *outboundReliableTracker) kickForLiveness(exchange mrp.ExchangeKey, dupCounter datatype.MessageCounter, now time.Time, active, threshold time.Duration, send func(peerRoute, []byte) error) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	p := t.onExchangeLocked(exchange)
	if p == nil || p.kick == nil {
		t.mu.Unlock()
		return false
	}
	k := mrp.LivenessKick{
		BDX:               p.kick.bdx,
		Closed:            p.kick.ended != nil && p.kick.ended(),
		Armed:             !p.inFlight,
		PendingAcks:       p.kick.hasAck,
		PendingAckCounter: p.kick.ackCounter,
		DuplicateCounter:  dupCounter,
		// matter.js's #isTransmissionBudgetSpent(retransmissions + 1)
		// against MAX_TRANSMISSIONS: the tracker gives up once
		// [mrp.MaxRetransmissions] retransmissions went out.
		NextBudgetSpent: p.retries >= mrp.MaxRetransmissions,
		Transmitted:     !p.sentAt.IsZero(),
		Elapsed:         now.Sub(p.sentAt),
		Interval:        p.interval,
		ActiveInterval:  active,
		ActiveThreshold: threshold,
		AdditionalDelay: p.margin,
	}
	if !mrp.ShouldKickForLiveness(k) {
		t.mu.Unlock()
		return false
	}
	t.resendLocked(p, now)
	dest, datagram := p.dest, p.datagram
	t.mu.Unlock()
	_ = send(dest, datagram)
	t.settled(p)
	return true
}

// resendLocked counts a retransmission of p at now and arms the wait after it.
// It is stamped before the send and under way until that returned, as matter.js
// does (packages/protocol/src/protocol/MessageExchange.ts:1012, :1029 at
// effbe2151), which the liveness kick reads.
func (t *outboundReliableTracker) resendLocked(p *outboundEntry, now time.Time) {
	p.retries++
	wait := t.waitLocked(&p.outboundMessage, p.retries, now)
	p.nextSendAt, p.interval, p.sentAt, p.inFlight = now.Add(wait), wait, now, true
}

// settled ends the transmission of p under way.
func (t *outboundReliableTracker) settled(p *outboundEntry) {
	t.mu.Lock()
	p.inFlight = false
	t.mu.Unlock()
}

// errExchangeAwaitsAck is [outboundReliableTracker.track]'s
// refusal: the exchange has a message that waits for its acknowledgement.
var errExchangeAwaitsAck = errors.New("bridge: outbound retransmit: the exchange's earlier message is not acknowledged yet")

// forgetInstalled drops sessionID from every unsecured entry that names it
// as installed: the session closed, and its id may be given to another
// before the entry is given up ([Bridge.purgeSessionState]).
func (t *outboundReliableTracker) forgetInstalled(sessionID datatype.SessionID) {
	if t == nil || sessionID == 0 {
		return
	}
	t.mu.Lock()
	for _, p := range t.bySession[0] {
		if p.installed == sessionID {
			p.installed = 0
		}
	}
	t.mu.Unlock()
}

// unsecuredEntryLimit is how many reliable messages the unsecured session
// holds for retransmission — the part of the table a peer fills without
// having authenticated: every PBKDFParamResponse, Pake2, Sigma2 and
// StatusReport of a handshake is one, paced by the intervals that peer
// stated, which neither reference clamps (matter.js
// packages/protocol/src/session/SessionIntervals.ts:52-53 at effbe2151; chip
// src/protocols/secure_channel/PairingSession.cpp:175-189 at 043d5633).
//
// The rule is this module's own (review II, owner decision 23): a message
// on the unsecured session is always sent and always tracked, and when the
// table is full the entry tracked first loses its place. That entry's
// datagram went out when it was tracked; it loses its retransmissions and
// nothing else.
//
// What a flood then costs: retransmissions. A peer that sends
// unsecuredEntryLimit handshake messages between a legitimate handshake's
// reply and that reply's acknowledgement evicts it; the handshake fails
// only if the reply's datagram is lost as well — the initiator's
// retransmission of its request is acknowledged as a duplicate and not
// answered a second time ([Bridge.dispatch]) — and then at the initiator's
// own timeout. What a flood cannot do: keep a reply from being sent, or
// make the table grow.
//
// Why 16: under eviction the size has to cover the handshakes of honest
// peers that wait for an acknowledgement at the same moment — one PASE
// (the single-active slot, [Bridge.claimPase]) and the CASE
// handshakes of the controllers that reconnect together — and nothing
// more: a flood evicts at any size a device would choose, so a larger
// table buys memory, not protection. An entry is one datagram and its
// schedule.
//
// Neither reference has the rule. matter.js has no table: the message
// awaiting its acknowledgement and its timer are fields of the exchange
// (packages/protocol/src/protocol/MessageExchange.ts:301 and :309 at
// effbe2151). connectedhomeip has a table for all sessions whose default
// size happens to be the same number (src/messaging/ReliableMessageMgr.h:267,
// src/lib/core/CHIPConfig.h:303-305 at 043d5633) and does not send a
// message that does not fit (src/messaging/ReliableMessageMgr.cpp:254-263,
// src/messaging/ExchangeMessageDispatch.cpp:63-64) — a bound it enforces
// only where its pools are static, which Linux and Darwin are not
// (src/lib/support/Pool.h:609-616,
// src/platform/Linux/SystemPlatformConfig.h:41). Refusing the newest
// message is what this module did first and gave up: any node on the link
// could then stop every handshake with sixteen Sigma1 a minute (review II,
// R2-P0-rv-A01).
const unsecuredEntryLimit = 16

// unsecuredEntryLifetime is how long a message on the unsecured session may
// wait for its acknowledgement. An entry normally ends sooner — with its
// acknowledgement, when its handshake moves past it or is ended from outside
// ([outboundReliableTracker.abandonUnsecuredExchange]), or at the end of its
// PASE claim ([Bridge.dropExpiredPaseReplies]) — but three kinds
// are bounded by no handshake timeout: the StatusReport that ends a
// handshake, which is retransmitted after the handshake is over and paced
// by the intervals the peer stated (clamped to an hour,
// [sessionparams.MaxUnauthenticatedInterval], where they are adopted —
// [handshakePeerTimingOf]); a CASE reply the table evicted, whose
// handshake's record then ends at a deadline counted from this lifetime
// ([Bridge.sigma1BeganHandshake], [Bridge.sigma3Handled]); and a reply a
// failing message left unacknowledged (owner decision 173). The value is [pasePairingTimeout]'s — matter.js's
// PASE_PAIRING_TIMEOUT (packages/protocol/src/session/pase/PaseServer.ts:35
// at effbe2151) — applied to every message of the unsecured session; the
// rule itself is this module's own.
const unsecuredEntryLifetime = 60 * time.Second

// secureExchangeLimit bounds the exchanges of one secure session that have
// a message waiting for its acknowledgement, and each exchange has one
// such message ([outboundReliableTracker.track]): a message of a new exchange
// past the limit takes the place of the exchange tracked least recently. The
// message that loses its place
// loses its retransmissions, nothing else — the rule session 0 has
// ([unsecuredEntryLimit]). Without it a peer that holds a session and
// never acknowledges adds an entry per request, each paced by the
// intervals it stated (up to a uint32 of milliseconds), for as long as the
// session lives, in memory of the whole node (review II, R2-P6-bound-0303).
//
// The number is matter.js's: at most 30 non-closed exchanges per secure
// session, the least recently active closed beyond it
// (packages/protocol/src/protocol/ExchangeManager.ts:62, :587-604 at
// effbe2151), the bound [maxExchangesPerSession] keeps on the bridge's
// exchange tables too.
const secureExchangeLimit = 30

// errUnsecuredEntryExpired is [outboundReliableTracker.Tick]'s report
// of an unsecured-session entry dropped after
// [unsecuredEntryLifetime].
var errUnsecuredEntryExpired = errors.New("bridge: outbound retransmit: the handshake's time is over")

// holdsUnsecuredExchange reports whether a message of the handshake hk
// on the unsecured session still waits for its acknowledgement.
func (t *outboundReliableTracker) holdsUnsecuredExchange(hk HandshakeKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.ofHandshakeLocked(hk)) > 0
}

// errPreviousAckMissing is the receive path's refusal of a message that
// carries no acknowledgement while this node's message of its exchange
// waits for one ([Bridge.refuseUnacknowledging]).
var errPreviousAckMissing = errors.New("bridge: previous message ack is missing")

// errIncorrectAck is the receive path's refusal of a message whose
// acknowledgement names another counter than this node's outstanding
// message of its exchange ([Bridge.refuseUnacknowledging]).
var errIncorrectAck = errors.New("bridge: incorrect ack received")

// outstandingOn is the counters of this node's messages on the exchange a
// received message names that wait for their acknowledgement — none when
// the exchange holds none. On a secure session the exchange
// holds at most one message ([outboundReliableTracker.track]). On the unsecured
// session it is the handshake the message names ([HandshakeKey]), whose
// messages are tracked without that bound. In ordered dispatch it holds
// one there too — every reply answers a message that passed the receive
// rules and so acknowledged the waiting one — and the rule is matter.js's
// exactly; more than one only when two dispatches of a handshake overlap,
// where matter.js, with one outstanding message per exchange, has no state
// to compare with, and an acknowledgement of either is taken.
func (b *Bridge) outstandingOn(rx inbound) []datatype.MessageCounter {
	b.mu.RLock()
	tracker := b.outboundReliable
	b.mu.RUnlock()
	if tracker == nil {
		return nil
	}
	if rx.hdr.SessionID == 0 {
		return tracker.pendingOnHandshake(handshakeKeyOf(rx.hdr, rx.proto.ExchangeID))
	}
	if c, ok := tracker.pendingOnExchange(rx.exchange()); ok {
		return []datatype.MessageCounter{c}
	}
	return nil
}

// pendingOnExchange is the counter of the message this node sent on the
// secure session's exchange that still waits for its acknowledgement.
func (t *outboundReliableTracker) pendingOnExchange(exchange mrp.ExchangeKey) (datatype.MessageCounter, bool) {
	if t == nil {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.onExchangeLocked(exchange)
	if p == nil {
		return 0, false
	}
	return p.counter, true
}

// pendingOnSession reports whether a message this node sent on the secure
// session still waits for its acknowledgement — an entry of the session in
// the retransmit table, whatever its exchange or role.
func (t *outboundReliableTracker) pendingOnSession(sessionID datatype.SessionID) bool {
	if t == nil || sessionID == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.bySession[sessionID]) > 0
}

// pendingOnHandshake is the counters of the messages of the handshake hk on
// the unsecured session that still wait for their acknowledgement, in the
// order they were tracked.
func (t *outboundReliableTracker) pendingOnHandshake(hk HandshakeKey) []datatype.MessageCounter {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []datatype.MessageCounter
	for _, p := range t.ofHandshakeLocked(hk) {
		out = append(out, p.counter)
	}
	return out
}

// waitExchangeFree waits until the secure session's exchange holds no
// message of this node that waits for its acknowledgement: the
// message was acknowledged, or dropped with its session or by an
// eviction. A message it waited on that was given up ends the wait with
// [mrp.ErrMaxRetransmissionsReached] — [Tick] records the give-up in
// abandoned in the lock section that drops the entry — and done closing
// ends it with errExchangeEnded, before or after a wake; ctx ending, with
// ctx's error. blocked, when set, is called once before the first wait —
// never when the exchange is free at once.
func (t *outboundReliableTracker) waitExchangeFree(ctx context.Context, exchange mrp.ExchangeKey, done <-chan struct{}, blocked func()) error {
	told := false
	var waited []outboundKey
	for {
		t.mu.Lock()
		for _, k := range waited {
			if _, given := t.abandoned[k]; given {
				t.mu.Unlock()
				return mrp.ErrMaxRetransmissionsReached
			}
		}
		p := t.onExchangeLocked(exchange)
		if p == nil {
			t.mu.Unlock()
			select {
			case <-done:
				return errExchangeEnded
			default:
			}
			return nil
		}
		waited = append(waited, p.key())
		if p.freed == nil {
			p.freed = make(chan struct{})
		}
		freed := p.freed
		t.mu.Unlock()
		if !told && blocked != nil {
			told = true
			blocked()
		}
		select {
		case <-freed:
		case <-done:
			return errExchangeEnded
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// errExchangeEnded is [outboundReliableTracker.waitExchangeFree]'s report
// that the exchange ended while its sender waited.
var errExchangeEnded = errors.New("bridge: the exchange ended while its message waited for an acknowledgement")

// Untrack drops a tracked message whose send then failed: there is
// nothing on the wire to retransmit or to wait for.
func (t *outboundReliableTracker) Untrack(sessionID datatype.SessionID, counter datatype.MessageCounter) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.findLocked(sessionID, counter); p != nil {
		t.dropLocked(p)
	}
}

// abandonUnsecuredExchange drops every entry of the unsecured session of the
// handshake hk — its initiator and its exchange — that still waits for its
// acknowledgement. It returns the number of entries cleared, and the secure
// sessions their handshake installed before the peer acknowledged them.
//
// Called when the handshake moves past what it sent (the peer's next
// message arrived: a Sigma2 still retransmitted after Sigma3 is wasted at
// best, and Apple iOS drops it with "Dropping message without piggyback ack
// when we are waiting for an ack") — before the report of a completed
// handshake is sent, so that report stays tracked — and when the handshake
// is ended from outside while it waits for the peer: its responder was
// reaped or evicted, its handler was replaced or is gone. connectedhomeip
// aborts the exchange of a pairing session that is cleared while it still
// waits for a response, and clears its retransmission entry with it
// (src/messaging/ExchangeHolder.h:133-139, src/messaging/ExchangeContext.cpp:277-287
// and :241-246 at 043d5633, `Abort` → `DoClose(true)` →
// `ClearRetransTable(this)`). A handshake that fails on a message does not
// call it: what it sent goes on being retransmitted
// ([Bridge.sendHandshakeFailureReport], owner decision 173). At a
// timeout the references differ. matter.js's PASE pairing timer closes the
// exchange with a TimeoutError, and a close with a cause stops the
// retransmission timer at once
// (packages/protocol/src/session/pase/PaseServer.ts:129-138;
// packages/protocol/src/protocol/MessageExchange.ts:1187-1190, :1229 at
// effbe2151); a pairing that fails on a message is closed without a cause
// (PaseServer.ts:215-229) and keeps its unacknowledged message. This module
// follows it ([Bridge.dropExpiredPaseReplies]). connectedhomeip's response
// timeout clears the response-expected flag before the pairing session is
// cleared, so the exchange is closed, not aborted, and keeps its entry
// (ExchangeContext.cpp:470-475, :499-509, :261-270).
//
// Session 0 only, and that initiator's only: exchange ids are the
// initiator's choice, so an entry of a secure session whose peer happened
// to pick the same id stays, and so does one of another initiator's
// handshake on the same exchange id (matter.js keeps each initiator's
// exchanges in its own unsecured session, ExchangeManager.ts:307-311 and
// :400 at effbe2151).
func (t *outboundReliableTracker) abandonUnsecuredExchange(hk HandshakeKey) (cleared int, installed []datatype.SessionID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range t.ofHandshakeLocked(hk) {
		if p.installed != 0 {
			installed = append(installed, p.installed)
		}
		t.dropLocked(p)
		cleared++
	}
	return cleared, installed
}

// dropUnsecuredTrackedBy drops the entries of the handshake hk that were
// tracked no later than end, and returns their number. A later one on the
// same initiator and exchange is another handshake's.
func (t *outboundReliableTracker) dropUnsecuredTrackedBy(hk HandshakeKey, end time.Time) (dropped int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range t.ofHandshakeLocked(hk) {
		if !p.trackedAt.After(end) {
			t.dropLocked(p)
			dropped++
		}
	}
	return dropped
}

// tracksUnsecuredBy reports whether dropUnsecuredTrackedBy has an entry to
// drop.
func (t *outboundReliableTracker) tracksUnsecuredBy(hk HandshakeKey, end time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.ContainsFunc(t.ofHandshakeLocked(hk), func(p *outboundEntry) bool { return !p.trackedAt.After(end) })
}

// DropSession drops every entry of the secure session sessionID — the
// session closed, so nothing it sent is retransmitted or acknowledged any
// more. It returns the number of entries dropped. Session 0 (the unsecured session) is left alone: its entries
// belong to handshakes, which end on their own clock. matter.js stops
// retransmitting when the send fails with SessionClosedError
// (MessageExchange.ts:1030-1036 at effbe2151, the lines
// [outboundReliableTracker.Tick] cites); review II,
// R2-P2-sess-06.
func (t *outboundReliableTracker) DropSession(sessionID datatype.SessionID) int {
	if t == nil || sessionID == 0 {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	open := slices.Clone(t.bySession[sessionID])
	for _, p := range open {
		t.dropLocked(p)
	}
	for key := range t.abandoned {
		if key.sessionID == sessionID {
			delete(t.abandoned, key)
		}
	}
	return len(open)
}

// AckOnExchange is the acknowledgement of acked received on the secure
// session's exchange: it clears the message when it is this exchange's, and
// reports whether it did. An acknowledgement that names another exchange's
// message clears nothing there, and one of a message already cleared — the
// answer to a retransmission — nothing at all. Mirrors matter.js
// packages/protocol/src/protocol/MessageExchange.ts:534-555 at effbe2151:
// the acknowledgement is evaluated inside the exchange only, against the
// one message it sent that still awaits its acknowledgement (review II,
// phase 7, decision 278).
func (t *outboundReliableTracker) AckOnExchange(exchange mrp.ExchangeKey, acked datatype.MessageCounter) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.onExchangeLocked(exchange)
	if p == nil || p.counter != acked {
		return false
	}
	t.acknowledgedLocked(p)
	return true
}

// AckUnsecured is the acknowledgement of acked on the unsecured session:
// it clears the message only for the handshake hk it
// arrived on — its initiator and its exchange. Message counters on the
// unsecured session are one sequence for every handshake
// ([Bridge.nextUnsecuredCounter]), so the counter alone names no
// handshake. matter.js acts on an acknowledgement inside the exchange of
// the unsecured session the message names
// (packages/protocol/src/protocol/ExchangeManager.ts:305-311 and :397-400,
// MessageExchange.ts:534-550 at effbe2151); an acknowledgement of another
// handshake's counter is stray there and is here.
func (t *outboundReliableTracker) AckUnsecured(hk HandshakeKey, acked datatype.MessageCounter) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.findLocked(0, acked)
	if p == nil || !p.of(hk) {
		return false
	}
	t.acknowledgedLocked(p)
	return true
}

// acknowledgedLocked ends p with its acknowledgement and times the peer by it.
//
// Only a first-try datagram yields a usable round-trip. After a
// retransmit there is no way to tell whether the ACK answers the original
// or the resend, so timing it from the first send overstates the peer's
// latency by whole backoff intervals — Karn's algorithm, and the same
// reason MRP itself never adapts its interval from a retransmitted
// exchange.
func (t *outboundReliableTracker) acknowledgedLocked(p *outboundEntry) {
	t.dropLocked(p)
	if p.retries == 0 && !p.sentWall.IsZero() {
		t.rtt.record(clock.Since(t.cfg.clock, p.sentWall))
	}
}

// RTTStats summarises the recent first-try round-trips to Matter controllers.
// Safe on a nil tracker (Matter disabled), which reports an empty summary.
func (t *outboundReliableTracker) RTTStats() MRPRTTStats {
	if t == nil {
		return MRPRTTStats{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.rtt.stats()
}

// Abandoned reports whether [Tick] gave up on the message (sessionID,
// counter) of a secure session: it ran out of retransmissions without an
// acknowledgement. A message that is still pending, was acknowledged, was
// never tracked, or was abandoned so long ago that the tracker forgot it
// ([outboundReliableTracker.abandoned]) is not.
func (t *outboundReliableTracker) Abandoned(sessionID datatype.SessionID, counter datatype.MessageCounter) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.abandoned[outboundKey{sessionID, counter}]
	return ok
}

// outboundTickResult is what one Tick did with a message. A nil Err is a
// retransmission; [mrp.ErrMaxRetransmissionsReached] a message given up,
// [errUnsecuredEntryExpired] one dropped, any other a send that failed.
type outboundTickResult struct {
	outboundMessage
	Err error
	// LastInterval is, for a message given up, the interval its last
	// retransmission waited; zero otherwise. A CASE responder deducts it
	// from its final wait ([Bridge.unsecuredReplyGivenUp]).
	LastInterval time.Duration
}

// nextDue is when [outboundReliableTracker.Tick] has an entry to send again
// or to drop; false without one. What it only forgets (abandoned) waits for
// the next entry.
func (t *outboundReliableTracker) nextDue() (at time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for sid, open := range t.bySession {
		for _, p := range open {
			due := p.nextSendAt
			if end := p.trackedAt.Add(unsecuredEntryLifetime); sid == 0 && end.Before(due) {
				due = end
			}
			if !ok || due.Before(at) {
				at, ok = due, true
			}
		}
	}
	return at, ok
}

// Tick walks every entry whose nextSendAt has elapsed: re-sends via
// `send` (typically `listener.Send`), schedules the next attempt with
// exponential backoff, and gives up after [mrp.MaxRetransmissions].
// Abandoned entries are removed and reported with
// [mrp.ErrMaxRetransmissionsReached] so the caller can drop the
// associated subscription / state.
//
// The due entries are taken and rescheduled under the tracker's lock and
// `send` is called after it is released (ADR 0026 P6): an Ack arriving
// meanwhile removes its entry without waiting for the socket. A send
// error is surfaced via the result slice and counts as the transmission:
// the entry keeps the backoff the sweep scheduled, so a failing socket
// spends the retry budget on the MRP schedule, not at the pump's cadence.
// Mirrors matter.js MessageExchange.ts:963-964 and :1030-1036 at effbe2151
// (#retransmitMessage counts the retransmission before it sends, and a
// failed send that is not SessionClosedError still runs
// #initializeResubmission with the computed backoff).
func (t *outboundReliableTracker) Tick(now time.Time, send func(peerRoute, []byte) error) []outboundTickResult {
	type resend struct {
		p *outboundEntry
		// m is the message as the sweep found it.
		m outboundMessage
	}
	var (
		out  []outboundTickResult
		todo []resend
	)
	t.mu.Lock()
	for key, forgetAt := range t.abandoned {
		if !now.Before(forgetAt) {
			delete(t.abandoned, key)
		}
	}
	for sid, open := range t.bySession {
		for _, p := range slices.Clone(open) {
			switch {
			case sid == 0 && now.Sub(p.trackedAt) >= unsecuredEntryLifetime:
				// A handshake's message whose time is over goes, due or not.
				t.dropLocked(p)
				out = append(out, outboundTickResult{outboundMessage: p.outboundMessage, Err: errUnsecuredEntryExpired})
			case now.Before(p.nextSendAt):
			case p.retries >= mrp.MaxRetransmissions:
				t.dropLocked(p)
				if sid != 0 {
					t.abandoned[p.key()] = now.Add(now.Sub(p.trackedAt))
				}
				out = append(out, outboundTickResult{outboundMessage: p.outboundMessage, Err: mrp.ErrMaxRetransmissionsReached, LastInterval: p.interval})
			default:
				t.resendLocked(p, now)
				todo = append(todo, resend{p: p, m: p.outboundMessage})
			}
		}
	}
	t.mu.Unlock()
	for _, r := range todo {
		// An acknowledgement that arrived since the sweep removed the entry:
		// its retransmission is not sent.
		t.mu.Lock()
		held := t.heldLocked(r.p)
		t.mu.Unlock()
		if !held {
			continue
		}
		err := send(r.m.dest, r.m.datagram)
		t.settled(r.p)
		out = append(out, outboundTickResult{outboundMessage: r.m, Err: err})
	}
	return out
}
