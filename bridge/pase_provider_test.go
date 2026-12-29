// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// TestPerExchangePaseProvider_Reuses verifies that two Resolve calls
// for the same exchange-id return the same adapter (Pake1 → Pake3
// state must stay coherent across opcodes).
func TestPerExchangePaseProvider_Reuses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := NewPerExchangePaseProvider(func() *PaseAdapter {
			calls.Add(1)
			return newPaseAdapterOn(nil)
		})
		first := p.Resolve(onExchange(42))
		second := p.Resolve(onExchange(42))
		if first != second {
			t.Errorf("Resolve same exchange returned distinct adapters: %p vs %p", first, second)
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("factory invocations: %d, want 1", got)
		}
		if got := p.Active(); got != 1 {
			t.Errorf("Active = %d, want 1", got)
		}
	})
}

// TestPerExchangePaseProvider_IsolatesExchanges verifies that
// distinct exchange-ids get distinct adapters — two commissioners
// pairing in parallel must not share PASE state.
func TestPerExchangePaseProvider_IsolatesExchanges(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := NewPerExchangePaseProvider(func() *PaseAdapter {
			calls.Add(1)
			return newPaseAdapterOn(nil)
		})
		a1 := p.Resolve(onExchange(1))
		a2 := p.Resolve(onExchange(2))
		if a1 == a2 {
			t.Error("Resolve different exchanges returned the same adapter; state would race")
		}
		if got := calls.Load(); got != 2 {
			t.Errorf("factory invocations: %d, want 2", got)
		}
		if got := p.Active(); got != 2 {
			t.Errorf("Active = %d, want 2", got)
		}
	})
}

// TestPerExchangePaseProvider_NilFactory verifies that a provider
// built with a nil factory returns nil from every Resolve — the SC
// router degrades to a debug-logged drop.
func TestPerExchangePaseProvider_NilFactory(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPerExchangePaseProvider(nil)
		if h := p.Resolve(onExchange(7)); h != nil {
			t.Errorf("nil factory: Resolve returned %v, want nil", h)
		}
		if got := p.Active(); got != 0 {
			t.Errorf("Active = %d, want 0", got)
		}
	})
}

// TestPerExchangePaseProvider_FactoryReturnsNil verifies that a
// factory which returns nil (e.g. PaseAdapter build failed) does
// not pollute the provider's map.
func TestPerExchangePaseProvider_FactoryReturnsNil(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPerExchangePaseProvider(func() *PaseAdapter { return nil })
		if h := p.Resolve(onExchange(9)); h != nil {
			t.Errorf("factory returned nil: Resolve should also return nil, got %v", h)
		}
		if got := p.Active(); got != 0 {
			t.Errorf("Active after nil-factory result: %d, want 0", got)
		}
	})
}

// TestPerExchangePaseProvider_ForgetReleases verifies that Forget
// drops the adapter so the next Resolve allocates a fresh one.
func TestPerExchangePaseProvider_ForgetReleases(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPerExchangePaseProvider(func() *PaseAdapter { return newPaseAdapterOn(nil) })
		first := p.Resolve(onExchange(5))
		p.Forget(onExchange(5))
		if got := p.Active(); got != 0 {
			t.Errorf("Active after Forget: %d, want 0", got)
		}
		second := p.Resolve(onExchange(5))
		if first == second {
			t.Error("Resolve after Forget returned the stale adapter")
		}
	})
}

// TestPerExchangePaseProvider_ResetClearsAll verifies that Reset
// drops every per-exchange adapter (operators rotating PBKDF params).
func TestPerExchangePaseProvider_ResetClearsAll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPerExchangePaseProvider(func() *PaseAdapter { return newPaseAdapterOn(nil) })
		for id := uint16(1); id <= 5; id++ {
			p.Resolve(onExchange(datatype.ExchangeID(id)))
		}
		if got := p.Active(); got != 5 {
			t.Errorf("Active before Reset: %d, want 5", got)
		}
		p.Reset()
		if got := p.Active(); got != 0 {
			t.Errorf("Active after Reset: %d, want 0", got)
		}
	})
}

// TestPerExchangePaseProviderEndsWithThePairingsMinute: an adapter goes when
// the minute the bridge's claim runs for ran out, counted from its first
// Resolve, and gives its staked id back. The minute is matter.js's
// PASE_PAIRING_TIMEOUT (packages/protocol/src/session/pase/PaseServer.ts:35 at
// 2fc8945be).
func TestPerExchangePaseProviderEndsWithThePairingsMinute(t *testing.T) {
	t.Parallel()
	if pasePairingTimeout != time.Minute {
		t.Errorf("the pairing's time is %v, want one minute", pasePairingTimeout)
	}
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	var released []datatype.SessionID
	p := NewPerExchangePaseProvider(func() *PaseAdapter {
		return NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), SessionID: 0x3001, OnUnfinished: func(id datatype.SessionID) { released = append(released, id) }})
	})
	p.SetClock(clk)
	p.Resolve(onExchange(1))
	clk.Advance(pasePairingTimeout - time.Nanosecond)
	p.Resolve(onExchange(1))
	if n := p.Active(); n != 1 || len(released) != 0 {
		t.Fatalf("within the minute: %d adapters, ids returned %v; want one, none", n, released)
	}
	clk.Advance(time.Nanosecond)
	if n := p.Active(); n != 0 || len(released) != 1 || released[0] != 0x3001 {
		t.Fatalf("after the minute: %d adapters, ids returned %#x; want none, [0x3001]", n, released)
	}
	if armed := clk.Armed(); len(armed) != 0 {
		t.Errorf("timers armed: %v", armed)
	}
}

