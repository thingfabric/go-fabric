// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
)

// Links is the controller's link operation over its commissioned nodes
// (controller/link): a unicast Binding on a source endpoint with the
// Operate grant on the target node, read, planned with link.PlanLinks or
// link.PlanRemoval, applied and removed as one operation. A node is found
// by its node id on the controller's fabric. Nil once Close has begun.
func (c *Controller) Links() *Links {
	if _, ok := c.open(); !ok {
		return nil
	}
	c.linksOnce.Do(func() { c.links = link.New(link.Config{Nodes: c.linkNode, Clock: c.clock}) })
	return c.links
}

// linkNode is the commissioned node of id on the controller's fabric;
// none once Close has begun.
func (c *Controller) linkNode(id datatype.NodeID) (*client.Node, bool) {
	st, ok := c.open()
	if !ok {
		return nil, false
	}
	n := st.reg.GetByAddress(c.fabric.AddressOf(id))
	return n, n != nil
}
