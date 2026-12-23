// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import "thingfabric.dev/go-fabric/transport/mrp"

// holdsReplyRoute reports whether a reply route is kept for key.
func (r *exchangeRouting) holdsReplyRoute(key mrp.ExchangeKey) bool {
	_, ok := r.exchangeSrcs.Load(key)
	return ok
}

// holdsStatusWait reports whether a chunk's answer is waited for on key.
func (r *exchangeRouting) holdsStatusWait(key mrp.ExchangeKey) bool {
	_, ok := r.statusResponseWaits.Load(key)
	return ok
}
