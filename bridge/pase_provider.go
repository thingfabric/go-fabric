// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"sync/atomic"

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

	// window is the generation of the window it serves
	// ([PerExchangePaseProvider.Opened]).
	window atomic.Uint64

	mu      sync.Mutex // guards entries and closed
	entries map[HandshakeKey]*paseEntry
	closed  bool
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
// made on first sight and again once that pairing is over. It is nil when the
// factory is nil or made none, and after [PerExchangePaseProvider.Close].
//
// The adapter's time runs from here, as matter.js starts its timer when it
// takes a pairing request (packages/protocol/src/session/pase/PaseServer.ts:35,
// :129-138 at effbe2151), and a further Resolve does not extend it.
func (p *PerExchangePaseProvider) Resolve(key HandshakeKey) PaseHandler {
	var over *paseEntry
	defer func() {
		if over != nil {
			over.end()
		}
	}()
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.entries[key]; ok {
		if !e.adapter.isSpent() {
			return e.adapter
		}
		delete(p.entries, key)
		over = e
	}
	if p.factory == nil || p.closed {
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

// Close implements [PaseAcceptor]: it ends every pairing and takes none from
// then on.
func (p *PerExchangePaseProvider) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.Reset()
}

// Reset ends every pairing; the provider takes further ones.
func (p *PerExchangePaseProvider) Reset() {
	p.mu.Lock()
	old := p.entries
	p.entries = make(map[HandshakeKey]*paseEntry)
	p.mu.Unlock()
	for _, e := range old {
		e.end()
	}
}

// Opened implements [PaseAcceptor].
func (p *PerExchangePaseProvider) Opened(generation uint64) { p.window.Store(generation) }

// Window is the generation of the commissioning window the provider serves
// ([WindowState].Generation), 0 until one opened with it.
func (p *PerExchangePaseProvider) Window() uint64 { return p.window.Load() }

// Active reports how many adapters the provider holds.
func (p *PerExchangePaseProvider) Active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}
