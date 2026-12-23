// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/observe"
)

// PerExchangeCaseProvider is a [CaseHandlerProvider] that lazily allocates a
// fresh [CaseAdapter] per inbound CASE handshake — one initiator's exchange,
// [HandshakeKey]. It supports concurrent operational sessions by isolating
// responder state per handshake, and keeps a message of one initiator from
// reaching another initiator's responder on the same exchange id. Apple Home
// was observed to open parallel CASE sessions
// (docs/matter-ecosystem-observations.md); a singleton CaseAdapter gets stuck
// in `Finished` after the first successful Sigma3 and rejects every subsequent
// Sigma1 with `ProcessSigma1 already called`.
//
// The factory must return a fresh, fully-configured CaseAdapter on every call (sigma
// responder seeded from the current operational identity, fabric
// verifier, CaseConfig.OnEstablished set). Of two messages of one
// handshake that ask at once, the adapter of one may go unused; its staked id
// goes back ([CaseConfig.OnUnfinished]). Operators rotate
// the underlying identity by replacing the factory closure.
//
// Memory model: one adapter per handshake, for the handshake's lifetime.
// The bridge ends an adapter whose Sigma1 began a handshake with the
// handshake, by its own events — the success report acknowledged or given
// up, the wait for Sigma3 run out, a resumption's wait for the initiator's
// Success ended — through the adapter's place, as one CASE server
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
	// mu guards cancel, entries and era: how often the provider was reset. An
	// adapter made before a reset is not entered after it.
	mu       sync.Mutex
	entries  map[HandshakeKey]*caseEntry
	era      uint64
	factory  func() *CaseAdapter
	cancel   context.CancelFunc
	reaperWG sync.WaitGroup
	// evictObservers are the [PerExchangeCaseProvider.OnEvict]
	// observers, run outside mu.
	evictObservers observe.Listeners[HandshakeKey]
}

// caseEntry is the place of an adapter in its provider: the adapter's from the
// moment it is made ([CaseAdapter].place), whether the provider still holds it
// or not. The provider's lock guards lastTouched and begun.
type caseEntry struct {
	provider *PerExchangeCaseProvider
	key      HandshakeKey
	adapter  *CaseAdapter
	// lastTouched is when the adapter was made, then when a Sigma1 last
	// began a handshake on it: the reaper's and the bound's age.
	lastTouched time.Time
	// begun is set once a Sigma1 began a handshake on the adapter
	// ([caseEntry.began]); only such an entry counts toward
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
	for {
		p.mu.Lock()
		e, era := p.entries[key], p.era
		p.mu.Unlock()
		if e != nil {
			return e.adapter
		}
		if p.factory == nil {
			return nil
		}
		a := p.factory()
		if a == nil {
			return nil
		}
		if p.enter(key, a, era) {
			return a
		}
		a.returnStake()
	}
}

// enter makes a, made in era, key's adapter. It reports false when another
// adapter was entered since, or the provider let go of all of them.
func (p *PerExchangeCaseProvider) enter(key HandshakeKey, a *CaseAdapter, era uint64) bool {
	e := &caseEntry{provider: p, key: key, adapter: a, lastTouched: p.clock.Load().Now()}
	a.place = e
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries[key] != nil || p.era != era {
		return false
	}
	p.entries[key] = e
	return true
}

// heldLocked reports whether e is its key's entry. Caller holds the provider's
// lock.
func (e *caseEntry) heldLocked() bool { return e.provider.entries[e.key] == e }

// held reports whether the provider holds the adapter.
func (e *caseEntry) held() bool {
	e.provider.mu.Lock()
	defer e.provider.mu.Unlock()
	return e.heldLocked()
}

// began follows a Sigma1 that began a handshake on the adapter: the
// entry counts toward the bound from now, its lifetime restarts, and the
// least recently begun other entries go while more than
// [maxCaseHandshakes] are begun.
func (e *caseEntry) began() {
	p := e.provider
	p.mu.Lock()
	if !e.heldLocked() {
		p.mu.Unlock()
		return
	}
	e.begun = true
	e.lastTouched = p.clock.Load().Now()
	var begun []*caseEntry
	for _, other := range p.entries {
		if other.begun && other != e {
			begun = append(begun, other)
		}
	}
	var gone []*caseEntry
	if over := len(begun) + 1 - maxCaseHandshakes; over > 0 {
		slices.SortFunc(begun, func(x, y *caseEntry) int { return x.lastTouched.Compare(y.lastTouched) })
		gone = begun[:over]
		for _, o := range gone {
			delete(p.entries, o.key)
		}
	}
	p.mu.Unlock()
	p.release(gone)
}

// leave takes the adapter out of the provider, if that still holds it — its
// handshake failed or the router ended it — and, when evict, reports the
// eviction. The router's end ([CaseAdapter.endHandshake]) does not: it ended
// the record itself, and a by-key forget after the entry went could reach the
// record of a fresh adapter of the same key.
func (e *caseEntry) leave(evict bool) {
	p := e.provider
	p.mu.Lock()
	held := e.heldLocked()
	if held {
		delete(p.entries, e.key)
	}
	p.mu.Unlock()
	if held && evict {
		p.evicted(e.key)
	}
}

// letGo ends every handshake match picks from outside: its entry goes under
// the lock, so a Resolve from then on meets a fresh adapter, and is released
// after it.
func (p *PerExchangeCaseProvider) letGo(match func(e *caseEntry) bool) {
	var gone []*caseEntry
	p.mu.Lock()
	for k, e := range p.entries {
		if match(e) {
			delete(p.entries, k)
			gone = append(gone, e)
		}
	}
	p.mu.Unlock()
	p.release(gone)
}

// release ends the adapters of gone, which left the table already: the bridge's
// observer drops the router's record only of an adapter its provider no longer
// holds ([CaseAdapter.heldByProvider]). Its staked session id goes back
// ([CaseConfig.OnUnfinished]). The observers run last and without the
// provider's lock, since the bridge's takes the bridge's own.
func (p *PerExchangeCaseProvider) release(gone []*caseEntry) {
	for _, e := range gone {
		e.adapter.returnStake()
	}
	for _, e := range gone {
		p.evicted(e.key)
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
// (packages/protocol/src/session/case/CaseServer.ts:62-65, :97-100 at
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
	p.letGo(func(e *caseEntry) bool { return e.key == key })
}

// Reset drops every per-exchange adapter. Operators call this when
// rotating the underlying identity so an in-flight commissioner
// cannot complete against the stale identity. The eviction observers
// are called for every dropped entry so the Bridge's sigma1Replied map
// is also cleared.
func (p *PerExchangeCaseProvider) Reset() {
	p.mu.Lock()
	p.era++
	p.mu.Unlock()
	p.letGo(func(*caseEntry) bool { return true })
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
				p.reap(ttl)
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

// reap lets go of the entries not stamped for ttl.
func (p *PerExchangeCaseProvider) reap(ttl time.Duration) {
	cutoff := p.clock.Load().Now().Add(-ttl)
	p.letGo(func(e *caseEntry) bool { return e.lastTouched.Before(cutoff) })
}
