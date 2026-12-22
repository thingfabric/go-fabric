// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/clockvar"
)

// PerExchangePaseProvider is a [PaseHandlerProvider] that gives every PASE
// pairing — one initiator's exchange, [HandshakeKey] — a [PaseAdapter] of its
// own, and lets it go when the pairing's minute ran out: the
// [pasePairingTimeout] the bridge's claim runs for too. It does not bound the
// pairings itself: the bridge runs one at a time
// ([Bridge.AttachPaseHandlerProvider]).
//
// The factory makes the adapter. It runs under the provider's lock: it must
// not call the provider, nor block, as every other Resolve waits for it.
type PerExchangePaseProvider struct {
	clock   clockvar.Var // see SetClock
	factory func() *PaseAdapter

	mu      sync.Mutex // guards entries
	entries map[HandshakeKey]*paseEntry
}

type paseEntry struct {
	adapter *PaseAdapter
	// expiry lets the entry go when the pairing's time ran out.
	expiry clock.Timer
}

// end stops the entry's timer and ends its pairing; the entry left the
// provider.
func (e *paseEntry) end() {
	e.expiry.Stop()
	e.adapter.dropped()
}

// SetClock sets the clock the pairings' time runs on; nil is [clock.System].
// Call it before the first Resolve.
func (p *PerExchangePaseProvider) SetClock(c clock.Clock) { p.clock.Store(c) }

// NewPerExchangePaseProvider constructs a provider backed by factory. A nil
// factory resolves no handler.
func NewPerExchangePaseProvider(factory func() *PaseAdapter) *PerExchangePaseProvider {
	return &PerExchangePaseProvider{
		entries: make(map[HandshakeKey]*paseEntry),
		factory: factory,
	}
}

// Resolve implements [PaseHandlerProvider]: the adapter of key's pairing,
// made on first sight. It is nil when the factory is nil or made none.
//
// The adapter's time runs from here, as matter.js starts its timer when it
// takes a pairing request (packages/protocol/src/session/pase/PaseServer.ts:35,
// :129-138 at effbe2151), and a further Resolve does not extend it.
func (p *PerExchangePaseProvider) Resolve(key HandshakeKey) PaseHandler {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.entries[key]; ok {
		return e.adapter
	}
	if p.factory == nil {
		return nil
	}
	a := p.factory()
	if a == nil {
		return nil
	}
	e := &paseEntry{adapter: a}
	// The timer ends the entry it was started for: one that fired while the
	// entry left must not take the next pairing under the key.
	e.expiry = p.clock.Load().AfterFunc(pasePairingTimeout, func() { p.forget(key, e) })
	p.entries[key] = e
	return a
}

// Forget ends key's pairing: the next [PerExchangePaseProvider.Resolve]
// makes a fresh adapter.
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
	e.end()
}

// Reset ends every pairing. A host calls it when the acceptor goes — its
// window closed, its PBKDF parameters changed, the host stops.
func (p *PerExchangePaseProvider) Reset() {
	p.mu.Lock()
	old := p.entries
	p.entries = make(map[HandshakeKey]*paseEntry)
	p.mu.Unlock()
	for _, e := range old {
		e.end()
	}
}

// Active reports how many adapters the provider holds.
func (p *PerExchangePaseProvider) Active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}
