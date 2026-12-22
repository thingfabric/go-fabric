// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/jointfabric"
	"thingfabric.dev/go-fabric/endpoint"
)

// nodeServicesParticipant is a cluster server of an endpoint that reads
// the node's fabric table and opens its commissioning window: the Joint
// Fabric administrator (cluster/jointfabric), which connectedhomeip hands
// the Server's FabricTable and CommissioningWindowManager
// (joint-fabric-administrator-server.cpp:209-212 at 043d5633). The node
// attaches each as its endpoint joins the topology, with the fail-safe
// participants (failsafe.go).
type nodeServicesParticipant interface {
	AttachNode(fabrics jointfabric.FabricTable, window core.WindowController)
}

// attachNodeServices hands the topology's participants the node's store
// and its commissioning window.
func (n *Node) attachNodeServices(t *endpoint.Topology) {
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			if p, ok := srv.(nodeServicesParticipant); ok {
				p.AttachNode(n.st, n.br.CommissioningWindow())
			}
			// The node's reach of an announcing commissioner, over its
			// client stack, where the declaration names none (brief 27-B §7).
			if p, ok := srv.(commissionerReachParticipant); ok && n.client != nil {
				p.AttachCommissionerReach(commissionerReach{n: n})
			}
		}
	}
}
