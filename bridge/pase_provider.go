// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/clockvar"
)

// PerExchangePaseProvider is a [PaseHandlerProvider] that lazily
// allocates a fresh [PaseAdapter] per inbound PASE handshake — one
// initiator's exchange, [HandshakeKey]. It
// enforces the Matter §11.19.7 single-active-PASE-session invariant
// and the 60 s per-exchange hard timeout (Matter §4.13.1.7).
//
// The factory MUST return a fully-configured PaseAdapter (PBKDF
// params + random source + onSessionEstablished callback already
// wired) — the provider only handles the per-exchange isolation. It runs
// under the provider's lock: it must not call the provider, nor block, as
// every other handshake's Resolve waits for it.
//
// Memory model: every Resolve stamps the entry's `lastTouched` so
// stale entries (no Resolve hit within `ttl`) get reaped by the
// optional [PerExchangePaseProvider.StartReaper] background goroutine.
// Operators pairing thousands of distinct commissioners over a
// daemon's lifetime should always wire the reaper; without it the
// adapters map grows unboundedly.
type PerExchangePaseProvider struct {
	clock clockvar.Var // see SetClock
	// mu guards cancel and entries.
	mu       sync.Mutex
	entries  map[HandshakeKey]*paseEntry
	factory  func() *PaseAdapter
	cancel   context.CancelFunc
	reaperWG sync.WaitGroup
}

type paseEntry struct {
	adapter     *PaseAdapter
	lastTouched time.Time
	// expireTimer is the per-exchange 60 s hard-timeout timer started at
	// Resolve-time. Fires Forget(key) when the PASE exchange does
	// not complete within 60 s per Matter §4.13.1.7.
	// Mirrors matter.js packages/protocol/src/session/pase/PaseServer.ts:35
	// `PASE_PAIRING_TIMEOUT = Seconds(60)` at effbe2151.
	expireTimer clock.Timer
}

// SetClock sets the clock the 60 s exchange timeout, the entries' stamps
// and the reaper run on; nil is [clock.System]. Call it before the first
// Resolve.
func (p *PerExchangePaseProvider) SetClock(c clock.Clock) { p.clock.Store(c) }

// NewPerExchangePaseProvider constructs a provider backed by factory.
// A nil factory produces a provider that always returns nil from
// Resolve — equivalent to "no PASE handler", which the SC router
// degrades to a debug-logged drop.
func NewPerExchangePaseProvider(factory func() *PaseAdapter) *PerExchangePaseProvider {
	return &PerExchangePaseProvider{
		entries: make(map[HandshakeKey]*paseEntry),
		factory: factory,
	}
}

// Resolve implements [PaseHandlerProvider]. Returns the existing
// adapter for key, allocating a fresh one via the factory on
// first sighting. Returns nil when the factory is nil or returned
// nil; callers (the SC router) drop the datagram on nil. Every
// successful Resolve refreshes the entry's `lastTouched`.
//
// Concurrency: the Matter §11.19.7 single-active-PASE invariant is
// enforced one layer up by CommissioningWindow.open — only one window
// is open at a time, and PASE traffic outside that window is dropped
// at the SC router. The per-exchange routing here only multiplexes
// datagrams of the SAME active window across retransmits.
//
// 60 s hard timeout per Matter §4.13.1.7: every new exchange starts a
// 60 s timer that ends its entry on expiry. Mirrors
// matter.js PaseServer.ts:37 `PASE_PAIRING_TIMEOUT = Seconds(60)`.
func (p *PerExchangePaseProvider) Resolve(key HandshakeKey) PaseHandler {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.entries[key]; ok {
		e.lastTouched = p.clock.Load().Now()
		return e.adapter
	}
	if p.factory == nil {
		return nil
	}
	a := p.factory()
	if a == nil {
		return nil
	}
	e := &paseEntry{adapter: a, lastTouched: p.clock.Load().Now()}
	// Enforce 60 s per-exchange hard timeout per Matter §4.13.1.7. The timer
	// ends the entry it was started for: one that fired while the entry left
	// must not take the next handshake under the key.
	e.expireTimer = p.clock.Load().AfterFunc(60*time.Second, func() { p.forget(key, e) })
	p.entries[key] = e
	return a
}

