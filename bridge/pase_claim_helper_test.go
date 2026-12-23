// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// claimPaseInFlight is [Bridge.claimPase] for the tests that only ask
// whether key holds the slot afterwards: taken now, or held by key already.
func (b *Bridge) claimPaseInFlight(key HandshakeKey) bool {
	return b.claimPase(key) != paseClaimBusy
}

// releasePaseInFlight frees the slot the handshake key holds; a claim of
// another handshake stays.
func (b *Bridge) releasePaseInFlight(key HandshakeKey) {
	span, _ := b.sc.releasePase(key)
	span.end(errPASEEnded)
}
