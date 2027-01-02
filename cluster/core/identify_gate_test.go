// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestADeviceThatGoesAwayWhileItIdentifies: requests are refused and leave the
// countdown running, which ends by itself and tells the host to stop.
func TestADeviceThatGoesAwayWhileItIdentifies(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	clk := clocktest.New(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	h := &recordingIdentify{}
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Clock: clk, Handler: h}))
	t.Cleanup(id.Close)
	refused := errors.New("the device is not there")
	var gone atomic.Bool
	id.SetGate(func(context.Context) error {
		if gone.Load() {
			return refused
		}
		return nil
	})
	if _, err := id.MatterInvoke(ctx, identifydef.CmdIdentify, identifydef.IdentifyRequest{IdentifyTime: 1}); err != nil {
		t.Fatal(err)
	}
	gone.Store(true)
	stop := identifydef.TriggerEffectRequest{EffectIdentifier: identifydef.EffectIdentifierStopEffect}
	if _, err := id.MatterInvoke(ctx, identifydef.CmdTriggerEffect, stop); !errors.Is(err, refused) {
		t.Errorf("TriggerEffect: %v, want the gate's error", err)
	}
	if _, err := id.MatterInvoke(ctx, identifydef.CmdIdentify, identifydef.IdentifyRequest{}); !errors.Is(err, refused) {
		t.Errorf("Identify: %v, want the gate's error", err)
	}
	if v, _ := id.MatterRead(ctx, identifydef.AttrIdentifyTime); v != uint16(1) {
		t.Errorf("IdentifyTime %v after the refused requests, want 1", v)
	}
	wait := func(until func() bool) {
		for range 10_000 {
			if until() {
				return
			}
			clk.Yield()
		}
	}
	wait(func() bool { return clk.Pending() > 0 })
	clk.Advance(time.Second)
	wait(func() bool { return len(h.seen()) == 2 })
	if got := h.seen(); !slices.Equal(got, []uint16{1, 0}) {
		t.Errorf("the host was told %v, want the start and the stop [1 0]", got)
	}
}
