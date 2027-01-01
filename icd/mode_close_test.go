// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package icd_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestModeStateCloseEndsTheWindow: a closed state is idle, and its active window
// tells the host nothing any more.
func TestModeStateCloseEndsTheWindow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(modeEpoch)
	s, ev := makeState(fake)
	s.Start()
	s.Close()
	fake.Advance(time.Minute)
	if s.IsActive() {
		t.Error("active after Close")
	}
	ev.want(t, "active")
}
