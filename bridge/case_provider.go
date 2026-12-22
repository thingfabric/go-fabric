// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/observe"
)

// PerExchangeCaseProvider is a [CaseHandlerProvider] that lazily
// allocates a fresh [CaseAdapter] per inbound CASE handshake — one
// initiator's exchange, [HandshakeKey]. It supports concurrent
// operational sessions by isolating responder state per handshake, and
// keeps a message of one initiator from reaching another initiator's
// responder on the same exchange id — Apple Home opens parallel CASE sessions from
// the iPhone (IPv6) and HomePod (IPv4); a singleton CaseAdapter
// gets stuck in `Finished` after the first successful Sigma3 and
// rejects every subsequent Sigma1 with `ProcessSigma1 already called`.
//
// The factory MUST return a fully-configured CaseAdapter (sigma
// responder seeded from the current operational identity, fabric
// verifier, SetOnEstablished callback wired). It runs under the provider's
// lock: it must not call the provider, nor block, as every other
// handshake's Resolve waits for it. Operators rotate
// the underlying identity by replacing the factory closure.
//
// Memory model: one adapter per handshake, for the handshake's lifetime.
// The bridge ends an adapter whose Sigma1 began a handshake with the
// handshake, by its own events — the success report acknowledged or given
// up, the wait for Sigma3 run out, a resumption's wait for the initiator's
// Success ended — through the adapter's provider hook, as one CASE server
// run ends in matter.js: the run's state is its locals, the server object
// holds only #sessions and #fabrics, and every end goes through
// the run's finally (packages/protocol/src/session/case/CaseServer.ts:54-55,
// :62-102, :97-100 at effbe2151). An entry is stamped when it is made and
// when a Sigma1 begins a handshake on it, and entries not stamped within
// `ttl` are reaped by the optional [PerExchangeCaseProvider.StartReaper]
// background goroutine: the backstop for an adapter no event ends, its TTL
// set above the bridge's longest event deadline (node does so). Daemons
// should always wire the reaper; without it an adapter whose handshake no
// event ends stays.
//
// The eviction observers ([PerExchangeCaseProvider.OnEvict]) are called
// for every entry the provider lets go but one the bridge ended itself
// ([CaseAdapter.endHandshake]) — [Bridge.AttachCaseHandlerProvider]
// registers [Bridge.ForgetSigma1Replied] there, so the handshake's state outside the
// provider (the router's record, a connection's hold, the replies it still
// retransmits) goes with an adapter the reaper, Forget, Reset, the bound or
// a failed step take.
type PerExchangeCaseProvider struct {
	clock clockvar.Var // see SetClock
	// mu guards cancel and entries.
	mu       sync.Mutex
	entries  map[HandshakeKey]*caseEntry
	factory  func() *CaseAdapter
	cancel   context.CancelFunc
	reaperWG sync.WaitGroup
	// evictObservers are the [PerExchangeCaseProvider.OnEvict]
	// observers, run outside mu.
	evictObservers observe.Listeners[HandshakeKey]
}

type caseEntry struct {
	adapter *CaseAdapter
	// lastTouched is when the adapter was made, then when a Sigma1 last
	// began a handshake on it: the reaper's and the bound's age.
	lastTouched time.Time
	// begun is set once a Sigma1 began a handshake on the adapter
	// ([PerExchangeCaseProvider.began]); only such an entry counts toward
	// [maxCaseHandshakes] and can lose its place.
	begun bool
}

// SetClock sets the clock the entries are stamped and reaped on; nil is
// [clock.System]. Call it before [PerExchangeCaseProvider.StartReaper].
func (p *PerExchangeCaseProvider) SetClock(c clock.Clock) { p.clock.Store(c) }

// NewPerExchangeCaseProvider constructs a provider backed by factory.
// A nil factory produces a provider that always returns nil from
// Resolve — equivalent to "no CASE handler", which the SC router
// degrades to a debug-logged drop.
func NewPerExchangeCaseProvider(factory func() *CaseAdapter) *PerExchangeCaseProvider {
	return &PerExchangeCaseProvider{
		entries: make(map[HandshakeKey]*caseEntry),
		factory: factory,
	}
}

