// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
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

// TestPerExchangePaseProvider_ReapBefore_EvictsStale verifies that
// reapBefore drops every entry whose lastTouched is at or before the
// supplied cutoff, while preserving entries touched after the cutoff.
// Drives the reaper deterministically without spinning a real ticker.
func TestPerExchangePaseProvider_ReapBefore_EvictsStale(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPerExchangePaseProvider(func() *PaseAdapter { return newPaseAdapterOn(nil) })

		// First Resolve populates exchange 1.
		_ = p.Resolve(onExchange(1))
		earlyTouch := time.Now()

		// The bubble's virtual clock moves 10 ms: the second entry's
		// timestamp is strictly later.
		time.Sleep(10 * time.Millisecond)

		// Second Resolve populates exchange 2.
		_ = p.Resolve(onExchange(2))

		// Reap with a cutoff between the two — exchange 1 must die,
		// exchange 2 must survive.
		p.reapBefore(earlyTouch.Add(time.Millisecond))
		if got := p.Active(); got != 1 {
			t.Errorf("Active after partial reap = %d, want 1", got)
		}

		// Reap with a future cutoff — both die.
		p.reapBefore(time.Now().Add(time.Hour))
		if got := p.Active(); got != 0 {
			t.Errorf("Active after wide reap = %d, want 0", got)
		}
	})
}

// TestPerExchangePaseProvider_StartReaper_Cancels verifies that
// StartReaper followed by Stop returns cleanly and that a second
// StartReaper is idempotent (cancels the first goroutine).
func TestPerExchangePaseProvider_StartReaper_Cancels(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPerExchangePaseProvider(func() *PaseAdapter { return newPaseAdapterOn(nil) })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		p.StartReaper(ctx, 5*time.Millisecond, time.Millisecond)
		p.StartReaper(ctx, 5*time.Millisecond, time.Millisecond) // idempotent
		// With the context still live, only Stop can end the reaper: a
		// reaper the second StartReaper left running would hold Stop's
		// wait (review II, R2-P5-tassert-05).
		stopped := make(chan struct{})
		go func() {
			p.Stop()
			p.Stop() // idempotent
			close(stopped)
		}()
		synctest.Wait()
		select {
		case <-stopped:
		default:
			cancel() // let the bubble drain before failing
			t.Fatal("Stop did not return: a reaper outlived it")
		}
	})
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

// TestStartReaperRefusesNonPositiveDurations: StartReaper with an interval
// or a TTL that is not positive starts nothing — no ticker of 0 (which
// panics), and no reaper that would end every handshake at once
// (R2-P6-test-0819).
func TestStartReaperRefusesNonPositiveDurations(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPerExchangePaseProvider(func() *PaseAdapter { return newPaseAdapterOn(nil) })
		defer p.Stop()
		_ = p.Resolve(onExchange(1))
		p.StartReaper(t.Context(), 0, time.Minute)
		p.StartReaper(t.Context(), time.Millisecond, 0)
		p.StartReaper(t.Context(), -time.Millisecond, time.Minute)
		time.Sleep(10 * time.Millisecond)
		synctest.Wait()
		if got := p.Active(); got != 1 {
			t.Fatalf("Active = %d after StartReaper with non-positive durations, want 1", got)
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

// TestPerExchangePaseProvider_ConcurrentStartReapers: of reapers started at
// once each but one is cancelled, so Stop returns.
func TestPerExchangePaseProvider_ConcurrentStartReapers(t *testing.T) {
	t.Parallel()
	for range 200 {
		p := NewPerExchangePaseProvider(nil)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				<-start
				p.StartReaper(context.Background(), time.Hour, time.Hour)
			})
		}
		close(start)
		wg.Wait()
		stopped := make(chan struct{})
		go func() { p.Stop(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("Stop waits for a reaper nobody can cancel")
		}
	}
}
