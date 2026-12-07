// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/client/exchange"
)

// otaHandoffs are the update manager's NodeDeleted calls the node
// observers handed to goroutines (ota.go observeOTA, decision 219). Close waits for
// each, within its ctx, until its NodeDeleted returned — the only release.
// Since C-17 NodeDeleted reports no event for the deleted node — its
// queued update ends silently (#forgetPeer,
// SoftwareUpdateManager.ts:312-342 at db91886c) — but its queue run may
// still report another node's update failed (a stalled update whose
// consent is gone, reset at that run): that callback runs on the
// hand-off goroutine, and it releases no hand-off — not even the other
// node's, whose own NodeDeleted may still be running (review II,
// R2-C2-conc-2301). A host that calls Close from it, or blocks in it,
// waits for this hand-off until Close's ctx ends (the class of
// R2-P6-conc-2301 and -err-2317). That bound is kept rather than
// releasing the hand-off before NodeDeleted: released first, Close could
// return while the manager still changes its state for the deleted node.
type otaHandoffs struct {
	mu      sync.Mutex
	closed  bool
	pending map[exchange.PeerAddress][]*otaHandoff // per peer, in hand-off order
	open    int                                    // hand-offs not yet released
	idle    chan struct{}                          // closed when open reaches 0 while Close waits

	// lastPeers holds, per node id, the address that node's observers hand
	// NodeDeleted (ota.go observeOTA): set by every observer that saw the node
	// with an address, and seeded by startOTA for the nodes the registry
	// restored, so a node no hook saw is still forgotten (review II,
	// R2-C2-fsm-2302).
	lastPeers sync.Map // string → *atomic.Pointer[exchange.PeerAddress]
}

// cell is node id's address cell, made on first use.
func (h *otaHandoffs) cell(id string) *atomic.Pointer[exchange.PeerAddress] {
	v, _ := h.lastPeers.LoadOrStore(id, &atomic.Pointer[exchange.PeerAddress]{})
	cell, _ := v.(*atomic.Pointer[exchange.PeerAddress])
	return cell
}

// take drops node id's cell once its Deleted ran and returns the address
// it held, nil when none was seen.
func (h *otaHandoffs) take(id string) *exchange.PeerAddress {
	v, ok := h.lastPeers.LoadAndDelete(id)
	if !ok {
		return nil
	}
	cell, _ := v.(*atomic.Pointer[exchange.PeerAddress])
	return cell.Load()
}

// seed gives node id's cell the address p unless an observer set one
// already.
func (h *otaHandoffs) seed(id string, p exchange.PeerAddress) {
	h.cell(id).CompareAndSwap(nil, &p)
}

// otaHandoff is one NodeDeleted call; released once it returned or
// reached a host callback of its peer.
type otaHandoff struct{ released bool }

// start registers a hand-off for p; nil once Close began.
func (h *otaHandoffs) start(p exchange.PeerAddress) *otaHandoff {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	if h.pending == nil {
		h.pending = map[exchange.PeerAddress][]*otaHandoff{}
	}
	o := &otaHandoff{}
	h.pending[p] = append(h.pending[p], o)
	h.open++
	return o
}

// release releases o; the caller holds h.mu.
func (h *otaHandoffs) releaseLocked(p exchange.PeerAddress, o *otaHandoff) {
	if o.released {
		return
	}
	o.released = true
	list := h.pending[p]
	for i, x := range list {
		if x == o {
			h.pending[p] = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(h.pending[p]) == 0 {
		delete(h.pending, p)
	}
	h.open--
	if h.open == 0 && h.idle != nil {
		close(h.idle)
		h.idle = nil
	}
}

// done releases o: its NodeDeleted returned.
func (h *otaHandoffs) done(p exchange.PeerAddress, o *otaHandoff) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.releaseLocked(p, o)
}

// close refuses further hand-offs and waits, within ctx, until every one
// was released.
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
