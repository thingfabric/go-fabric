// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type hostSurfaceKey struct{}

// TestTimerHoldsNothingOfTheRequest: the OnWithTimedOff expiry calls the
// sink under the arming command's host values, without the request's
// module values — the accessing subject among them (deferred work is
// entered).
func TestTimerHoldsNothingOfTheRequest(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	type call struct {
		on       bool
		internal bool
		surface  any
	}
	var calls []call
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, TimeSource: clock, Sink: funcSink(func(ctx context.Context, on bool) error {
		calls = append(calls, call{on, contract.SubjectOf(ctx).IsInternal(), ctx.Value(hostSurfaceKey{})})
		return nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.WithValue(context.Background(), hostSurfaceKey{}, "matter"), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: 3}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	if len(calls) != 2 {
		t.Fatalf("sink calls %+v, want the On and the expiry's Off", calls)
	}
	if !calls[0].internal {
		t.Error("the command's own sink call lost the request's subject")
	}
	if off := calls[1]; off.on || off.internal || off.surface != "matter" {
		t.Errorf("the expiry's sink call %+v, want Off under the host's surface and no subject", off)
	}
}
