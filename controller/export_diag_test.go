// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/client"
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
