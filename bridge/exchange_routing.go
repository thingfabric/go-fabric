// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// timedSweepInterval bounds how often the expiry sweep walks
// [exchangeRouting.timedDeadlines]. A TimedRequest timeout is a
// uint16 millisecond value (Matter §8.7), so no deadline can sit more
// than ~66 s in the future and an interval of one minute keeps the
// table proportional to the interactions actually in flight.
const timedSweepInterval = time.Minute

// timedKey is the composite key for [exchangeRouting.timedDeadlines].
// Using a struct{sessionID, exchangeID uint16} instead of a bare
// exchangeID means a different session cannot consume a deadline
// that was registered by another session. Without the session
// dimension a rogue or replaying peer could craft a Write/Invoke
// with a matching exchangeID from a different session and pass the
// timed gate. Mirrors connectedhomeip, where the deadline is state of
// the TimedHandler that is the delegate of the one exchange the
// TimedRequest arrived on (src/app/InteractionModelEngine.cpp:967-979,
// src/app/TimedHandler.cpp:61-72, :137-138 at 6170af84), and a message
// reaches an exchange only when its session matches as well as its
// exchange id (src/messaging/ExchangeMgr.cpp:296,
// src/messaging/ExchangeContext.cpp:364-374).
type timedKey struct {
	sessionID  datatype.SessionID
	exchangeID datatype.ExchangeID
}

// exchangeRouting bundles the four routing tables the receive / ack /
// subscribe pipelines use to resolve in-flight exchange state back to
// its owning peer, timing context, or subscription. Each table keys
// on a different shape (exchange, session+exchange, subscription id)
// and is populated / consumed by a different pipeline stage, but all
// four share the same lifecycle: populated when an exchange or
// subscription opens, consumed (and usually removed) when the
// matching event fires or the exchange/subscription closes.
//
// Concurrency: each table is its own sync.Map — callers never need
// cross-table atomicity, so a single shared mutex would only add
// contention no call site benefits from. Embedded as a single
// [Bridge.routing] field so the four tables read as one cohesive unit
// instead of as four same-shaped anonymous fields scattered across
// the Bridge struct.
type exchangeRouting struct {
	// exchangeSrcs maps an inbound exchange (session, exchange) to the
	// *net.UDPAddr (+ peer identity) that opened it. The ack pump uses
	// this to route synthesised StandaloneAck datagrams back to the
	// right peer when the piggyback grace window expires. Populated by
	// [Bridge.owedInboundAck]; consumed by [Bridge.emitStandaloneAck];
	// cleared by [Bridge.dischargeOwedAck].
	//
	// map[mrp.ExchangeKey]exchangeReplyTarget
	exchangeSrcs sync.Map
	// ackRouteMu orders the arrival of an obligation with its route
	// ([Bridge.owedInboundAck]) against the release of that route (a
	// piggyback, the pump's pass): without it a route could be released
	// between an arrival's store and its Owe, or while an obligation a
	// newer one displaced still waited for the pump.
	ackRouteMu sync.Mutex

	// writeTxs holds the [im.WriteTransaction] of every chunked write in
	// progress, keyed by its exchange, so the chunks of one Write
	// interaction share what chip's WriteHandler keeps for its lifetime
	// (the last successfully written path). Created by a chunk carrying
	// MoreChunkedMessages, dropped by the final chunk; an abandoned one
	// is dropped after [writeTxTTL] by [exchangeRouting.writeTransaction].
	//
	// map[mrp.ExchangeKey]*writeTx
	writeTxs sync.Map
	// writeTxOpen makes counting a session's open chunked writes and
	// storing a new one a single step ([maxChunkedWritesPerSession]).
	writeTxOpen sync.Mutex

	// writeHolds are the attributes chunked writes hold: another
	// exchange's concrete write of one is answered BUSY, a wildcard or
	// group write skips it (matter.js InteractionServer.ts:180
	// #writingExchanges).
	writeHolds im.WriteHolds

	// timedDeadlines maps a (sessionID, exchangeID) pair to the
	// wall-clock deadline a TimedRequest established. The follow-up
	// Write / Invoke (req.TimedRequest=true) must arrive before the
	// deadline expires; otherwise the IM dispatcher rejects with
	// TIMEOUT (0x94) per Matter §8.7. Map is concurrency-safe.
	//
	// Reclamation has three paths, because an interaction that is
	// simply abandoned reaches none of the first one: consumption in
	// [Bridge.checkTimedGate], the expiry sweep
	// ([exchangeRouting.maybeSweepExpiredTimedDeadlines], driven from
	// the registration site and from the bridge's ack pump), and the
	// session-teardown drop
	// ([exchangeRouting.dropSessionTimedDeadlines]).
	//
	// map[timedKey]time.Time
	timedDeadlines sync.Map

	// lastTimedSweep is the monotonic reading ([clock.MonotonicOf]), in
	// nanoseconds, of the last expiry sweep over timedDeadlines, so the
	// sweep amortises to at most one full Range per [timedSweepInterval]
	// no matter how many TimedRequests or pump ticks arrive in between,
	// and a wall-clock step neither postpones nor hastens it (review II,
	// R2-C2-fsm-0350). Zero means "never swept", which lets the first
	// caller sweep immediately.
	lastTimedSweep atomic.Int64

	// subTargets maps an active subscription ID to the routing
	// metadata the ongoing-report pump needs to ship a fresh
	// ReportData back to the commissioner: the original UDP src, the
	// peer's SourceNodeID (echoed as DestNodeID per §4.4.1.2), the
	// exchange ID, and the operational session ID. Populated by
	// handleSubscribeRequest after a successful Subscribe; consumed by
	// [Bridge.reportSubscription] from the manager's reporter
	// callback.
	//
	// map[uint32]subTarget
	subTargets sync.Map

	// statusResponseWaits stages a per-exchange "next
	// IM:StatusResponse" rendezvous channel for the Subscribe-Initial
	// chunk-streaming loop. matter.js's
	// `InteractionMessenger.ts:sendDataReportMessage(_, waitForAck=true)`
	// blocks on the peer's IM:StatusResponse between every chunk;
	// Apple's ReadClient (`connectedhomeip/src/app/ReadClient.cpp:541`
	// → `OnMessageReceived`) emits one per inbound ReportData and
	// expects the next chunk only after the round-trip closes. Without
	// this synchronisation go-fabric burst-fires every chunk and
	// Apple's state machine never advances past
	// `ProcessSubscribeResponse`.
	//
	// Each entry is created in [Bridge.armStatusResponseWait] just
	// before [Bridge.sendReplyReliable], closed exactly once in
	// [Bridge.signalStatusResponseRX] (the IM-dispatcher's
	// StatusResponse branch), and torn down by the caller's
	// [Bridge.disarmStatusResponseWait] on timeout / completion.
	//
	// map[mrp.ExchangeKey]chan statusAnswer (buffered 1, carries the
	// status the peer answered with, or that its Status was undecodable)
	statusResponseWaits sync.Map

	// chunkWaits counts the interactions per session that wait for a
	// chunk's StatusResponse ([maxChunkWaitsPerSession], chunk_waits.go).
	chunkWaits chunkWaitClaims
	// primingAborts ends the chunk waits of a priming report, and of an
	// ongoing report ([Bridge.reportAbort]), when its subscription closes
	// ([Bridge.primingAbort]).
	//
	// map[uint32]chan struct{} (subscription id → closed on close)
	primingAborts sync.Map
}

