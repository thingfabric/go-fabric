// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// keptPlace is where a kept state belongs ([contract.KeptState]): a cluster of an
// endpoint. The endpoint is its stable key's, whatever number it has: a host that
// numbers its endpoints itself may give one's number to another device. By the number of
// one without a key only a lockout is found again: held against the wrong device it
// refuses commands for minutes, where a relock, a charge or a pause would move a device
// nobody spoke to.
type keptPlace struct {
	key      string
	endpoint datatype.EndpointNumber // 0 with a key
	cluster  datatype.ClusterID
	kind     contract.KeptStateKind
}

// lasts reports that a server at p can be known to be there for the device of another.
func (p keptPlace) lasts() bool { return p.key != "" || p.kind == contract.KeptLockout }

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
		place := keptPlace{key: r.key, cluster: r.server.MatterDescribe().ID, kind: s.Kind()}
		if r.key == "" {
			place.endpoint = r.endpoint
		}
		out = append(out, placedState{s, r.server, place})
	}
	return out
}

// keptStateAt is the state of place among the servers served, nil for none.
func keptStateAt(place keptPlace, served []reconciledServer) contract.KeptState {
	if !place.lasts() {
		return nil
	}
	for _, r := range served {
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

// HoldsKeptState reports that the bridge has the state of the kind of the cluster of
// the device with the stable key: a server it serves does, or one whose device was taken
// out of the topology. The bridge gives it to the server that gets the place, so a host
// that stores such states ([contract.KeptState]) restores none of its own there.
func (b *Bridge) HoldsKeptState(key string, cluster datatype.ClusterID, kind contract.KeptStateKind) bool {
	if key == "" {
		return false
	}
	place := keptPlace{key: key, cluster: cluster, kind: kind}
	return keptStateAt(place, reconciled(b.Topology())) != nil ||
		slices.ContainsFunc(b.served.allLeft(), func(s placedState) bool { return s.place == place })
}

// DropKeptStates has the bridge keep nothing of the device with the stable key, which was
// taken out of the topology and is not to come back with what it had
// ([contract.KeptState.Drop]). [contract.KeptState]s of a served device stay.
func (b *Bridge) DropKeptStates(ctx context.Context, key string) {
	if key == "" {
		return
	}
	for _, s := range b.served.takeLeft(func(s placedState) bool { return s.place.key == key }) {
		b.contain("kept_state", func() { s.Drop(ctx) })
	}
}

// DropAllKeptStates is [Bridge.DropKeptStates] for every device that was taken out of
// the topology: part of a factory reset, once the bridge has stopped.
func (b *Bridge) DropAllKeptStates(ctx context.Context) {
	for _, s := range b.served.takeLeft(func(placedState) bool { return true }) {
		b.contain("kept_state", func() { s.Drop(ctx) })
	}
}

// precedeKeptStates tells each state of the servers in from that next does not serve
// any longer, and each one left, of the one in its place there
// ([contract.KeptState.Precede]).
func (b *Bridge) precedeKeptStates(ctx context.Context, from, next []reconciledServer) {
	states := b.served.allLeft()
	for _, r := range from {
		states = append(states, keptStatesOf(r)...)
	}
	for _, s := range states {
		if serves(next, s.server) {
			continue
		}
		if n := keptStateAt(s.place, next); n != nil {
			s.Precede(ctx, n)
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
	back := h.b.served.takeLeft(func(s placedState) bool {
		return serves(served, s.server) || keptStateAt(s.place, served) != nil
	})
	for _, c := range append(back, h.closed...) {
		switch {
		case serves(served, c.server):
		case keptStateAt(c.place, served) != nil:
			h.b.contain("kept_state", func() { c.HandOver(ctx, h.b.keptStateSuccessor(c.place)) })
		default:
			rest = append(rest, c)
		}
	}
	h.closed = rest
}

// end tells the states left that their device is gone, and the bridge keeps what may
// come back.
func (h *keptHandOver) end(ctx context.Context) {
	for _, c := range h.closed {
		h.b.contain("kept_state", func() { c.Leave(ctx) })
	}
	h.b.served.addLeft(slices.DeleteFunc(h.closed, func(c placedState) bool { return !c.place.lasts() }))
	h.closed = nil
}

// keptStateSuccessor is who has place at the time it is asked. Once the bridge stopped
// that is the server of its last topology, which waits for the next start as the node's
// store does.
func (b *Bridge) keptStateSuccessor(place keptPlace) contract.KeptStateSuccessor {
	return func() (contract.KeptState, bool) {
		served, _ := b.served.current()
		running := served != nil
		if !running {
			served = b.Topology()
		}
		return keptStateAt(place, reconciled(served)), running
	}
}
