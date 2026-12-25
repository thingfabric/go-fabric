// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behavior/system/sessions/SessionsBehaviorTest.ts
// at effbe2151, "retains defaults for intervals left unset".
//
// matter.js configures the node's session intervals (`sessions.intervals`)
// and reads the SessionManager's sessionParameters; the port leaves every
// interval unset (node.Config.Sessions nil), and the observable of the
// node's session parameters is what its CASE responder states in Sigma2:
// the controller's peer of the commissioned device reports them
// (Peer.sessionParameters, Peer.ts:287-323). Configured intervals ("applies
// configured intervals to the SessionManager") are
// TestNodeReportsConfiguredSessionIntervals; "reports session activity on
// the wall clock" is not ported.
package node_test

import (
	"testing"

	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
)

// SessionIntervals.defaults (SessionIntervals.ts:45-49): idle 500 ms,
// active 300 ms, active threshold 4 s.
const (
	defaultActiveIntervalMs  = 300
	defaultActiveThresholdMs = 4000
)

// TestSessionsBehaviorParityMatterJS ports the describe "intervals
// configuration" (SessionsBehaviorTest.ts:14-38).
func TestSessionsBehaviorParityMatterJS(t *testing.T) {
	holdSite(t)

	// SessionsBehaviorTest.ts:27-37.
	t.Run("retains defaults for intervals left unset", func(t *testing.T) {
		p := quietSite(t).CommissionedPair(fabrictest.PairOptions{})
		got := fabrictestseam.PairOf(p).Peer().SessionParameters()
		if got.SessionActiveInterval != defaultActiveIntervalMs {
			t.Errorf("activeInterval %d ms, want the default %d ms", got.SessionActiveInterval, defaultActiveIntervalMs)
		}
		if got.SessionActiveThreshold != defaultActiveThresholdMs {
			t.Errorf("activeThreshold %d ms, want the default %d ms", got.SessionActiveThreshold, defaultActiveThresholdMs)
		}
	})
}