// maxPendingTimedRequests bounds the timed interactions one session may
// have waiting for their Write or Invoke; the TimedRequest past it is
// answered Busy ([Bridge.dispatchTimedRequest]). The number is
// connectedhomeip's CHIP_IM_MAX_NUM_TIMED_HANDLER
// (src/lib/core/CHIPConfig.h:1010-1011 at 6170af84), whose pool is
// node-wide and answers Busy when exhausted
// (src/app/InteractionModelEngine.cpp:963-973); per session here, so one
// session cannot use up another's.
const maxPendingTimedRequests = 8

// hasTimedDeadlines reports whether any timed deadline is registered —
// one the ACK pump's sweep may still have to reclaim.
func (r *exchangeRouting) hasTimedDeadlines() bool {
	found := false
	r.timedDeadlines.Range(func(any, any) bool {
		found = true
		return false
	})
	return found
}

// maybeSweepExpiredTimedDeadlines runs the expiry sweep at most once
// per [timedSweepInterval] and reports how many entries it reclaimed.
// Callers pass the time they already hold and the clock's monotonic
// reading at, which the interval is measured on, so the sweep costs a
// single atomic load on the common path.
func (r *exchangeRouting) maybeSweepExpiredTimedDeadlines(now time.Time, at time.Duration) int {
	last := r.lastTimedSweep.Load()
	stamp := max(int64(at), 1) // zero is "never swept"
	if last != 0 && stamp-last < int64(timedSweepInterval) {
		return 0
	}
	if !r.lastTimedSweep.CompareAndSwap(last, stamp) {
		// A concurrent caller claimed this sweep slot; one Range is
		// enough.
		return 0
	}
	return r.sweepExpiredTimedDeadlines(now)
}

