// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package switchserver

import (
	"context"
	"testing"
	"time"

	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestMatterCloseStopsTheTimers: MatterClose, which the bridge calls
// when the server leaves the topology or stops, leaves none of the three
// timers armed and none of them runs afterwards — matter.js
// SwitchServer.ts:379-384 at 2fc8945be ([Symbol.asyncDispose]).
func TestMatterCloseStopsTheTimers(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(0, 0))
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	s.mu.Lock()
	for _, slot := range []*timerSlot{&s.debounceTimer, &s.longPressTimer, &s.multiPressTimer} {
		s.startTimer(context.Background(), slot, time.Second, func(context.Context) { ran++ })
	}
	s.mu.Unlock()
	if n := clk.Pending(); n != 3 {
		t.Fatalf("%d timers armed, want 3", n)
	}
	_ = s.MatterClose(context.Background())
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed after MatterClose, want 0", n)
	}
	clk.Advance(time.Minute)
	if ran != 0 {
		t.Fatalf("%d timer runs after MatterClose", ran)
	}
}
