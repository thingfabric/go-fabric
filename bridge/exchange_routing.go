// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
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

// exchangeRouting is what the bridge keeps of an exchange between two of its
// messages: the ones peers opened, and the reports' own in statusResponseWaits
// and exchangeSrcs. Every table is keyed by the exchange with its
// session, so a message of another session under the same exchange id finds
// nothing of it. The entries live differently: each field says what ends its own,
// and a session's close ends all it left ([Bridge.purgeSessionState]).
//
// Each table is safe by itself; what has to be one step over a table is a lock
// beside it.
type exchangeRouting struct {
	// sessionTurns counts the handler turns running per secure session
	// ([Bridge.enterSessionTurn]), the entry dropped when the session closes
	// ([Bridge.SessionClosed]).
	sessionTurns table[datatype.SessionID, *atomic.Int32]
	// exchangeSrcs is where an acknowledgement owed on an exchange goes: the
	// route its message came by and the peer's identity. The ack pump uses
	// this to route synthesised StandaloneAck datagrams back to the
	// right peer when the piggyback grace window expires. Populated by
	// [Bridge.owedInboundAck]; consumed by [Bridge.emitStandaloneAck];
	// cleared by [Bridge.dischargeOwedAck].
	exchangeSrcs table[mrp.ExchangeKey, exchangeReplyTarget]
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
	writeTxs table[mrp.ExchangeKey, *writeTx]
	// writeTxMu is held where one is taken for a chunk, opened, given back
	// or swept, and guards what they say of their chunks: a sweep never sees a
	// transaction between a chunk's look and its claim, and counting a session's
	// open writes and storing a new one is a single step
	// ([maxChunkedWritesPerSession]).
	writeTxMu sync.Mutex

	// writeHolds are the attributes chunked writes hold: another
	// exchange's concrete write of one is answered BUSY, a wildcard or
	// group write skips it (matter.js InteractionServer.ts:180
	// #writingExchanges).
	writeHolds im.WriteHolds

	// timedDeadlines is the wall-clock deadline a TimedRequest set for its
	// exchange, always one the peer opened. The follow-up Write / Invoke
	// (req.TimedRequest=true) must arrive before it; otherwise the IM
	// dispatcher rejects with TIMEOUT (0x94) per Matter §8.7. The session in the key keeps another
	// session's Write or Invoke on the same exchange id out of the window, as
	// in connectedhomeip, where the deadline is state of the TimedHandler that
	// is the delegate of the one exchange the TimedRequest arrived on
	// (src/app/InteractionModelEngine.cpp:996-1008,
	// src/app/TimedHandler.cpp:61-72, :137-138 at 043d5633), and a message
	// reaches an exchange only when its session matches as well as its
	// exchange id (src/messaging/ExchangeMgr.cpp:296,
	// src/messaging/ExchangeContext.cpp:364-374).
	//
	// Reclamation has three paths, because an interaction that is
	// simply abandoned reaches none of the first one: consumption in
	// [Bridge.checkTimedGate], the expiry sweep
	// ([exchangeRouting.maybeSweepExpiredTimedDeadlines], driven from
	// the registration site and from the bridge's ack pump), and the
	// session-teardown drop
	// ([exchangeRouting.dropSessionTimedDeadlines]).
	timedDeadlines table[mrp.ExchangeKey, time.Time]

	// lastTimedSweep is the monotonic reading ([clock.MonotonicOf]), in
	// nanoseconds, of the last expiry sweep over timedDeadlines, so the
	// sweep amortises to at most one full Range per [timedSweepInterval]
	// no matter how many TimedRequests or pump ticks arrive in between,
	// and a wall-clock step neither postpones nor hastens it (review II,
	// R2-C2-fsm-0350). Zero means "never swept", which lets the first
	// caller sweep immediately.
	lastTimedSweep atomic.Int64

	// statusResponseWaits stages a per-exchange "next
	// IM:StatusResponse" rendezvous channel for the Subscribe-Initial
	// chunk-streaming loop. matter.js's
	// `InteractionMessenger.ts:sendDataReportMessage(_, waitForAck=true)`
	// blocks on the peer's IM:StatusResponse between every chunk;
	// connectedhomeip's ReadClient, which Apple's public Matter.framework uses,
	// sends one per inbound ReportData that does not suppress it
	// (`src/app/ReadClient.cpp:780-784` at 043d5633). Without this
	// synchronisation go-fabric sends every chunk at once, and in this
	// project's pairing runs Apple Home's subscription was then never
	// established (no log of them is in the repository).
	//
	// Each entry is created in [Bridge.armStatusResponseWait] just
	// before [Bridge.sendReplyReliable], closed exactly once in
	// [Bridge.signalStatusResponseRX] (the IM-dispatcher's
	// StatusResponse branch), and torn down by the caller's
	// [Bridge.disarmStatusResponseWait] on timeout / completion.
	//
	// The channel has room for the one answer. Whoever takes it out of the
	// table closes it and nobody else does, so it is closed once however arm,
	// signal and disarm meet.
	statusResponseWaits table[mrp.ExchangeKey, chan statusAnswer]

	// chunkWaits counts the interactions per session that wait for a
	// chunk's StatusResponse ([maxChunkWaitsPerSession], chunk_waits.go).
	chunkWaits chunkWaitClaims
}

