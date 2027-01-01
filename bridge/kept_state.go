// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
)

// handOvers are the closed servers with a state ([contract.StateKeeper]) whose place
// has no other server yet, in the order they were closed.
type handOvers struct {
	closed []reconciledServer
}

// add notes the closed server r.
func (h *handOvers) add(r reconciledServer) {
	if _, ok := r.server.(contract.StateKeeper); !ok {
		return
	}
	for _, c := range h.closed {
		if c.server == r.server {
			return
		}
	}
	h.closed = append(h.closed, r)
}

// hand has each closed server hand its state to the one of its place among served; one
// that is served again keeps it. The others stay for a topology swapped in meanwhile.
func (h *handOvers) hand(ctx context.Context, served []reconciledServer) {
	var rest []reconciledServer
closed:
	for _, c := range h.closed {
		for _, r := range served {
			if r.server == c.server {
				continue closed
			}
			if r.key != "" && timedPlaceOf(r) == timedPlaceOf(c) {
				c.server.(contract.StateKeeper).MatterHandOver(ctx, r.server) //nolint:forcetypeassert // add checked it
				continue closed
			}
		}
		rest = append(rest, c)
	}
	h.closed = rest
}

// end tells the closed servers left that nobody has their place.
func (h *handOvers) end(ctx context.Context) {
	for _, c := range h.closed {
		c.server.(contract.StateKeeper).MatterHandOver(ctx, nil) //nolint:forcetypeassert // add checked it
	}
	h.closed = nil
}
