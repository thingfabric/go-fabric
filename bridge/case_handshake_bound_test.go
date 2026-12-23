// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// sigma1From is the header of a Sigma1 of initiator nodeID.
func sigma1From(nodeID datatype.NodeID) *message.Header {
	return &message.Header{SessionID: 0, MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: uint64(nodeID)}
}

// TestSigma1RecordsAreBounded: the records of the Sigma1 the bridge
// answered are held for at most maxCaseHandshakes handshakes, the newest;
// a record that loses its place is the oldest (review II, R2-P3-dr-dev-03).
func TestSigma1RecordsAreBounded(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.attachSharedCaseHandler(&recordingCaseHandler{sigma1RespCode: mrp.SCOpcodeSigma2, sigma1Resp: []byte{0xDD}})
		const extra = 8
		for i := range maxCaseHandshakes + extra {
			if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: sigma1From(datatype.NodeID(0x1000 + i)), proto: scProto(mrp.SCOpcodeSigma1, 1, false, 0)}, distinctSigma1(i)); err != nil {
				t.Fatalf("Sigma1 %d: %v", i, err)
			}
		}
		b.mu.RLock()
		held := b.sc.recordCount()
		_, oldest := b.sc.recordOf(HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1})
		_, newest := b.sc.recordOf(HandshakeKey{InitiatorNodeID: datatype.NodeID(0x1000 + maxCaseHandshakes + extra - 1), ExchangeID: 1})
		b.mu.RUnlock()
		if held > maxCaseHandshakes {
			t.Fatalf("the bridge holds %d Sigma1 records, want at most %d", held, maxCaseHandshakes)
		}
		if oldest || !newest {
			t.Fatalf("the oldest record held: %v, the newest: %v; want the oldest to have lost its place", oldest, newest)
		}
	})
}

// TestCaseAdaptersAreBounded: a PerExchangeCaseProvider holds at most
// maxCaseHandshakes adapters whose Sigma1 began a handshake; the one that loses its place for a new
// handshake is the least recently used, and it goes as a reaped one goes —
// its eviction is reported and its staked session id released (review II,
// R2-P3-dr-dev-03).
func TestCaseAdaptersAreBounded(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	var evicted []HandshakeKey
	p := NewPerExchangeCaseProvider(func() *CaseAdapter {
		a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionID: 0x2000}})
		a.setOnUnfinished(func(datatype.SessionID) { released.Add(1) })
		return a
	})
	p.OnEvict(func(k HandshakeKey) { evicted = append(evicted, k) })
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	p.SetClock(clk)
	const extra = 8
	for i := range maxCaseHandshakes + extra {
		clk.Advance(time.Millisecond)
		a, ok := p.Resolve(HandshakeKey{InitiatorNodeID: datatype.NodeID(0x1000 + i), ExchangeID: 1}).(*CaseAdapter)
		if !ok {
			t.Fatalf("Resolve %d: no adapter", i)
		}
		a.place.began() // its Sigma1 began a handshake

	}
	if got := p.Active(); got != maxCaseHandshakes {
		t.Fatalf("the provider holds %d adapters, want %d", got, maxCaseHandshakes)
	}
	if len(evicted) != extra || evicted[0] != (HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}) {
		t.Fatalf("evictions reported %v, want the %d oldest, the first one first", evicted, extra)
	}
	if got := released.Load(); got != extra {
		t.Fatalf("%d staked session ids released, want %d", got, extra)
	}
}

// TestSigma1WithoutHandshakeStateLeavesNoRecord: a Sigma1 whose handling
// left no handshake behind — the handler failed it, no handler is
// wired, or an adapter outside a provider answered it with a failure
// report — leaves no Sigma1 record (review II, R2-P3-dr-dev-03).
func TestSigma1WithoutHandshakeStateLeavesNoRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		handler CaseHandler
	}{
		{"the handler fails the Sigma1", &recordingCaseHandler{sigma1Err: errors.New("test: refused")}},
		{"no handler is wired", nil},
		{"an adapter outside a provider answers with a failure report", NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionID: 0x2000}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b := newStartedBridge(t)
				if tc.handler != nil {
					b.attachSharedCaseHandler(tc.handler)
				}
				_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodeSigma1, 5, false, 0)}, []byte{0x01})
				b.mu.RLock()
				_, held := b.sc.recordOf(scKey(5))
				b.mu.RUnlock()
				if held {
					t.Fatal("a Sigma1 that left no handshake state left its record")
				}
			})
		})
	}
}

// TestSigma1ThatBeginsNothingTakesNoRecordsPlace: at the bound of the
// Sigma1 records, a Sigma1 that leaves no handshake behind takes no
// record's place — the oldest handshake keeps its record; one that begins
// a handshake takes the oldest's (review II, R2-P3-rr-dev-04).
func TestSigma1ThatBeginsNothingTakesNoRecordsPlace(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		begins := &recordingCaseHandler{sigma1RespCode: mrp.SCOpcodeSigma2, sigma1Resp: []byte{0xDD}}
		b.attachSharedCaseHandler(begins)
		for i := range maxCaseHandshakes {
			if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: sigma1From(datatype.NodeID(0x1000 + i)), proto: scProto(mrp.SCOpcodeSigma1, 1, false, 0)}, distinctSigma1(i)); err != nil {
				t.Fatalf("Sigma1 %d: %v", i, err)
			}
		}
		oldest := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
		held := func() bool {
			b.mu.RLock()
			defer b.mu.RUnlock()
			_, ok := b.sc.recordOf(oldest)
			return ok
		}

		// The handler refuses the next Sigma1 — set on the handler;
		// dispatch is synchronous here.
		begins.sigma1Err = errors.New("test: refused")
		_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: sigma1From(0x9000), proto: scProto(mrp.SCOpcodeSigma1, 1, false, 0)}, []byte{0x02})
		if !held() {
			t.Fatal("a refused Sigma1 at the bound took the oldest handshake's record")
		}

		begins.sigma1Err = nil
		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: sigma1From(0x9001), proto: scProto(mrp.SCOpcodeSigma1, 1, false, 0)}, []byte{0x03}); err != nil {
			t.Fatal(err)
		}
		b.mu.RLock()
		n := b.sc.recordCount()
		b.mu.RUnlock()
		if held() || n > maxCaseHandshakes {
			t.Fatalf("a Sigma1 that began a handshake at the bound: the oldest record held %v, %d records, want it gone and at most %d", held(), n, maxCaseHandshakes)
		}
	})
}

// distinctSigma1 is a Sigma1 payload of its own for the i-th handshake: the
// router holds a Sigma1's bytes once across keys (R2-P6-sec-0301).
func distinctSigma1(i int) []byte {
	return []byte{0x01, byte(i), byte(i >> 8)}
}
