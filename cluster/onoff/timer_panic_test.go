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

// TestASinkThatPanicsInACountdown: the switch-off at the end of a countdown
// runs on the clock's goroutine. A Sink that panics there is contained and
// taken as one that refuses: the light stays on, the countdown has stopped,
// and the next command is served.
func TestASinkThatPanicsInACountdown(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	broken, offs := true, 0
	srv, err := onoff.New(onoff.Config{
		Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, TimeSource: clk,
		Sink: funcSink(func(_ context.Context, on bool) error {
			if !on {
				offs++
				if broken {
					panic("the driver is broken")
				}
			}
			return nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	countdown := func() {
		if _, err := srv.MatterInvoke(ctx, onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: 5}); err != nil {
			t.Fatal(err)
		}
		clk.Advance(10 * time.Second)
	}
	countdown()
	if !srv.OnOff() || offs != 1 {
		t.Fatalf("on %v after %d switch-offs, want on after one", srv.OnOff(), offs)
	}
	broken = false
	countdown()
	if srv.OnOff() || offs != 2 {
		t.Errorf("on %v after %d switch-offs, want off after two", srv.OnOff(), offs)
	}
}
