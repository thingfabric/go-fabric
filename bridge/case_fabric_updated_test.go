// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestFabricUpdateAbortsPendingHandshake: UpdateNOC's session teardown
// ([Bridge.CloseFabricSessionsAfterUpdate]) ends a CASE handshake on the
// updated fabric that no Sigma3 completed yet — its Sigma3 is then
// acknowledged and not answered, and no session is installed — while a
// handshake on another fabric goes on. connectedhomeip aborts a pending
// establishment on the updated fabric
// (src/protocols/secure_channel/CASESession.h:149-153, CASESession.cpp:454-464
// at 043d5633).
func TestFabricUpdateAbortsPendingHandshake(t *testing.T) {
	t.Parallel()
	t.Run("the updated fabric", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(1_700_000_000, 0))
			c := beginCASE(t, newUnsecuredRigOn(t, clk), clk)
			c.r.b.CloseFabricSessionsAfterUpdate(context.Background(), datatype.FabricIndex(completedCaseFabricIndex))
			if c.recordHeld() {
				t.Fatal("the aborted handshake's record is held")
			}
			if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err != nil {
				t.Fatal(err)
			}
			if n := c.sessions.Load(); n != 0 {
				t.Fatalf("the aborted handshake's Sigma3 installed %d sessions", n)
			}
		})
	})
	t.Run("another fabric", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(1_700_000_000, 0))
			c := beginCASE(t, newUnsecuredRigOn(t, clk), clk)
			c.r.b.CloseFabricSessionsAfterUpdate(context.Background(), datatype.FabricIndex(completedCaseFabricIndex+1))
			if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err != nil {
				t.Fatal(err)
			}
			c.expectReport(t, c.controller, mrp.GeneralStatusSuccess, "the report on Sigma3")
			if n := c.sessions.Load(); n != 1 {
				t.Fatalf("the handshake on another fabric installed %d sessions, want 1", n)
			}
		})
	})
}
