// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/controller/client"
)

// otaHandoffs count the update manager's NodeDeleted calls that the node observers
// handed to goroutines (ota.go observeOTA, decision 219). Close waits for them, within
// its ctx: released earlier, it could return while the manager still changes its state
// for a deleted node (review II, R2-C2-conc-2301).
//
// A NodeDeleted reports nothing for its own node, but its queue run may report
// another node's update failed. A host that calls Close from that report, or blocks in
// it, waits for the call it stands in until Close's ctx ends.
type otaHandoffs struct {
	mu     sync.Mutex
	closed bool
	open   int           // calls that have not returned
	idle   chan struct{} // closed when open reaches 0 while Close waits

	// lastPeers holds, per node id, the address that node's observers hand
	// NodeDeleted (ota.go observeOTA): set by every observer that saw the node
	// with an address, and seeded by startOTA for the nodes the registry
	// restored, so a node no hook saw is still forgotten (review II,
	// R2-C2-fsm-2302).
	lastPeers sync.Map // string → *atomic.Pointer[exchange.PeerAddress]
}

// cell is node id's address cell, made on first use.
func (h *otaHandoffs) cell(id string) *atomic.Pointer[client.PeerAddress] {
	v, _ := h.lastPeers.LoadOrStore(id, &atomic.Pointer[client.PeerAddress]{})
	cell, _ := v.(*atomic.Pointer[client.PeerAddress])
	return cell
}

// take drops node id's cell once its Deleted ran and returns the address
// it held, nil when none was seen.
func (h *otaHandoffs) take(id string) *client.PeerAddress {
	v, ok := h.lastPeers.LoadAndDelete(id)
	if !ok {
		return nil
	}
	cell, _ := v.(*atomic.Pointer[client.PeerAddress])
	return cell.Load()
}

// seed gives node id's cell the address p unless an observer set one
// already.
func (h *otaHandoffs) seed(id string, p client.PeerAddress) {
	h.cell(id).CompareAndSwap(nil, &p)
}

// start counts a call; false once Close began, and the call is not made.
func (h *otaHandoffs) start() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.open++
	return true
}

// done notes that a call returned.
func (h *otaHandoffs) done() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.open--
	if h.open == 0 && h.idle != nil {
		close(h.idle)
		h.idle = nil
	}
}

// close refuses further hand-offs and waits, within ctx, until every call
// returned.
func (h *otaHandoffs) close(ctx context.Context) {
	h.mu.Lock()
	h.closed = true
	if h.open == 0 {
		h.mu.Unlock()
		return
	}
	if h.idle == nil {
		h.idle = make(chan struct{})
	}
	idle := h.idle
	h.mu.Unlock()
	select {
	case <-idle:
	case <-ctx.Done():
	}
}
