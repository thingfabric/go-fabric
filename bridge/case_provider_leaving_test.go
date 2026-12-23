// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestCaseProviderEndsAnAdapterOnce holds what each way out of the provider
// does with the adapter: its staked session id goes back once, and the
// eviction observers hear of it once — but not when the router ended the
// handshake, whose record is gone already. An observer finds the adapter no
// longer held and may use the provider.
func TestCaseProviderEndsAnAdapterOnce(t *testing.T) {
	t.Parallel()
	key := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	for name, tc := range map[string]struct {
		end      func(p *PerExchangeCaseProvider, clk *clocktest.Fake, a *CaseAdapter)
		observed int
	}{
		"forgotten":             {func(p *PerExchangeCaseProvider, _ *clocktest.Fake, _ *CaseAdapter) { p.Forget(key) }, 1},
		"reset":                 {func(p *PerExchangeCaseProvider, _ *clocktest.Fake, _ *CaseAdapter) { p.Reset() }, 1},
		"failed":                {func(_ *PerExchangeCaseProvider, _ *clocktest.Fake, a *CaseAdapter) { a.handshakeFailed() }, 1},
		"ended by the router":   {func(_ *PerExchangeCaseProvider, _ *clocktest.Fake, a *CaseAdapter) { a.endHandshake(false) }, 0},
		"past its time to live": {func(p *PerExchangeCaseProvider, clk *clocktest.Fake, _ *CaseAdapter) { reapEvery(t, p, clk) }, 1},
		"the bound": {func(p *PerExchangeCaseProvider, clk *clocktest.Fake, _ *CaseAdapter) {
			for i := range maxCaseHandshakes {
				clk.Advance(time.Millisecond)
				p.Resolve(HandshakeKey{InitiatorNodeID: datatype.NodeID(0x2000 + i), ExchangeID: 1}).(*CaseAdapter).sigma1BeganHandshake()
			}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			released := map[*CaseAdapter]int{}
			p := NewPerExchangeCaseProvider(func() *CaseAdapter {
				a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionID: 0x2000}})
				a.setOnUnfinished(func(datatype.SessionID) { released[a]++ })
				return a
			})
			clk := clocktest.New(time.Unix(1_700_000_000, 0))
			p.SetClock(clk)
			a := p.Resolve(key).(*CaseAdapter)
			a.sigma1BeganHandshake()
			observed := 0
			p.OnEvict(func(k HandshakeKey) {
				if k != key {
					t.Errorf("%v evicted", k)
				}
				observed++
				if a.heldByProvider() {
					t.Error("an observer finds the evicted adapter held")
				}
				if p.Resolve(key) == CaseHandler(a) {
					t.Error("a Resolve after the end answers with the ended adapter")
				}
			})
			tc.end(p, clk, a)
			p.Forget(HandshakeKey{InitiatorNodeID: 0x9999, ExchangeID: 1}) // none of its own
			a.releaseStakedID()                                            // idempotent
			if released[a] != 1 || observed != tc.observed {
				t.Errorf("staked id released %d times, %d evictions observed; want 1 and %d", released[a], observed, tc.observed)
			}
			if a.heldByProvider() {
				t.Error("the adapter is still held")
			}
		})
	}
}

// reapEvery runs p's reaper over an hour of clk.
func reapEvery(t *testing.T, p *PerExchangeCaseProvider, clk *clocktest.Fake) {
	t.Helper()
	gone := make(chan struct{}, 1)
	stop := p.OnEvict(func(HandshakeKey) { gone <- struct{}{} })
	defer stop()
	p.StartReaper(t.Context(), time.Minute, 30*time.Minute)
	defer p.StopReaper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		clk.Advance(time.Minute)
		select {
		case <-gone:
			return
		case <-time.After(time.Millisecond):
		}
	}
	t.Error("the reaper let nothing go")
}

// TestCaseProviderBoundSparesTheNewestAndTheUnbegun: the handshake that just
// began never loses the place it takes, also when others began at the same
// instant, and an adapter whose Sigma1 is still judged is none of the bound's.
func TestCaseProviderBoundSparesTheNewestAndTheUnbegun(t *testing.T) {
	t.Parallel()
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{}) })
	p.SetClock(clocktest.New(time.Unix(1_700_000_000, 0))) // stands still: every age is the same
	judged := HandshakeKey{InitiatorNodeID: 1, ExchangeID: 1}
	waiting := p.Resolve(judged)
	for i := range 3 * maxCaseHandshakes {
		key := HandshakeKey{InitiatorNodeID: datatype.NodeID(0x1000 + i), ExchangeID: 1}
		a := p.Resolve(key).(*CaseAdapter)
		a.sigma1BeganHandshake()
		if p.Resolve(key) != CaseHandler(a) {
			t.Fatalf("handshake %d lost the place it just took", i)
		}
	}
	if p.Resolve(judged) != waiting {
		t.Error("an adapter that began nothing lost its place")
	}
	if got := p.Active(); got != maxCaseHandshakes+1 {
		t.Errorf("%d adapters held, want the bound and the one judged", got)
	}
}

// TestCaseProviderAgesFromTheBeginning: the time to live runs from the Sigma1
// that began the handshake; a later Resolve of the key does not extend it.
func TestCaseProviderAgesFromTheBeginning(t *testing.T) {
	t.Parallel()
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{}) })
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	p.SetClock(clk)
	key := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	a := p.Resolve(key).(*CaseAdapter)
	clk.Advance(40 * time.Second)
	a.sigma1BeganHandshake()
	clk.Advance(40 * time.Second)
	p.Resolve(key)
	p.reap(time.Minute)
	if p.Active() != 1 {
		t.Fatal("reaped 40 s after its handshake began")
	}
	clk.Advance(21 * time.Second)
	p.reap(time.Minute)
	if p.Active() != 0 {
		t.Fatal("kept 61 s after its handshake began, for a Resolve in between")
	}
}