// maxPendingTimedRequests bounds the timed interactions one session may
// have waiting for their Write or Invoke; the TimedRequest past it is
// answered Busy ([Bridge.dispatchTimedRequest]). The number is
// connectedhomeip's CHIP_IM_MAX_NUM_TIMED_HANDLER
// (src/lib/core/CHIPConfig.h:1010-1011 at 043d5633), whose pool is
// node-wide and answers Busy when exhausted
// (src/app/InteractionModelEngine.cpp:992-1002); per session here, so one
// session cannot use up another's.
const maxPendingTimedRequests = 8

// hasTimedDeadlines reports whether any timed deadline is registered —
// one the ACK pump's sweep may still have to reclaim.
func (r *exchangeRouting) hasTimedDeadlines() bool {
	for range r.timedDeadlines.All() {
		return true
	}
	return false
}

// nextTimedSweep is how long from at, the clock's monotonic reading, the
// next expiry sweep may run; false without a timed deadline to sweep.
func (r *exchangeRouting) nextTimedSweep(at time.Duration) (time.Duration, bool) {
	last := r.lastTimedSweep.Load()
	if last == 0 {
		return 0, r.hasTimedDeadlines()
	}
	return time.Duration(last) + timedSweepInterval - at, r.hasTimedDeadlines()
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
// per-exchange timer instead (MessageExchange.ts:1088-1106 at effbe2151); a
// table plus a periodic sweep costs one Range a minute rather than one
// goroutine per in-flight timed interaction.
func (r *exchangeRouting) sweepExpiredTimedDeadlines(now time.Time) int {
	reclaimed := 0
	for key, deadline := range r.timedDeadlines.All() {
		if now.After(deadline) {
			r.timedDeadlines.Delete(key)
			reclaimed++
		}
	}
	return reclaimed
}

// pendingTimedRequests counts the timed deadlines of sessionID that have
// not elapsed at now, the one of exceptExchange left out — a TimedRequest
// repeated on an exchange replaces its own entry.
func (r *exchangeRouting) pendingTimedRequests(sessionID datatype.SessionID, exceptExchange datatype.ExchangeID, now time.Time) int {
	n := 0
	for key, deadline := range onSession(&r.timedDeadlines, sessionID) {
		if key.ExchangeID != exceptExchange && !now.After(deadline) {
			n++
		}
	}
	return n
}

// dropSessionTimedDeadlines deletes every timed deadline registered by
// sessionID. An exchange cannot outlive its session — matter.js lets
// the exchange's timer die
// with the exchange (MessageExchange.ts:1218-1234, #close) and the exchange
// die with the session — so a peer that rotates sessions must not be
// able to leave one entry behind per abandoned interaction.
func (r *exchangeRouting) dropSessionTimedDeadlines(sessionID datatype.SessionID) {
	for key := range onSession(&r.timedDeadlines, sessionID) {
		r.timedDeadlines.Delete(key)
	}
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
// the write (matter.js takes it before, InteractionServer.ts:539-548 at
// effbe2151; this module after, review II owner decision 52), so without
// the bound a session could hold one attribute it may write per exchange
// id (review II, R2-P1-req-03, owner decision 30; by_design
// BD-chip-ChunkedWritesBounded). A controller runs
// one write interaction per exchange and one chunked write at a time;
// the number is connectedhomeip's CHIP_IM_MAX_NUM_WRITE_HANDLER
// (src/lib/core/CHIPConfig.h:991-992 at 043d5633), whose pool is
// node-wide and answers Busy when exhausted
// (src/app/InteractionModelEngine.cpp:980-989); per session here, so one
// session cannot use up another's — the choice
// [maxPendingTimedRequests] makes. The chunk that would open one more is
// answered Busy ([Bridge.dispatchWriteRequest]).
const maxChunkedWritesPerSession = 4

type writeTx struct {
	tx *im.WriteTransaction
	// lastChunk is when the interaction's last chunk arrived, or was done with,
	// the clock's monotonic reading ([clock.MonotonicOf]), so a wall-clock step
	// between two chunks neither ends the write nor keeps an abandoned one
	// (review II, R2-C2-fsm-0350). serving counts its chunks being applied: the
	// write is not idle meanwhile, however long a host takes over one. Both are
	// guarded by exchangeRouting.writeTxMu.
	lastChunk time.Duration
	serving   int
}

// lapsed reports whether the interaction was abandoned at the monotonic reading
// at: no chunk is being applied and the last is longer ago than [writeTxTTL].
func (w *writeTx) lapsed(at time.Duration) bool {
	return w.serving == 0 && at-w.lastChunk > writeTxTTL
}

// writeContinues reports whether key's exchange has a chunked write in
// progress at at — a previous chunk announced more and the interaction has not
// lapsed — so the chunk that arrives on it continues that write. It counts as
// that chunk's arrival: no sweep ends the write between this answer and
// [exchangeRouting.writeTransaction].
func (r *exchangeRouting) writeContinues(key mrp.ExchangeKey, at time.Duration) bool {
	r.writeTxMu.Lock()
	defer r.writeTxMu.Unlock()
	w, ok := r.writeTxs.Load(key)
	if !ok || w.lapsed(at) {
		return false
	}
	w.lastChunk = at
	return true
}

// writeOpen reports what [exchangeRouting.writeContinues] does and changes
// nothing: for a question that no chunk stands behind.
func (r *exchangeRouting) writeOpen(key mrp.ExchangeKey, at time.Duration) bool {
	r.writeTxMu.Lock()
	defer r.writeTxMu.Unlock()
	w, ok := r.writeTxs.Load(key)
	return ok && !w.lapsed(at)
}

// writeTransaction returns the write transaction of the exchange key
// names: the one a previous chunk of the same Write interaction started,
// or a fresh one. more is the chunk's MoreChunkedMessages; the final
// chunk (more=false) takes the transaction out of the table. Nil when the
// chunk would open a chunked write and key's session already has
// [maxChunkedWritesPerSession] open. at is the clock's monotonic reading
// ([clock.MonotonicOf]).
//
// The transaction is the chunk's until [exchangeRouting.endWriteChunk]: no other
// exchange's write ends it meanwhile.
func (r *exchangeRouting) writeTransaction(key mrp.ExchangeKey, more bool, at time.Duration) *im.WriteTransaction {
	r.writeTxMu.Lock()
	defer r.writeTxMu.Unlock()
	for held, w := range r.writeTxs.All() {
		if w.lapsed(at) {
			r.writeTxs.Delete(held)
			w.tx.Release()
		}
	}
	w, open := r.writeTxs.Load(key)
	switch {
	case !more:
		r.writeTxs.Delete(key)
		if open {
			return w.tx
		}
		return im.NewWriteTransaction(&r.writeHolds)
	case !open:
		if r.openWriteTxs(key.SessionID) >= maxChunkedWritesPerSession {
			return nil
		}
		w = &writeTx{tx: im.NewWriteTransaction(&r.writeHolds)}
		r.writeTxs.Store(key, w)
	}
	w.lastChunk = at
	w.serving++
	return w.tx
}

// latestTimedDeadline is the latest timed deadline of sessionID that has
// not elapsed at now, and whether there is one.
func (r *exchangeRouting) latestTimedDeadline(sessionID datatype.SessionID, now time.Time) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, deadline := range onSession(&r.timedDeadlines, sessionID) {
		if !now.After(deadline) && (!found || deadline.After(latest)) {
			latest, found = deadline, true
		}
	}
	return latest, found
}

// openWriteTxs counts the chunked writes sessionID has open.
func (r *exchangeRouting) openWriteTxs(sessionID datatype.SessionID) int {
	n := 0
	for range onSession(&r.writeTxs, sessionID) {
		n++
	}
	return n
}

// dropSessionWriteTxs ends the chunked writes sessionID has open and
// releases what they hold: they go with the session, as its chunk waits
// and timed deadlines do, not at [writeTxTTL] — so a session's holds and
// its count against [maxChunkedWritesPerSession] do not outlive it (review
// II, R2-P1-dr-req-02). matter.js releases a chunked write's holds when
// handleWriteRequest leaves its scope (InteractionServer.ts:465-474 at
// effbe2151), which the session's force-close ends.
func (r *exchangeRouting) dropSessionWriteTxs(sessionID datatype.SessionID) {
	for key := range onSession(&r.writeTxs, sessionID) {
		if w, held := r.writeTxs.LoadAndDelete(key); held {
			w.tx.Release()
		}
	}
}

// endWriteChunk ends the hold a chunk has on its transaction, at at: the write is
// idle from here on. One no longer in the table — its session closed while
// the chunk ran ([exchangeRouting.dropSessionWriteTxs]) — gives back what
// it took, which no later chunk or sweep would.
func (r *exchangeRouting) endWriteChunk(key mrp.ExchangeKey, tx *im.WriteTransaction, more bool, at time.Duration) {
	if !more {
		return
	}
	r.writeTxMu.Lock()
	defer r.writeTxMu.Unlock()
	if w, ok := r.writeTxs.Load(key); ok && w.tx == tx {
		w.serving--
		w.lastChunk = at
		return
	}
	tx.Release()
}

// turnCounter returns sessionID's turn counter, made on first use
// ([Bridge.enterSessionTurn]).
func (r *exchangeRouting) turnCounter(sessionID datatype.SessionID) *atomic.Int32 {
	turn, ok := r.sessionTurns.Load(sessionID)
	if !ok {
		turn, _ = r.sessionTurns.LoadOrStore(sessionID, new(atomic.Int32))
	}
	return turn
}

// turnsOf is the number of handler turns running on sessionID.
func (r *exchangeRouting) turnsOf(sessionID datatype.SessionID) int32 {
	if turn, ok := r.sessionTurns.Load(sessionID); ok {
		return turn.Load()
	}
	return 0
}

// forgetTurns drops sessionID's turn counter.
func (r *exchangeRouting) forgetTurns(sessionID datatype.SessionID) {
	r.sessionTurns.Delete(sessionID)
}

// writeContinues is [exchangeRouting.writeContinues] at the bridge clock's
// monotonic reading.
func (b *Bridge) writeContinues(key mrp.ExchangeKey) bool {
	return b.routing.writeContinues(key, clock.MonotonicOf(b.clk()))
}

// chunkWriteTransaction is [exchangeRouting.writeTransaction] at the
// bridge clock's monotonic reading.
func (b *Bridge) chunkWriteTransaction(key mrp.ExchangeKey, more bool) *im.WriteTransaction {
	return b.routing.writeTransaction(key, more, clock.MonotonicOf(b.clk()))
}

// endWriteInteraction ends the Write interaction of key: its transaction
// leaves the exchange's table and gives back every hold, as matter.js's
// handleWriteRequest releases its held paths whichever way it leaves
// (packages/node/src/node/server/InteractionServer.ts:465-474 at effbe2151,
// the disposal of `_held`). A transaction no longer in the table is a
// fresh one, whose release is a no-op.
func (b *Bridge) endWriteInteraction(key mrp.ExchangeKey) {
	b.chunkWriteTransaction(key, false).Release()
}

// endWriteChunk is [exchangeRouting.endWriteChunk] for a chunk of the
// session key names, then ends the session's chunked writes when the
// session is gone: a chunk that announces more and stored its transaction
// after the session's close dropped the table's entries
// ([exchangeRouting.dropSessionWriteTxs]) would otherwise keep its hold
// until a later write's sweep (N-req3-1). Without a session registry
// nothing is known to be gone.
func (b *Bridge) endWriteChunk(key mrp.ExchangeKey, tx *im.WriteTransaction, more bool) {
	b.routing.endWriteChunk(key, tx, more, clock.MonotonicOf(b.clk()))
	if !more {
		return
	}
	if !b.sessionLive(key.SessionID) {
		b.routing.dropSessionWriteTxs(key.SessionID)
	}
}
