// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"context"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/datatype"
)

// Store keeps peer descriptors across restarts. A peer saves its
// descriptor whenever it changes — matter.js emits Peer.updated
// (Peer.ts:99-106, :566-570 at effbe2151) for the node layer to persist;
// here the peer calls the store itself. A store error is logged, never fatal, as
// matter.js logs a rejected save worker (general/src/util/Multiplex.ts:41-47).
//
// Every method takes the caller's context first; a store that does I/O
// bounds it by ctx.
type Store interface {
	// LoadPeers returns the descriptors stored for a fabric.
	LoadPeers(ctx context.Context, fabricIndex datatype.FabricIndex) ([]Descriptor, error)
	// SavePeer stores d, replacing the peer's earlier descriptor.
	SavePeer(ctx context.Context, d Descriptor) error
	// DeletePeer removes the peer's descriptor.
	DeletePeer(ctx context.Context, addr exchange.PeerAddress) error
}

// MemoryStore is a [Store] in memory. The zero value is ready to use; it
// is safe for concurrent use.
type MemoryStore struct {
	// mu guards peers and saves.
	mu    sync.Mutex
	peers map[exchange.PeerAddress]Descriptor
	saves int
}

// LoadPeers implements [Store], in node id order.
func (s *MemoryStore) LoadPeers(_ context.Context, fabricIndex datatype.FabricIndex) ([]Descriptor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Descriptor
	for addr, d := range s.peers {
		if addr.FabricIndex == fabricIndex {
			out = append(out, d.clone())
		}
	}
	slices.SortFunc(out, func(a, b Descriptor) int {
		switch {
		case a.Address.NodeID < b.Address.NodeID:
			return -1
		case a.Address.NodeID > b.Address.NodeID:
			return 1
		}
		return 0
	})
	return out, nil
}

// SavePeer implements [Store].
func (s *MemoryStore) SavePeer(_ context.Context, d Descriptor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peers == nil {
		s.peers = make(map[exchange.PeerAddress]Descriptor)
	}
	s.peers[d.Address] = d.clone()
	s.saves++
	return nil
}

// DeletePeer implements [Store].
func (s *MemoryStore) DeletePeer(_ context.Context, addr exchange.PeerAddress) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.peers, addr)
	return nil
}

// Saves is the number of SavePeer calls so far.
func (s *MemoryStore) Saves() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saves
}
