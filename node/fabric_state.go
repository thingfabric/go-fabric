// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"log/slog"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	obs "thingfabric.dev/go-fabric/internal/observe"
)

// fabricStateServers returns every server of the node that holds state
// keyed by fabric index ([contract.FabricScopedState]): the root's, the
// Aggregator's and those of every endpoint of each of ts, each server once.
// A nil topology has no endpoints beyond the root's and the Aggregator's
// servers.
func (n *Node) fabricStateServers(ts ...*endpoint.Topology) []contract.FabricScopedState {
	var out []contract.FabricScopedState
	seen := map[any]bool{}
	add := func(servers []contract.ClusterServer) {
		for _, srv := range servers {
			s, ok := srv.(contract.FabricScopedState)
			if !ok {
				continue
			}
			if comparableValue(s) {
				if seen[s] {
					continue
				}
				seen[s] = true
			}
			out = append(out, s)
		}
	}
	if n.root != nil {
		add(n.root.Servers())
	}
	add(n.aggServers)
	for _, t := range ts {
		if t == nil {
			continue
		}
		for _, ep := range t.Endpoints {
			if ep != nil {
				add(endpoint.ClusterServers(ep))
			}
		}
	}
	return out
}

// dropFabricState is the removal contract's fan-out: every server of the
// root, the Aggregator and every endpoint of the served topology drops
// what it holds for fabricIndex (matter.js limitNodeDataToAllowedFabrics
// on fabrics.events.deleting, node/server/ServerEnvironment.ts:188-196 at
// 2fc8945be). An endpoint absent now is reconciled when it joins
// ([Node.reconcileFabricState]), and every server present when a fabric
// is added drops what it holds for the new fabric's index before the
// fabric is announced (observedFabricInstalled), so an index handed out
// again starts clean. The residual: an endpoint absent at the removal and
// still absent when its index is handed out again keeps the removed
// fabric's state, since the reconcile it runs when it joins finds the
// index held by the table.
//
// It walks the topology the node observed last and the one the bridge
// serves: they differ while a snapshot the bridge goes on to refuse has
// been observed, and the bridge then keeps serving the topology it had.
// The binding manager reads the observed one only.
func (n *Node) dropFabricState(ctx context.Context, fabricIndex datatype.FabricIndex) {
	var served *endpoint.Topology
	if n.br != nil {
		served = n.br.Topology()
	}
	for _, s := range n.fabricStateServers(nodeTopology{n}.topology(), served) {
		n.dropServerState(ctx, s, fabricIndex)
	}
}

// dropServerState has s drop what it holds for fabricIndex. What fails is
// logged — a panic of s, which may be the host's server, included — and the
// other servers' state goes all the same.
func (n *Node) dropServerState(ctx context.Context, s contract.FabricScopedState, fabricIndex datatype.FabricIndex) {
	err := errors.New("node: MatterDropFabric panicked")
	n.contain("drop_fabric_state", func() {
		err = s.MatterDropFabric(ctx, fabricIndex)
		obs.Raise(err) // a server may answer its store's panic as an error
	})
	if err != nil {
		n.logger.WarnContext(ctx, "fabric.state.drop_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
}

// reconcileFabricState drops, on every server of the root, the Aggregator
// and every endpoint of t, the state held for a fabric index the fabric
// table does not hold: what a run that stopped between the store's
// removal and the fan-out left, what an endpoint absent at a removal kept,
// and what the start-up rollback of an uncommitted fabric left. It runs
// before the bridge serves t, at start and whenever the topology is
// assembled again. Mirrors matter.js
// limitEndpointAttributeDataToAllowedFabrics when an endpoint initialises
// (node/server/ServerEndpointInitializer.ts:129-136 at 2fc8945be), which
// skips a node without fabrics; this module also reconciles that case, as
// it does not erase the node when its last fabric goes
// (BD-Matter-LastFabricReopenWithoutErase).
//
// The held indices are read before the table: state a server holds was
// written for a fabric the table already held, so an index the table no
// longer holds afterwards is a removed fabric's, and a fabric added
// meanwhile is not dropped.
func (n *Node) reconcileFabricState(ctx context.Context, t *endpoint.Topology) {
	servers := n.fabricStateServers(t)
	held := make([][]datatype.FabricIndex, len(servers))
	holds := false
	for i, s := range servers {
		n.contain("held_fabrics", func() { held[i] = s.MatterHeldFabrics() })
		holds = holds || len(held[i]) > 0
	}
	if !holds {
		return
	}
	fabrics, err := n.st.ListFabrics(ctx)
	if err != nil {
		n.logger.WarnContext(ctx, "fabric.state.reconcile_failed", slog.Any("err", err))
		return
	}
	live := make(map[datatype.FabricIndex]bool, len(fabrics))
	for i := range fabrics {
		live[fabrics[i].FabricIndex] = true
	}
	for i, s := range servers {
		for _, f := range held[i] {
			if live[f] {
				continue
			}
			n.dropServerState(ctx, s, f)
		}
	}
}
