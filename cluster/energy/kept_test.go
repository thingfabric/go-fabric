// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
)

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
