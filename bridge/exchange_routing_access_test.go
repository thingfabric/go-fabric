// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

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

// reportWait returns the exchange on which a report to sessionID waits for the
// peer's answer.
func (r *exchangeRouting) reportWait(sessionID datatype.SessionID) (mrp.ExchangeKey, bool) {
	for key := range onSession(&r.statusResponseWaits, sessionID) {
		if key.Initiator {
			return key, true
		}
	}
	return mrp.ExchangeKey{}, false
}