// TestPerExchangePaseProvider_FactoryProducesRealAdapter — sanity
// check that the factory can return a PaseAdapter wrapping a real
// spake2.Verifier without crashing the provider's bookkeeping.
func TestPerExchangePaseProvider_FactoryProducesRealAdapter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		salt := []byte("SPAKE2P Key Salt")
		vc, err := spake2.NewVerifierContext(20202021, salt, 1000)
		if err != nil {
			t.Fatalf("NewVerifierContext: %v", err)
		}
		p := NewPerExchangePaseProvider(func() *PaseAdapter {
			return newPaseAdapterOn(spake2.NewVerifier(vc, nil, nil, []byte(spake2.MatterContext)))
		})
		if h := p.Resolve(onExchange(11)); h == nil {
			t.Error("Resolve returned nil for a fully-functional factory")
		}
	})
}

// firedTimers keeps the function of every one-shot timer armed on it, for a
// test to run as a timer that had fired already.
type firedTimers struct {
	*clocktest.Fake
	fns []func()
}

func (c *firedTimers) AfterFunc(d time.Duration, fn func()) clock.Timer {
	c.fns = append(c.fns, fn)
	return c.Fake.AfterFunc(d, fn)
}

// TestPerExchangePaseProvider_StaleTimerSparesTheNextHandshake: a 60 s timer
// that fired while its entry was forgotten does not end the handshake that
// started under the same key since.
func TestPerExchangePaseProvider_StaleTimerSparesTheNextHandshake(t *testing.T) {
	t.Parallel()
	clk := &firedTimers{Fake: clocktest.New(time.UnixMilli(1_700_000_000_000))}
	p := NewPerExchangePaseProvider(func() *PaseAdapter { return newPaseAdapterOn(nil) })
	p.SetClock(clk)
	p.Resolve(onExchange(1))
	p.Forget(onExchange(1))
	next := p.Resolve(onExchange(1))
	clk.fns[0]()
	if got := p.Resolve(onExchange(1)); got != next {
		t.Error("the first handshake's timer ended the second")
	}
	clk.fns[1]()
	if n := p.Active(); n != 0 {
		t.Errorf("Active = %d after the entry's own timer, want 0", n)
	}
}

// TestPerExchangePaseProviderAfterAPairingsEnd: a pairing that ended — a
// message refused at any stage — leaves the next one under its key an adapter
// of its own, with its own minute, and its staked id goes back.
func TestPerExchangePaseProviderAfterAPairingsEnd(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	next, released := datatype.SessionID(0x3000), []datatype.SessionID(nil)
	p := NewPerExchangePaseProvider(func() *PaseAdapter {
		next++
		return NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), SessionID: next, OnUnfinished: func(id datatype.SessionID) { released = append(released, id) }})
	})
	p.SetClock(clk)
	first := p.Resolve(onExchange(1))
	clk.Advance(pasePairingTimeout / 2)
	if _, err := first.ProcessPBKDFParamRequest(nil); err == nil {
		t.Fatal("an empty PBKDFParamRequest was taken")
	}
	second := p.Resolve(onExchange(1))
	if second == first || !slices.Equal(released, []datatype.SessionID{0x3001}) {
		t.Fatalf("after the first pairing's end: the same adapter %v, ids returned %v", second == first, released)
	}
	clk.Advance(pasePairingTimeout / 2)
	if p.Resolve(onExchange(1)) != second {
		t.Error("the second pairing's adapter went with the first one's minute")
	}
	clk.Advance(pasePairingTimeout / 2)
	if n := p.Active(); n != 0 || len(released) != 2 {
		t.Errorf("after the second pairing's minute: %d adapters, ids returned %v", n, released)
	}
}

// TestPerExchangePaseProviderTakesNothingOnceClosed: a Resolve that comes
// after the acceptor's window makes no adapter, which nobody would end.
func TestPerExchangePaseProviderTakesNothingOnceClosed(t *testing.T) {
	t.Parallel()
	made := 0
	p := NewPerExchangePaseProvider(func() *PaseAdapter { made++; return NewPaseAdapter(PaseConfig{SessionParameters: ownParameters()}) })
	p.SetClock(clocktest.New(time.UnixMilli(1_700_000_000_000)))
	p.Resolve(onExchange(1))
	p.Close()
	if h := p.Resolve(onExchange(1)); h != nil || p.Active() != 0 || made != 1 {
		t.Errorf("after Close: handler %v, %d adapters, %d made; want none, 0, 1", h, p.Active(), made)
	}
}

// TestPerExchangePaseProviderNamesItsWindow: a host reads off the provider
// which window its sessions came from ([PaseSessionCloser]).
func TestPerExchangePaseProviderNamesItsWindow(t *testing.T) {
	t.Parallel()
	w := NewDisarmedWindowForTest()
	for range 2 {
		p := NewPerExchangePaseProvider(nil)
		if p.Window() != 0 {
			t.Errorf("window %d before the open, want 0", p.Window())
		}
		if err := w.OpenOwnWindowWith(t.Context(), 0, p); err != nil {
			t.Fatal(err)
		}
		if got, want := p.Window(), w.Snapshot().Generation; got != want {
			t.Errorf("window %d, want %d", got, want)
		}
	}
}
