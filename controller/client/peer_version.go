// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"sync/atomic"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/schema"
)

// peerStatement is where a node's Matter version comes from: the
// SpecificationVersion of its BasicInformation, which the image holds, and its
// peer, which joins it with what the peer states in a session
// ([peer.Peer.SpecificationVersion]).
type peerStatement struct {
	// basic is BasicInformation's SpecificationVersion, 0 while unknown. The
	// peer reads it, without the node's lock.
	basic atomic.Uint32
	// peer is the node's, nil while it has none; the node's lock guards it.
	peer *peer.Peer
}

// version is the version the node's data is described in. The node's lock is
// held.
func (p *peerStatement) version() *schema.VersionProfile {
	if p.peer != nil {
		return p.peer.Version()
	}
	return schema.VersionProfileNearest(p.basic.Load())
}

// take is a report of BasicInformation's SpecificationVersion. A lower one
// than before is an older firmware put back, and the peer is told
// ([peer.Peer.ForgetSpecificationVersion]). The node's lock is held.
func (p *peerStatement) take(version uint32) {
	if before := p.basic.Swap(version); version < before && p.peer != nil {
		p.peer.ForgetSpecificationVersion()
	}
}

// describe takes the version the peer states now: after a session, whose
// parameters may state another one than the image is described in. What it
// changes is stored and delivered as an applied report's is, in the node's
// order.
func (n *Node) describe() {
	n.mu.Lock()
	if n.s == nil || !n.s.describe() {
		n.mu.Unlock()
		return
	}
	n.s.applyPendingChanges()
	n.s.emitPendingStructureEvents()
	em, saves := n.s.takeEmissions(), n.s.takeSaves()
	if !n.frozen {
		n.props = nil
	}
	n.jobs.add(func() {
		n.persist.write(saves)
		n.deliver(n.values(), em, false)
	})
	n.mu.Unlock()
}