// sweepExpiredTimedDeadlines deletes every timed deadline that elapsed
// before now and reports how many entries it reclaimed. An elapsed
// deadline is unambiguously garbage: [Bridge.checkTimedGate] rejects
// the follow-up Write / Invoke with TIMEOUT once it passes, so nothing
// downstream can ever consume the entry again. matter.js arms one
// per-exchange timer instead (MessageExchange.ts:1014); a table plus a
// periodic sweep costs one Range a minute rather than one goroutine
// per in-flight timed interaction.
func (r *exchangeRouting) sweepExpiredTimedDeadlines(now time.Time) int {
	reclaimed := 0
	r.timedDeadlines.Range(func(k, v any) bool {
		deadline, ok := v.(time.Time)
		if !ok || now.After(deadline) {
			r.timedDeadlines.Delete(k)
			reclaimed++
		}
		return true
	})
	return reclaimed
}

// pendingTimedRequests counts the timed deadlines of sessionID that have
// not elapsed at now, the one of exceptExchange left out — a TimedRequest
// repeated on an exchange replaces its own entry.
func (r *exchangeRouting) pendingTimedRequests(sessionID datatype.SessionID, exceptExchange datatype.ExchangeID, now time.Time) int {
	n := 0
	r.timedDeadlines.Range(func(k, v any) bool {
		key, ok := k.(timedKey)
		if !ok || key.sessionID != sessionID || key.exchangeID == exceptExchange {
			return true
		}
		if deadline, ok := v.(time.Time); ok && !now.After(deadline) {
			n++
		}
		return true
	})
	return n
}

// dropSessionTimedDeadlines deletes every timed deadline registered by
// sessionID. An exchange cannot outlive its session — matter.js lets
// the exchange's timer die
// with the exchange (MessageExchange.ts:1148 close) and the exchange
// die with the session — so a peer that rotates sessions must not be
// able to leave one entry behind per abandoned interaction.
func (r *exchangeRouting) dropSessionTimedDeadlines(sessionID datatype.SessionID) {
	r.timedDeadlines.Range(func(k, _ any) bool {
		if key, ok := k.(timedKey); ok && key.sessionID == sessionID {
			r.timedDeadlines.Delete(k)
		}
		return true
	})
}

// writeTxTTL bounds how long an abandoned chunked write keeps its
// transaction: far beyond any chunk round trip, short enough that an
// abandoned one does not linger. It is an idle time, counted from the
// interaction's last chunk, so a chunked write that runs longer keeps its
// holds and the list-ADD marker its later chunks depend on
// (im.WriteTransaction.busyBefore).
const writeTxTTL = time.Minute

// maxChunkedWritesPerSession bounds the chunked writes one session may
// have open at once: each keeps the hold of its last chunk's attribute
// until its final chunk or [writeTxTTL] — a hold taken once the ACL grants
// the write (matter.js takes it before, InteractionServer.ts:533-543 at
// db021da0; this module after, review II owner decision 52), so without
// the bound a session could hold one attribute it may write per exchange
// id (review II, R2-P1-req-03, owner decision 30; by_design
// BD-chip-ChunkedWritesBounded). A controller runs
// one write interaction per exchange and one chunked write at a time;
// the number is connectedhomeip's CHIP_IM_MAX_NUM_WRITE_HANDLER
// (src/lib/core/CHIPConfig.h:991-992 at 6170af84), whose pool is
// node-wide and answers Busy when exhausted
// (src/app/InteractionModelEngine.cpp:951-960); per session here, so one
// session cannot use up another's — the choice
// [maxPendingTimedRequests] makes. The chunk that would open one more is
// answered Busy ([Bridge.dispatchWriteRequest]).
const maxChunkedWritesPerSession = 4

type writeTx struct {
	tx *im.WriteTransaction
	// lastChunk is when the interaction's last chunk arrived, the clock's
	// monotonic reading ([clock.MonotonicOf]) in nanoseconds, so a
	// wall-clock step between two chunks neither ends the write nor keeps
	// an abandoned one (review II, R2-C2-fsm-0350); the sweep of another
	// exchange reads it concurrently.
	lastChunk atomic.Int64
}

// idle is how long before the monotonic reading at the interaction's last
// chunk arrived.
func (w *writeTx) idle(at time.Duration) time.Duration {
	return at - time.Duration(w.lastChunk.Load())
}

