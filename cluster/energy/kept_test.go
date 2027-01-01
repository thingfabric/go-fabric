// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// The node finds the method by the interface alone: without it the values of a session
// are set one by one.
var _ specserver.Restorer = (*energy.EvseServer)(nil)

// keptOf is srv's state as it is stored and handed over.
func keptOf(srv contract.KeptStateKeeper) contract.KeptState { return srv.MatterKeptStates()[0] }

// leave is what the bridge tells a closed server whose device is gone.
func leave(ctx context.Context, srv contract.KeptStateKeeper) { keptOf(srv).Leave(ctx) }

// place is where one server at a time is served; it answers who that is.
type place struct{ serves contract.KeptStateKeeper }

func (p *place) successor() (contract.KeptState, bool) {
	if p.serves == nil {
		return nil, true
	}
	return keptOf(p.serves), true
}

// hand gives the place from from, which is closed, to to.
func (p *place) hand(ctx context.Context, from, to contract.KeptStateKeeper) {
	p.serves = to
	keptOf(from).HandOver(ctx, p.successor)
}

// closing closes srv at a test's end, when the test's own context is over.
func closing(srv *energy.DeviceEnergyManagementServer) func() {
	return func() { _ = srv.Close(context.Background()) }
}
