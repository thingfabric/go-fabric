// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// nodeReports bring the cameras' reports to a [Service]: each node's
// applied report batch (its subscription alive), its StartUp event, a new
// endpoint and its removal from the fabric. The service observes the
// controller's registry for them from [New] to its Close (attach,
// detach). matterjs-server feeds the same four from its controller's node
// events (packages/ws-controller/src/controller/WebRtcProviderSessions.ts:146-163
// at 0bd06f2).
type nodeReports struct {
	mu  sync.Mutex
	svc *Service
	// known is the operational node id of each client node seen, for a
	// decommission, whose hook runs once the peer address is cleared.
	known map[string]datatype.NodeID
	// stop ends the observation of the registry's nodes.
	stop func()
}

// attach hangs s on the reports and learns the operational node id of
// every node the registry holds, so a node decommissioned before its next
// report is still named.
func (r *nodeReports) attach(s *Service, reg *client.Registry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.svc = s
	if r.known == nil {
		r.known = map[string]datatype.NodeID{}
	}
	r.stop = r.observe(reg)
	for _, n := range reg.Nodes() {
		if addr, ok := n.PeerAddress(); ok {
			r.known[n.ID()] = addr.NodeID
		}
	}
}

func (r *nodeReports) detach(s *Service) {
	r.mu.Lock()
	var stop func()
	if r.svc == s {
		r.svc = nil
		stop, r.stop = r.stop, nil
	}
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// forget drops a node that left the registry from known (review II,
// R2-P6-bound-2209).
func (r *nodeReports) forget(id string) {
	r.mu.Lock()
	delete(r.known, id)
	r.mu.Unlock()
}

// with runs fn with the attached service and the operational node id of
// the client node id, if both exist; a node whose address is gone is
// named by the id it had.
func (r *nodeReports) with(id string, fn func(s *Service, nodeID datatype.NodeID)) {
	r.mu.Lock()
	s := r.svc
	r.mu.Unlock()
	if s == nil {
		return
	}
	nodeID, ok := datatype.NodeID(0), false
	// The registry is nil once the controller's Close has begun; the node
	// is then named by the id it had.
	if reg := s.ctrl.Registry(); reg != nil {
		if n := reg.Get(id); n != nil {
			var addr client.PeerAddress
			if addr, ok = n.PeerAddress(); ok {
				nodeID = addr.NodeID
			}
		}
	}
	r.mu.Lock()
	if ok {
		if r.known == nil {
			r.known = map[string]datatype.NodeID{}
		}
		r.known[id] = nodeID
	} else {
		nodeID, ok = r.known[id]
	}
	r.mu.Unlock()
	if ok {
		fn(s, nodeID)
	}
}

// isStartUp reports whether an event is the root's BasicInformation
// StartUp, the one event that marks a restart. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:146-150
// at 0bd06f2.
func isStartUp(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID) bool {
	return endpoint == 0 && cluster == basicinformation.ClusterID && event == basicinformation.EventStartUp
}

// observe registers the service's observers of every node of reg.
func (r *nodeReports) observe(reg *client.Registry) (stop func()) {
	stops := []func(){
		reg.OnNodeEvent(func(_ context.Context, n *client.Node, e client.RecordedEvent) {
			if isStartUp(e.Path.Endpoint, e.Path.Cluster, e.Path.Event) {
				r.startedUp(n.ID())
			}
		}),
		reg.OnNodeSubscriptionAlive(func(_ context.Context, n *client.Node) { r.alive(n.ID()) }),
		reg.OnNodeEndpointInstalled(func(_ context.Context, n *client.Node, _ *client.Endpoint) { r.endpointInstalled(n.ID()) }),
		reg.OnNodeDecommissioned(func(_ context.Context, n *client.Node) { r.decommissioned(n.ID()) }),
		reg.OnNodeDeleted(func(_ context.Context, n *client.Node) { r.deleted(n.ID()) }),
	}
	return func() {
		for _, stop := range stops {
			stop()
		}
	}
}

// startedUp is node id's StartUp event.
func (r *nodeReports) startedUp(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.w.startedUp(nodeID) })
}

// alive is node id's applied report batch.
func (r *nodeReports) alive(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.reportCompleted(nodeID) })
}

// endpointInstalled is a new endpoint of node id.
func (r *nodeReports) endpointInstalled(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.w.endpointAdded(nodeID) })
}

// decommissioned is node id's removal from the fabric.
func (r *nodeReports) decommissioned(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.nodeRemoved(nodeID) })
}

// deleted is node id leaving the registry. A node that leaves without a
// decommission (Forget, Erase, the cull) is deleted only; it is forgotten
// all the same. After a decommission this runs a second time and finds
// nothing left (review II, R2-P2-fabric-08). The node's operational id
// goes with it: the node is gone from the registry (R2-P6-bound-2209).
func (r *nodeReports) deleted(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.nodeRemoved(nodeID) })
	r.forget(id)
}
