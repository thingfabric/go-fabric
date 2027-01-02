// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// WatchingICD reports whether c watches n's ICD Check-Ins.
func WatchingICD(c *Controller, n *client.Node) bool { return c.watchingICD(n) }

// ReachProbe hands c's reachability recorder an address monitor run of
// n, as the peer's observer does.
func ReachProbe(c *Controller, n *client.Node, r peer.Reachability) {
	if a, ok := n.PeerAddress(); ok {
		c.reach.probe(a, r)
	}
}

// ReachRecorded reports whether c's reachability recorder holds a record
// of the node with operational id nodeID.
func ReachRecorded(c *Controller, nodeID uint64) bool {
	c.reach.mu.Lock()
	defer c.reach.mu.Unlock()
	return c.reach.nodes[nodeHex(datatype.NodeID(nodeID))] != nil
}

// ReachRemembered is how many entries c's reachability recorder holds over
// all its maps.
func ReachRemembered(c *Controller) int {
	rec := c.reach
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.nodes) + len(rec.peers) + len(rec.gone) + len(rec.local)
}