// Resolve implements [CaseHandlerProvider]. Returns the existing
// adapter for key, allocating a fresh one via the factory on first
// sighting. Returns nil when the factory is nil or returned nil;
// callers (the SC router) drop the datagram on nil.
//
// The provider holds at most [maxCaseHandshakes] adapters whose Sigma1
// began a handshake: once a new adapter's Sigma1 began one, the least
// recently begun adapter goes as a reaped one goes (review II,
// R2-P3-dr-dev-03). A new adapter takes nobody's place while its Sigma1 is
// judged — one that begins nothing leaves on its own
// ([CaseAdapter.handshakeFailed]) — so a Sigma1 without a handshake ends no
// handshake in progress (R2-P6-sec-0301). Until then the adapters exceed
// the bound by at most the Sigma1s being judged. A Resolve of a held key
// does not extend the adapter's lifetime: that runs from the Sigma1 that
// began its handshake (U4-fr-sec-1).
func (p *PerExchangeCaseProvider) Resolve(key HandshakeKey) CaseHandler {
	p.mu.Lock()
	if e, ok := p.entries[key]; ok {
		p.mu.Unlock()
		return e.adapter
	}
	if p.factory == nil {
		p.mu.Unlock()
		return nil
	}
	a := p.factory()
	if a == nil {
		p.mu.Unlock()
		return nil
	}
	a.setDetach(func(evict bool) { p.drop(key, a, evict) })
	a.setOnBegun(func() { p.began(key, a) })
	p.entries[key] = &caseEntry{adapter: a, lastTouched: p.clock.Load().Now()}
	p.mu.Unlock()
	return a
}

// began follows a Sigma1 that began a handshake on a, key's adapter: the
// entry counts toward the bound from now, its lifetime restarts, and the
// least recently begun entries other than key's go while more than
// [maxCaseHandshakes] are begun.
func (p *PerExchangeCaseProvider) began(key HandshakeKey, a *CaseAdapter) {
	p.mu.Lock()
	e, ok := p.entries[key]
	if !ok || e.adapter != a {
		p.mu.Unlock()
		return
	}
	e.begun = true
	e.lastTouched = p.clock.Load().Now()
	var (
		evictedKeys []HandshakeKey
		gone        []*caseEntry
	)
	for p.begunLocked() > maxCaseHandshakes {
		k, oldest := p.leastRecentlyBegunLocked(key)
		if oldest == nil {
			break
		}
		delete(p.entries, k)
		evictedKeys = append(evictedKeys, k)
		gone = append(gone, oldest)
	}
	p.mu.Unlock()
	dropped(gone)
	for _, k := range evictedKeys {
		p.evicted(k)
	}
}

// begunLocked counts the entries whose Sigma1 began a handshake. The
// caller holds p.mu.
func (p *PerExchangeCaseProvider) begunLocked() int {
	n := 0
	for _, e := range p.entries {
		if e.begun {
			n++
		}
	}
	return n
}

// leastRecentlyBegunLocked returns the begun entry other than keep's that
// was touched longest ago, and its key; nil when there is none. The caller
// holds p.mu.
func (p *PerExchangeCaseProvider) leastRecentlyBegunLocked(keep HandshakeKey) (HandshakeKey, *caseEntry) {
	var (
		oldestKey HandshakeKey
		oldest    *caseEntry
	)
	for k, e := range p.entries {
		if !e.begun || k == keep {
			continue
		}
		if oldest == nil || e.lastTouched.Before(oldest.lastTouched) {
			oldestKey, oldest = k, e
		}
	}
	return oldestKey, oldest
}

// drop removes key's entry when it still holds a — the adapter's handshake
// failed ([CaseAdapter.SetOnUnfinished]) or the router ended it — and, when
// evict, reports the eviction. The router's end ([CaseAdapter.endHandshake])
// does not: it ended the record itself, and a by-key forget after the entry
// went could reach the record of a fresh adapter of the same key.
func (p *PerExchangeCaseProvider) drop(key HandshakeKey, a *CaseAdapter, evict bool) {
	p.mu.Lock()
	e, ok := p.entries[key]
	if !ok || e.adapter != a {
		p.mu.Unlock()
		return
	}
	delete(p.entries, key)
	p.mu.Unlock()
	a.markLeft()
	if evict {
		p.evicted(key)
	}
}

// dropped marks each adapter the provider let go as gone
// ([CaseAdapter.markLeft]) and returns its staked session id
// ([CaseAdapter.SetOnUnfinished]). Called without p.mu, before the
// eviction hook runs.
func dropped(entries []*caseEntry) {
	for _, e := range entries {
		if e != nil && e.adapter != nil {
			e.adapter.markLeft()
			e.adapter.releaseStakedID()
		}
	}
}

