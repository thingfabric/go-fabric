// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// keptPlace is where a kept state belongs ([contract.KeptState]): a cluster of an
// endpoint, known by its stable key as well: a host that numbers its endpoints itself
// may give one's number to another device, which takes over nothing. Nor does an
// endpoint without a key, since nothing says that it is the same.
type keptPlace struct {
	endpoint datatype.EndpointNumber
	key      string
	cluster  datatype.ClusterID
	kind     contract.KeptStateKind
}

// placedState is a kept state of a server and its place.
type placedState struct {
	contract.KeptState
	server contract.ClusterServer
	place  keptPlace
}

// keptStatesOf are r's kept states, none for a server without.
func keptStatesOf(r reconciledServer) []placedState {
	k, ok := r.server.(contract.KeptStateKeeper)
	if !ok {
		return nil
	}
	states := k.MatterKeptStates()
	out := make([]placedState, 0, len(states))
	for _, s := range states {
		out = append(out, placedState{s, r.server, keptPlace{r.endpoint, r.key, r.server.MatterDescribe().ID, s.Kind()}})
	}
	return out
}

// keptStateAt is the state of place among the servers served, nil for none.
func keptStateAt(place keptPlace, served []reconciledServer) contract.KeptState {
	if place.key == "" {
		return nil
	}
	for _, r := range served {
		if r.endpoint != place.endpoint || r.key != place.key {
			continue
		}
		for _, s := range keptStatesOf(r) {
			if s.place == place {
				return s.KeptState
			}
		}
	}
	return nil
}

func serves(served []reconciledServer, srv contract.ClusterServer) bool {
	for _, r := range served {
		if r.server == srv {
			return true
		}
	}
	return false
}

// precedeKeptStates tells each state of the servers in from that next does not serve
// any longer of the one in its place there ([contract.KeptState.Precede]).
func precedeKeptStates(ctx context.Context, from, next []reconciledServer) {
	for _, r := range from {
		if serves(next, r.server) {
			continue
		}
		for _, s := range keptStatesOf(r) {
			if n := keptStateAt(s.place, next); n != nil {
				s.Precede(ctx, n)
			}
		}
	}
}

// keptHandOver hands the states of closed servers over. closed are those whose place
// has no other server yet, in the order they were closed.
type keptHandOver struct {
	b      *Bridge
	closed []placedState
}

// add notes the states of the closed server r.
func (h *keptHandOver) add(r reconciledServer) {
	for _, c := range h.closed {
		if c.server == r.server {
			return
		}
	}
	h.closed = append(h.closed, keptStatesOf(r)...)
}

// hand has each state go to the one of its place among served; a server that is served
// again keeps its own. The others stay for a topology swapped in meanwhile.
func (h *keptHandOver) hand(ctx context.Context, served []reconciledServer) {
	var rest []placedState
	for _, c := range h.closed {
		switch {
		case serves(served, c.server):
		case keptStateAt(c.place, served) != nil:
			c.HandOver(ctx, h.b.keptStateSuccessor(c.place))
		default:
			rest = append(rest, c)
		}
	}
	h.closed = rest
}

// end tells the states left that nobody has their place.
func (h *keptHandOver) end(ctx context.Context) {
	for _, c := range h.closed {
		c.HandOver(ctx, h.b.keptStateSuccessor(c.place))
	}
	h.closed = nil
}

// keptStateSuccessor is who has place at the time it is asked. Once the bridge stopped
// that is the server of its last topology, which waits for the next start as the node's
// store does.
func (b *Bridge) keptStateSuccessor(place keptPlace) contract.KeptStateSuccessor {
	return func() (contract.KeptState, bool) {
		b.mu.RLock()
		served := b.servedTopology
		b.mu.RUnlock()
		running := served != nil
		if !running {
			served = b.Topology()
		}
		return keptStateAt(place, reconciled(served)), running
	}
}
