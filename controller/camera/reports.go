// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package camera

import (
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// Reports brings the cameras' reports to a [Service]: each node's applied
// report batch (its subscription alive), its StartUp event, a new
// endpoint and its removal from the fabric. Install it on the controller's
// configuration before controller.New — the node hooks are fixed when a
// node is built — and pass it in [Config].Reports. matterjs-server feeds
// the same four from its controller's node events
// (packages/ws-controller/src/controller/WebRtcProviderSessions.ts:120-155
// at 0bd06f2).
//
//	var reports camera.Reports
//	reports.Install(&cfg)
//	ctrl, err := controller.New(ctx, cfg)
//	…
//	svc, err := camera.New(ctx, ctrl, camera.Config{Reports: &reports})
//
// One Service at a time holds a Reports: [New] refuses one a Service that
// is not closed holds.
type Reports struct {
	mu   sync.Mutex
	done bool
	// cfgs are the configurations Install wrapped, each once.
	cfgs []*controller.Config
	// held: a Service holds the reports, from New's claim to its Close.
	held bool
	svc  *Service
	// known is the operational node id of each client node seen, for a
	// decommission, whose hook runs once the peer address is cleared.
	known map[string]datatype.NodeID
	// stop ends the observation of the registry's nodes.
	stop func()
}

// Install marks the reports for cfg; the service they are passed to
// observes the controller's registry (client.Registry.OnNode…).
// Installing it again on the same configuration changes nothing (review
// II, R2-P6-api-2208).
func (r *Reports) Install(cfg *controller.Config) {
	r.mu.Lock()
	if slices.Contains(r.cfgs, cfg) {
		r.mu.Unlock()
		return
	}
	r.cfgs = append(r.cfgs, cfg)
	r.mu.Unlock()
	r.mu.Lock()
	r.done = true
	r.mu.Unlock()
}

func (r *Reports) installed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done
}

// claim reserves the reports for the Service New builds; false while
// another Service holds them (review II, R2-P6-api-2208).
func (r *Reports) claim() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held {
		return false
	}
	r.held = true
	return true
}

// unclaim gives back a claim no Service attached to — New's, when it
// refuses after the claim.
func (r *Reports) unclaim() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.svc == nil {
		r.held = false
	}
}

// attach hangs s on the reports and learns the operational node id of
// every node the registry holds, so a node decommissioned before its next
// report is still named.
func (r *Reports) attach(s *Service) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.svc = s
	if r.known == nil {
		r.known = map[string]datatype.NodeID{}
	}
	// The registry is nil once the controller's Close has begun.
	reg := s.ctrl.Registry()
	if reg == nil {
		return
	}
	r.stop = r.observe(reg)
	for _, n := range reg.Nodes() {
		if addr, ok := n.PeerAddress(); ok {
			r.known[n.ID()] = addr.NodeID
		}
	}
}

func (r *Reports) detach(s *Service) {
	r.mu.Lock()
	var stop func()
	if r.svc == s {
		r.svc, r.held = nil, false
		stop, r.stop = r.stop, nil
	}
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// forget drops a node that left the registry from known (review II,
// R2-P6-bound-2209).
func (r *Reports) forget(id string) {
	r.mu.Lock()
	delete(r.known, id)
	r.mu.Unlock()
}

// with runs fn with the attached service and the operational node id of
// the client node id, if both exist; a node whose address is gone is
// named by the id it had.
func (r *Reports) with(id string, fn func(s *Service, nodeID datatype.NodeID)) {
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
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:139-143
// at 0bd06f2.
func isStartUp(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID) bool {
	return endpoint == 0 && cluster == basicinformation.ClusterID && event == basicinformation.EventStartUp
}

// observe registers the service's observers of every node of reg.
func (r *Reports) observe(reg *client.Registry) (stop func()) {
	stops := []func(){
		reg.OnNodeEvent(func(n *client.Node, e client.RecordedEvent) {
			if isStartUp(e.Path.Endpoint, e.Path.Cluster, e.Path.Event) {
				r.startedUp(n.ID())
			}
		}),
		reg.OnNodeSubscriptionAlive(func(n *client.Node) { r.alive(n.ID()) }),
		reg.OnNodeEndpointInstalled(func(n *client.Node, _ *client.Endpoint) { r.endpointInstalled(n.ID()) }),
		reg.OnNodeDecommissioned(func(n *client.Node) { r.decommissioned(n.ID()) }),
		reg.OnNodeDeleted(func(n *client.Node) { r.deleted(n.ID()) }),
	}
	return func() {
		for _, stop := range stops {
			stop()
		}
	}
}

// startedUp is node id's StartUp event.
func (r *Reports) startedUp(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.w.startedUp(nodeID) })
}

// alive is node id's applied report batch.
func (r *Reports) alive(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.reportCompleted(nodeID) })
}

// endpointInstalled is a new endpoint of node id.
func (r *Reports) endpointInstalled(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.w.endpointAdded(nodeID) })
}

// decommissioned is node id's removal from the fabric.
func (r *Reports) decommissioned(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.nodeRemoved(nodeID) })
}

// deleted is node id leaving the registry. A node that leaves without a
// decommission (Forget, Erase, the cull) is deleted only; it is forgotten
// all the same. After a decommission this runs a second time and finds
// nothing left (review II, R2-P2-fabric-08). The node's operational id
// goes with it: the node is gone from the registry (R2-P6-bound-2209).
func (r *Reports) deleted(id string) {
	r.with(id, func(s *Service, nodeID datatype.NodeID) { s.nodeRemoved(nodeID) })
	r.forget(id)
}