// OnEvict registers fn as an eviction observer and returns the function
// that removes it. fn is called, outside the provider's lock and with the
// observers in registration order, for every entry the provider lets go,
// but for an adapter whose handshake the bridge ended itself — its record
// is gone already. [Bridge.AttachCaseHandlerProvider] registers
// [Bridge.ForgetSigma1Replied],
// so the router's record of the handshake, which the bridge owns, ends with
// the adapter: in matter.js the handshake's state is the CASE server run's
// own, and the run's finally releases it whichever way the run ended
// (packages/protocol/src/session/case/CaseServer.ts:54-55, :97-100 at
// effbe2151); here the record and the adapter are two objects, and this hook
// and the adapter's end by the bridge ([CaseAdapter.endHandshake]) keep
// them one lifetime. A panicking observer is logged and contained. A nil
// fn registers nothing.
func (p *PerExchangeCaseProvider) OnEvict(fn func(key HandshakeKey)) (stop func()) {
	return p.evictObservers.Add(fn)
}

// evicted tells the eviction observers that key's entry went.
func (p *PerExchangeCaseProvider) evicted(key HandshakeKey) {
	p.evictObservers.Emit(nil, "bridge.case_provider.evict_observer_panic", "case_handshake_evicted", key)
}

// Forget removes the adapter for key so the next [Resolve]
// allocates a fresh one. The bridge ends a handshake's adapter by the
// handshake's own events already; Forget ends one from outside, as the
// reaper does. The eviction hook runs as for a reaped adapter,
// so the handshake's state outside the provider — the router's record, its
// unsecured window, a connection's hold — goes with it (review II,
// N3-findev-2).
func (p *PerExchangeCaseProvider) Forget(key HandshakeKey) {
	p.mu.Lock()
	e, ok := p.entries[key]
	delete(p.entries, key)
	p.mu.Unlock()
	if !ok {
		return
	}
	dropped([]*caseEntry{e})
	p.evicted(key)
}

// Reset drops every per-exchange adapter. Operators call this when
// rotating the underlying identity so an in-flight commissioner
// cannot complete against the stale identity. The eviction observers
// are called for every dropped entry so the Bridge's sigma1Replied map
// is also cleared.
func (p *PerExchangeCaseProvider) Reset() {
	p.mu.Lock()
	evicted := make([]HandshakeKey, 0, len(p.entries))
	gone := make([]*caseEntry, 0, len(p.entries))
	for k, e := range p.entries {
		delete(p.entries, k)
		evicted = append(evicted, k)
		gone = append(gone, e)
	}
	p.mu.Unlock()
	dropped(gone)
	for _, id := range evicted {
		p.evicted(id)
	}
}

// Active reports the count of in-flight per-exchange adapters. Test
// helper.
func (p *PerExchangeCaseProvider) Active() int {
	p.mu.Lock()
	n := len(p.entries)
	p.mu.Unlock()
	return n
}

// StartReaper spawns a background goroutine that drops adapters
// untouched for `ttl`, scanning every `interval`. Cancel via
// [PerExchangeCaseProvider.StopReaper]. Calling twice without an
// intervening Stop is a no-op.
func (p *PerExchangeCaseProvider) StartReaper(parent context.Context, interval, ttl time.Duration) {
	p.mu.Lock()
	if p.cancel != nil {
		p.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	p.cancel = cancel
	p.mu.Unlock()

	p.reaperWG.Go(func() {
		t := p.clock.Load().NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C():
				p.reapLocked(ttl)
			}
		}
	})
}

// StopReaper stops the reaper goroutine and waits for it to exit.
func (p *PerExchangeCaseProvider) StopReaper() {
	p.mu.Lock()
	cancel := p.cancel
	p.cancel = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.reaperWG.Wait()
}

func (p *PerExchangeCaseProvider) reapLocked(ttl time.Duration) {
	cutoff := p.clock.Load().Now().Add(-ttl)
	p.mu.Lock()
	var (
		evicted []HandshakeKey
		gone    []*caseEntry
	)
	for k, e := range p.entries {
		if e.lastTouched.Before(cutoff) {
			delete(p.entries, k)
			evicted = append(evicted, k)
			gone = append(gone, e)
		}
	}
	p.mu.Unlock()
	dropped(gone)
	// The observers run outside the lock; the bridge's
	// (ForgetSigma1Replied) acquires the bridge's write lock and must not
	// nest inside our mutex.
	for _, id := range evicted {
		p.evicted(id)
	}
}