// writeTransaction returns the write transaction of the exchange key
// names: the one a previous chunk of the same Write interaction started,
// or a fresh one. more is the chunk's MoreChunkedMessages; the final
// chunk (more=false) takes the transaction out of the table. Nil when the
// chunk would open a chunked write and key's session already has
// [maxChunkedWritesPerSession] open. at is the clock's monotonic reading
// ([clock.MonotonicOf]).
func (r *exchangeRouting) writeTransaction(key mrp.ExchangeKey, more bool, at time.Duration) *im.WriteTransaction {
	r.writeTxs.Range(func(k, v any) bool {
		if w, ok := v.(*writeTx); ok && w.idle(at) > writeTxTTL {
			r.writeTxs.Delete(k)
			w.tx.Release()
		}
		return true
	})
	if !more {
		if v, ok := r.writeTxs.LoadAndDelete(key); ok {
			if w, isTx := v.(*writeTx); isTx {
				return w.tx
			}
		}
		return im.NewWriteTransaction(&r.writeHolds)
	}
	if v, ok := r.writeTxs.Load(key); ok {
		if w, isTx := v.(*writeTx); isTx {
			w.lastChunk.Store(int64(at))
			return w.tx
		}
	}
	// Opening one: the count and the store are one step, so two chunks
	// of the session cannot both take the last place.
	r.writeTxOpen.Lock()
	defer r.writeTxOpen.Unlock()
	if r.openWriteTxs(key.SessionID) >= maxChunkedWritesPerSession {
		return nil
	}
	fresh := &writeTx{tx: im.NewWriteTransaction(&r.writeHolds)}
	fresh.lastChunk.Store(int64(at))
	v, _ := r.writeTxs.LoadOrStore(key, fresh)
	if w, isTx := v.(*writeTx); isTx {
		w.lastChunk.Store(int64(at))
		return w.tx
	}
	return im.NewWriteTransaction(&r.writeHolds)
}

// latestTimedDeadline is the latest timed deadline of sessionID that has
// not elapsed at now, and whether there is one.
func (r *exchangeRouting) latestTimedDeadline(sessionID datatype.SessionID, now time.Time) (time.Time, bool) {
	var latest time.Time
	found := false
	r.timedDeadlines.Range(func(k, v any) bool {
		key, ok := k.(timedKey)
		if !ok || key.sessionID != sessionID {
			return true
		}
		if deadline, ok := v.(time.Time); ok && !now.After(deadline) {
			if !found || deadline.After(latest) {
				latest = deadline
			}
			found = true
		}
		return true
	})
	return latest, found
}

// openWriteTxs counts the chunked writes sessionID has open.
func (r *exchangeRouting) openWriteTxs(sessionID datatype.SessionID) int {
	n := 0
	r.writeTxs.Range(func(k, _ any) bool {
		if key, ok := k.(mrp.ExchangeKey); ok && key.SessionID == sessionID {
			n++
		}
		return true
	})
	return n
}

// dropSessionWriteTxs ends the chunked writes sessionID has open and
// releases what they hold: they go with the session, as its chunk waits
// and timed deadlines do, not at [writeTxTTL] — so a session's holds and
// its count against [maxChunkedWritesPerSession] do not outlive it (review
// II, R2-P1-dr-req-02). matter.js releases a chunked write's holds when
// handleWriteRequest leaves its scope (InteractionServer.ts:460-469 at
// db021da0), which the session's force-close ends.
func (r *exchangeRouting) dropSessionWriteTxs(sessionID datatype.SessionID) {
	r.writeTxs.Range(func(k, _ any) bool {
		if key, ok := k.(mrp.ExchangeKey); ok && key.SessionID == sessionID {
			if v, loaded := r.writeTxs.LoadAndDelete(k); loaded {
				if w, isTx := v.(*writeTx); isTx {
					w.tx.Release()
				}
			}
		}
		return true
	})
}

// endWriteChunk follows a chunk's handling: a chunk with more to come
// whose transaction is no longer in the table — its session closed while
// the chunk ran ([exchangeRouting.dropSessionWriteTxs]) — gives back what
// it took, which no later chunk or sweep would.
func (r *exchangeRouting) endWriteChunk(key mrp.ExchangeKey, tx *im.WriteTransaction, more bool) {
	if !more {
		return
	}
	if v, ok := r.writeTxs.Load(key); ok {
		if w, isTx := v.(*writeTx); isTx && w.tx == tx {
			return
		}
	}
	tx.Release()
}
