// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestWriteTransactionSpansTheChunksOfOneWrite pins the per-exchange write
// transaction: the chunks of one chunked write share it, the final chunk
// takes it out of the table, another exchange gets its own, and an
// abandoned one is pruned after writeTxTTL.
func TestWriteTransactionSpansTheChunksOfOneWrite(t *testing.T) {
	t.Parallel()
	var r exchangeRouting
	now := time.Unix(1000, 0)
	a := mrp.ExchangeKey{SessionID: 1, ExchangeID: 7}
	b := mrp.ExchangeKey{SessionID: 1, ExchangeID: 8}

	first := r.chunk(a, monoOf(now))
	if r.chunk(a, monoOf(now)) != first {
		t.Fatal("a second chunk got a different transaction")
	}
	if r.chunk(b, monoOf(now)) == first {
		t.Fatal("another exchange shares the transaction")
	}
	if r.writeTransaction(a, false, monoOf(now)) != first {
		t.Fatal("the final chunk got a different transaction")
	}
	if _, ok := r.writeTxs.Load(a); ok {
		t.Fatal("the final chunk left the transaction in the table")
	}
	if r.writeTransaction(a, false, monoOf(now)) == first {
		t.Fatal("a new single-message write reused a finished transaction")
	}
	r.chunk(mrp.ExchangeKey{SessionID: 2, ExchangeID: 1}, monoOf(now.Add(2*writeTxTTL)))
	if _, ok := r.writeTxs.Load(b); ok {
		t.Fatal("an abandoned chunked write was not pruned")
	}
}

// TestWriteTransactionTTLIsIdleTime: the TTL counts from the last chunk,
// so a chunked write whose chunks arrive within it keeps its transaction —
// and with it the list-ADD marker — however long it runs in all.
func TestWriteTransactionTTLIsIdleTime(t *testing.T) {
	t.Parallel()
	var r exchangeRouting
	now := time.Unix(1000, 0)
	a := mrp.ExchangeKey{SessionID: 1, ExchangeID: 7}
	sweep := mrp.ExchangeKey{SessionID: 2, ExchangeID: 1}
	first := r.chunk(a, monoOf(now))
	step := writeTxTTL * 3 / 4
	for i := 1; i <= 3; i++ { // 2.25 TTLs in all, each gap within one
		at := now.Add(time.Duration(i) * step)
		r.chunk(sweep, monoOf(at))
		if got := r.chunk(a, monoOf(at)); got != first {
			t.Fatalf("chunk %d after %v got a fresh transaction", i+1, time.Duration(i)*step)
		}
	}
}

// TestChunkedWriteCapIsPerSession: the bound on open chunked writes counts
// one session's writes only (R2-P6-test-0802) — a session at
// [maxChunkedWritesPerSession] does not take another session's places.
func TestChunkedWriteCapIsPerSession(t *testing.T) {
	t.Parallel()
	var r exchangeRouting
	now := time.Unix(1000, 0)
	for i := range uint16(maxChunkedWritesPerSession) {
		if r.chunk(mrp.ExchangeKey{SessionID: 1, ExchangeID: datatype.ExchangeID(10 + i)}, monoOf(now)) == nil {
			t.Fatalf("chunked write %d of session 1 refused", i)
		}
	}
	if r.chunk(mrp.ExchangeKey{SessionID: 1, ExchangeID: 99}, monoOf(now)) != nil {
		t.Fatal("session 1 opened one more than its bound")
	}
	if r.chunk(mrp.ExchangeKey{SessionID: 2, ExchangeID: 10}, monoOf(now)) == nil {
		t.Fatal("session 2's first chunked write refused while session 1 is at its bound")
	}
}

// TestSessionCloseEndsOnlyItsChunkedWrites: dropping a session's chunked
// writes leaves another session's open writes in the table
// (R2-P6-test-0802).
func TestSessionCloseEndsOnlyItsChunkedWrites(t *testing.T) {
	t.Parallel()
	var r exchangeRouting
	now := time.Unix(1000, 0)
	a := []mrp.ExchangeKey{{SessionID: 1, ExchangeID: 10}, {SessionID: 1, ExchangeID: 11}}
	b := []mrp.ExchangeKey{{SessionID: 2, ExchangeID: 10}, {SessionID: 2, ExchangeID: 11}}
	held := map[mrp.ExchangeKey]*im.WriteTransaction{}
	for _, k := range append(append([]mrp.ExchangeKey(nil), a...), b...) {
		tx := r.chunk(k, monoOf(now))
		if tx == nil {
			t.Fatalf("%+v refused", k)
		}
		held[k] = tx
	}
	r.dropSessionWriteTxs(1)
	for _, k := range a {
		if _, ok := r.writeTxs.Load(k); ok {
			t.Errorf("%+v survived its session's close", k)
		}
	}
	for _, k := range b {
		if r.chunk(k, monoOf(now)) != held[k] {
			t.Errorf("%+v lost its transaction to another session's close", k)
		}
	}
}