// Forget removes the adapter for key so the next
// [Resolve] call allocates a fresh one. Operators wire this from a
// post-Pake3 hook when they want immediate cleanup; production
// daemons typically rely on the TTL reaper instead.
// Also cancels the entry's 60 s hard-timeout timer.
func (p *PerExchangePaseProvider) Forget(key HandshakeKey) { p.forget(key, nil) }

// forget removes key's entry; with only set, while it is that entry.
func (p *PerExchangePaseProvider) forget(key HandshakeKey, only *paseEntry) {
	p.mu.Lock()
	e := p.entries[key]
	if e == nil || (only != nil && e != only) {
		p.mu.Unlock()
		return
	}
	delete(p.entries, key)
	p.mu.Unlock()
	if e.expireTimer != nil {
		e.expireTimer.Stop()
	}
	if e.adapter != nil {
		e.adapter.dropped() // [PaseAdapter.dropped]
	}
}

// Reset drops every per-exchange adapter. Operators call this when
// rotating the underlying PBKDF params so an in-flight commissioner
// cannot complete against the stale transcript.
// Also cancels all pending 60 s hard-timeout timers.
func (p *PerExchangePaseProvider) Reset() {
	p.mu.Lock()
	old := p.entries
	p.entries = make(map[HandshakeKey]*paseEntry)
	p.mu.Unlock()
	for _, e := range old {
		if e.expireTimer != nil {
			e.expireTimer.Stop()
		}
		if e.adapter != nil {
			e.adapter.dropped() // [PaseAdapter.dropped]
		}
	}
}

// Active reports the count of in-flight per-exchange adapters. Test
// helper.
func (p *PerExchangePaseProvider) Active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// StartReaper launches a background goroutine that ticks every
// `interval` and evicts any adapter whose `lastTouched` is older
// than `ttl`. Idempotent — a second StartReaper call cancels the
// previous goroutine before launching a fresh one.
//
// Recommended values: interval = ttl/4, ttl = 60s. PASE exchanges
// that complete cleanly take < 5s; a 60s window comfortably covers
// chip-tool retransmits while keeping the map size bounded.
//
// Pass `ctx.Done()`-cancellation OR call [Stop] to terminate the
// reaper.
func (p *PerExchangePaseProvider) StartReaper(parent context.Context, interval, ttl time.Duration) {
	if interval <= 0 || ttl <= 0 {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	prev := p.cancel
	p.cancel = cancel
	p.mu.Unlock()
	if prev != nil {
		prev() // taken in the same step: of two calls at once neither reaper is lost to Stop
	}

	p.reaperWG.Go(func() {
		t := p.clock.Load().NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C():
				p.reapBefore(now.Add(-ttl))
			}
		}
	})
}

// Stop cancels the background reaper started by [StartReaper] and
// blocks until the goroutine exits. Safe to call when no reaper is
// running. Idempotent.
func (p *PerExchangePaseProvider) Stop() {
	p.mu.Lock()
	cancel := p.cancel
	p.cancel = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.reaperWG.Wait()
}

// reapBefore evicts every entry whose lastTouched is at or before
// the supplied cutoff. Exposed at the package boundary so tests can
// drive eviction without spinning a real ticker.
// Also cancels the 60 s hard-timeout timer for each reaped entry.
func (p *PerExchangePaseProvider) reapBefore(cutoff time.Time) {
	p.mu.Lock()
	var reaped []*paseEntry
	for k, e := range p.entries {
		if !e.lastTouched.After(cutoff) {
			reaped = append(reaped, e)
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()
	for _, e := range reaped {
		if e.expireTimer != nil {
			e.expireTimer.Stop()
		}
		if e.adapter != nil {
			e.adapter.dropped() // [PaseAdapter.dropped]
		}
	}
}
