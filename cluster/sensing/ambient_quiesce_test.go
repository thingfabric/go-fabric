// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package sensing_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/sensing"
	"thingfabric.dev/go-fabric/cluster/spec"
	def "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAmbientContextMatterClose: the bridge's MatterClose cancels the
// hold-time timer, so no AmbientContextDetectEnded is emitted after the
// server left the topology, and forgets what was detected: a server that
// comes back starts without it, with its settings, and detects anew.
// connectedhomeip's Shutdown cancels the timer and clears the detections
// too (AmbientContextSensingCluster::Shutdown,
// AmbientContextSensingCluster.cpp:90-118 at 043d5633), and with them the
// supported list, which stays here.
func TestAmbientContextMatterClose(t *testing.T) {
	t.Parallel()
	clk := newFake()
	c := newACS(t, sensing.AmbientContextConfig{
		Version:  versiontest.Profile(),
		Features: def.FeatureHumanActivity, HoldTimeLimits: limits(10, 300, 20), AmbientContextTypeSupported: []def.Semtag{haFall}, Clock: clk,
	})
	var q contract.Lifecycle = c
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil {
		t.Fatal(err)
	}
	if n := clk.Pending(); n != 1 {
		t.Fatalf("%d timers armed, want the hold-time timer", n)
	}
	emitted := &events{}
	c.SetMatterEventEmitter(emitted)
	_ = q.MatterClose(context.Background())
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed after MatterClose, want 0", n)
	}
	clk.Advance(time.Hour)
	if len(emitted.all()) != 0 {
		t.Errorf("events after MatterClose")
	}
	if read[bool](t, c, uint32(def.AttrHumanActivityDetected)) || len(read[spec.List[def.AmbientContextTypeStruct]](t, c, uint32(def.AttrAmbientContextType))) != 0 {
		t.Error("the closed server still shows its detection")
	}
	if c.HoldTime() != 20 {
		t.Errorf("HoldTime %d after MatterClose", c.HoldTime())
	}
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil || !read[bool](t, c, uint32(def.AttrHumanActivityDetected)) {
		t.Errorf("a detection after the return: %v", err)
	}
}
