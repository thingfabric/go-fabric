// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"math"
	"time"
)

// Margins are what a network adds to the MRP backoff, one value for BDX and
// one for every other protocol ([MarginFor]): a transfer's blocks are many
// and follow each other, a slow medium can want more or less time for them.
// Mirrors
// matter.js MRP.Margins (packages/protocol/src/protocol/MRP.ts:12-19 at
// effbe2151); a network profile precomputes them (client/peer
// NetworkProfile.Margins).
type Margins struct {
	Messaging time.Duration
	BDX       time.Duration
}

// MarginFor is the margin protocol's traffic belongs to: BDX for the Bulk
// Data Exchange protocol, Messaging otherwise; false for nil margins.
// Mirrors matter.js MRP.marginFor (MRP.ts:21-27).
func MarginFor(m *Margins, protocol uint16) (time.Duration, bool) {
	if m == nil {
		return 0, false
	}
	if protocol == bdxProtocolID {
		return m.BDX, true
	}
	return m.Messaging, true
}

// Pad is the sender-side addition to the MRP backoff — matter.js
// MRP.RetryDelayInputs' additionalDelay and fixedBackoff
// (packages/protocol/src/protocol/MRP.ts:122-140 at effbe2151).
type Pad struct {
	// Additional joins the base interval, so the exponential backoff
	// amplifies it: a network profile's margin.
	Additional time.Duration
	// Fixed is added once, to the finished backoff: none of its factors
	// applies to it. A sleeping sender puts its
	// fast-polling interval here.
	Fixed time.Duration
}

// satAdd is a + b saturating at the Duration bounds. [mrp.BackoffDuration]
// saturates at MaxInt64 for an unbounded attempt, and the pads added after
// it — the fixed backoff here, InitialRetransmissionTime in backoffLocked —
// would wrap that to a negative wait the timer fires at once. JavaScript
// numbers grow to Infinity instead and the cap then applies: mirrors
// matter.js MRP.ts:188 (backoff += fixedBackoff) and
// MessageExchange.ts:1310-1318 at effbe2151 (+ initialRetransmissionTime,
// then Duration.min with the cap).
func satAdd(a, b time.Duration) time.Duration {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}