// TestWriteTransactionKeptAtExactlyItsTTL: a chunked write idle for exactly
// writeTxTTL keeps its transaction; one idle a moment longer loses it
// (R2-P6-bound-0813).
func TestWriteTransactionKeptAtExactlyItsTTL(t *testing.T) {
	t.Parallel()
	var r exchangeRouting
	now := time.Unix(1000, 0)
	a := mrp.ExchangeKey{SessionID: 1, ExchangeID: 7}
	sweep := mrp.ExchangeKey{SessionID: 2, ExchangeID: 1}
	r.chunk(a, monoOf(now))
	r.chunk(sweep, monoOf(now.Add(writeTxTTL)))
	if _, ok := r.writeTxs.Load(a); !ok {
		t.Fatal("a chunked write idle for exactly writeTxTTL was pruned")
	}
	r.chunk(sweep, monoOf(now.Add(writeTxTTL+time.Nanosecond)))
	if _, ok := r.writeTxs.Load(a); ok {
		t.Fatal("a chunked write idle past writeTxTTL was kept")
	}
}

// TestAChunkedWriteOutlivesASweepAtItsOpening: a chunked write that opens long
// after the clock's start is not idle at any moment another exchange's sweep may
// see it, so its first chunk keeps the transaction and its holds.
func TestAChunkedWriteOutlivesASweepAtItsOpening(t *testing.T) {
	t.Parallel()
	const at = 1000 * writeTxTTL
	var r exchangeRouting
	var done atomic.Bool
	var sweeps sync.WaitGroup
	for sweeper := range 4 {
		sweeps.Go(func() {
			key := mrp.ExchangeKey{SessionID: 2, ExchangeID: datatype.ExchangeID(sweeper)}
			for !done.Load() {
				r.writeTransaction(key, false, at) // a write of one chunk, which sweeps
			}
		})
	}
	key := mrp.ExchangeKey{SessionID: 1, ExchangeID: 1}
	for i := range 50_000 {
		tx := r.writeTransaction(key, true, at)
		if held, ok := r.writeTxs.Load(key); !ok || held.tx != tx {
			t.Errorf("opening %d: the sweep of another exchange took the write", i)
			break
		}
		r.writeTransaction(key, false, at)
	}
	done.Store(true)
	sweeps.Wait()
}

// TestAServedChunkKeepsItsTransaction: a write whose chunk is still being
// applied is not idle, however long that takes and whatever other exchanges
// write meanwhile, and it is idle from the chunk's end on.
func TestAServedChunkKeepsItsTransaction(t *testing.T) {
	t.Parallel()
	var r exchangeRouting
	now := time.Unix(1000, 0)
	key, other := mrp.ExchangeKey{SessionID: 1, ExchangeID: 7}, mrp.ExchangeKey{SessionID: 2, ExchangeID: 1}
	tx := r.writeTransaction(key, true, monoOf(now))
	r.writeTransaction(other, false, monoOf(now.Add(3*writeTxTTL)))
	if w, ok := r.writeTxs.Load(key); !ok || w.tx != tx {
		t.Fatal("another exchange's write took the transaction of a chunk being applied")
	}
	done := now.Add(4 * writeTxTTL)
	r.endWriteChunk(key, tx, true, monoOf(done))
	if w, _ := r.writeTxs.Load(key); !r.writeOpen(key, monoOf(done.Add(writeTxTTL))) || w.lastChunk != monoOf(done) {
		t.Fatal("asking whether the write is open is not its next chunk")
	}
	if !r.writeContinues(key, monoOf(done.Add(writeTxTTL))) {
		t.Fatal("the write lapsed within its time of the chunk's end")
	}
	if r.writeOpen(key, monoOf(done.Add(3*writeTxTTL))) {
		t.Fatal("a lapsed write is open")
	}
	// The chunk that continues it has arrived: nothing ends the write now.
	late := monoOf(done.Add(writeTxTTL + time.Second))
	r.writeTransaction(other, false, late)
	if r.writeTransaction(key, true, late) != tx {
		t.Fatal("a chunk judged a continuation lost the transaction before it took it")
	}
}
