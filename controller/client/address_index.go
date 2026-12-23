// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"cmp"
	"slices"
	"sync"
)

// addressIndex finds the registry's nodes by their peer address
// ([Node.PeerAddress]). A node enters it with [Registry.add] and leaves it with
// [Registry.drop]. Meanwhile its address changes with a commissioning, a
// decommission or an erase, and the node tells the index under its own lock,
// together with the change ([Node.readdressedLocked]).
//
// Two nodes may have one address: the peer that had it was given up and its
// node is still here. The one that joined first is found.
type addressIndex struct {
	// mu guards the fields below. It is taken under a node's or the
	// registry's lock, and nothing is taken under it.
	mu      sync.Mutex
	entered uint64
	members map[*Node]*addressed
	nodes   map[PeerAddress][]*addressed // each in the order they joined
}

// addressed is a node of the index and where it stands there.
type addressed struct {
	node   *Node
	joined uint64
	addr   *PeerAddress // nil without one
}

// enter takes n in with addr. The caller holds n.mu.
func (x *addressIndex) enter(n *Node, addr *PeerAddress) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.members == nil {
		x.members, x.nodes = map[*Node]*addressed{}, map[PeerAddress][]*addressed{}
	}
	x.entered++
	a := &addressed{node: n, joined: x.entered}
	x.members[n] = a
	x.placeLocked(a, addr)
}

// move gives n the address addr; one that is not in the index stays out. The
// caller holds n.mu.
func (x *addressIndex) move(n *Node, addr *PeerAddress) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if a := x.members[n]; a != nil {
		x.placeLocked(a, addr)
	}
}

// leave takes n out.
func (x *addressIndex) leave(n *Node) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if a := x.members[n]; a != nil {
		x.placeLocked(a, nil)
		delete(x.members, n)
	}
}

func (x *addressIndex) placeLocked(a *addressed, addr *PeerAddress) {
	if a.addr == addr || a.addr != nil && addr != nil && *a.addr == *addr {
		return
	}
	if a.addr != nil {
		rest := slices.DeleteFunc(x.nodes[*a.addr], func(o *addressed) bool { return o == a })
		if len(rest) == 0 {
			delete(x.nodes, *a.addr)
		} else {
			x.nodes[*a.addr] = rest
		}
		a.addr = nil
	}
	if addr != nil {
		at := *addr
		a.addr = &at
		x.nodes[at] = append(x.nodes[at], a)
		slices.SortFunc(x.nodes[at], func(l, r *addressed) int { return cmp.Compare(l.joined, r.joined) })
	}
}

// find is the node with address addr other than but, nil for none.
func (x *addressIndex) find(addr PeerAddress, but *Node) *Node {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, a := range x.nodes[addr] {
		if a.node != but {
			return a.node
		}
	}
	return nil
}

// enterIndex enters n with the address it has now.
func (n *Node) enterIndex(x *addressIndex) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	x.enter(n, n.peerAddressLocked())
}

// readdressedLocked tells the registry's index the address n has now. The
// caller holds n.mu and changed the record.
func (n *Node) readdressedLocked() {
	if n.owner != nil {
		n.owner.addresses.move(n, n.peerAddressLocked())
	}
}
