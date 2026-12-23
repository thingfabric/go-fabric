// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestQuieterChangeDuringACommandWaitsForItsThrottle: a projected quieter
// attribute that changes while a command runs against its cluster advances
// the version once with the command's commit, and its report still waits
// for the throttle — the commit's end does not mark it at once. matter.js
// advances the version at the commit
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at
// effbe2151) and reports a quieter property only when its QuietEvent emits
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:227-266).
func TestQuieterChangeDuringACommandWaitsForItsThrottle(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newQuietMeterRig(t, epmActivePower)
		v0 := r.version()
		r.src.setPower(10) // null → value: at once
		r.step(t, "a change from null", uint32(v0), 1, true)
		r.clk.Advance(100 * time.Millisecond)
		key := invokedCluster{endpoint: r.path.Endpoint, cluster: r.path.Cluster}
		r.b.wiring.commitTable().begin(key)
		r.src.setPower(20) // inside the command, within the second
		r.b.reportCommandChange(t.Context(), r.b.Topology(), r.mgr, key, r.b.wiring.commitTable().end(key))
		r.step(t, "a change inside a command within a second of the last report", uint32(v0), 2, false)
		r.clk.Advance(900 * time.Millisecond)
		r.step(t, "after the second", uint32(v0), 2, true)
	})
}

// TestAReadInsideACommandSeesTheHeldValue pins the limit of the hold: only the
// mark waits for the command's end. Whatever reads the attribute meanwhile, a
// report built for another reason included, gets the pushed value under the
// version from before it; the report after the command brings both.
func TestAReadInsideACommandSeesTheHeldValue(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newQuietMeterRig(t, epmActivePower)
		r.src.setPower(10)
		r.reportsPath(t)
		read := func() (any, datatype.DataVersion) {
			got := r.b.Dispatcher().Read(t.Context(), contract.InternalSubject(), r.path)
			if len(got) != 1 {
				t.Fatalf("read %+v", got)
			}
			return got[0].Value, r.version()
		}
		oldValue, oldVersion := read()
		key := invokedCluster{endpoint: r.path.Endpoint, cluster: r.path.Cluster}
		r.b.wiring.beginInvoke(key)
		r.clk.Advance(time.Minute)
		r.src.setPower(2000)
		held, version := read()
		if held == oldValue || version != oldVersion {
			t.Errorf("inside the command: %v at %d, before it %v at %d", held, version, oldValue, oldVersion)
		}
		r.step(t, "inside the command", uint32(oldVersion), 0, false)
		r.b.reportCommandChange(t.Context(), r.b.Topology(), r.mgr, key, r.b.wiring.endInvoke(key))
		r.step(t, "after the command", uint32(oldVersion), 1, true)
	})
}
