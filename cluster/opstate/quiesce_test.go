// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate_test

import (
	"context"
	"testing"
	"time"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/contract"
)

// TestMatterCloseStopsTheCountdownThrottle: the bridge's MatterClose
// disarms the CountdownTime throttle's deferred report, the server's one
// timer, so nothing is reported after the server left the topology.
func TestMatterCloseStopsTheCountdownThrottle(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(5000, 0))
	srv, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateError}}, Attributes: []datatype.AttributeID{opdef.AttrCountdownTime}, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	q, ok := any(srv).(contract.Lifecycle)
	if !ok {
		t.Fatal("OperationalState has no MatterClose: its CountdownTime throttle outlives the bridge's use of it")
	}
	reports := 0
	srv.OnAttributeReport(func(context.Context, contract.Change) { reports++ })
	for _, v := range []uint32{600, 599} { // from null at once, the second held back
		if err := srv.SetCountdownTime(context.Background(), &v); err != nil {
			t.Fatal(err)
		}
	}
	if n := clk.Pending(); n != 1 {
		t.Fatalf("%d timers armed, want the throttle's", n)
	}
	_ = q.MatterClose(context.Background())
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed after MatterClose, want 0", n)
	}
	clk.Advance(time.Minute)
	if reports != 1 {
		t.Errorf("CountdownTime reported %d times, want once (the change from null)", reports)
	}
}
