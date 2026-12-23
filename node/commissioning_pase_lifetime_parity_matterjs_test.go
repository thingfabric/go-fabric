// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/CommissioningPaseLifetimeTest.ts
// at effbe2151: when commissioning cannot continue past PASE, the
// commissioner closes the PASE session it established.
//
// matter.js injects a commissioning-flow class whose constructor throws
// (commissioningFlowImpl). The module's commissioner builds its flow without
// such a seam; the step that can refuse to continue between PASE and the
// flow is ClaimNodeIDAfterPASE (controller/commissioner Options), which the
// port makes refuse. matter.js then asserts that its SessionManager holds no
// PASE session; the port asserts that the controller's exchange manager
// holds no session the attempt opened (the manager's sessions by local id,
// before and after).
package node_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
)

// openSessions are the secure sessions of mgr, by local id.
func openSessions(mgr *exchange.Manager) map[uint16]*exchange.Session {
	out := map[uint16]*exchange.Session{}
	for id := range 1 << 16 {
		if s := mgr.Session(datatype.SessionID(id)); s != nil && !s.IsClosed() {
			out[uint16(id)] = s
		}
	}
	return out
}

func TestCommissioningPaseLifetimeParity(t *testing.T) {
	t.Parallel()
	t.Run("closes the PASE session when the commissioning flow cannot be created", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		before := openSessions(fabrictestseam.ControllerOf(u.Controller).Exchanges())
		claimed := false
		var during map[uint16]*exchange.Session
		_, err := u.Controller.Commission(parityCtx(t), u.Device, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
			o.ClaimNodeIDAfterPASE = func(context.Context) (datatype.NodeID, bool) {
				claimed, during = true, openSessions(fabrictestseam.ControllerOf(u.Controller).Exchanges())
				return 0, false
			}
		}})
		if err == nil || !errors.Is(err, commissioner.ErrCommissioning) {
			t.Fatalf("commissioning: %v, want a commissioning error", err)
		}
		if !claimed || len(during) <= len(before) {
			t.Fatalf("no PASE session open at the refusal (%d sessions, %d before)", len(during), len(before))
		}
		for id, s := range openSessions(fabrictestseam.ControllerOf(u.Controller).Exchanges()) {
			if before[id] == nil {
				t.Fatalf("session %d (peer node %d) left open after the refusal", id, s.PeerNodeID())
			}
		}
	})
}
