// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sensing_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/sensing"
	def "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	"thingfabric.dev/go-fabric/contract"
)

// TestAmbientContextMatterClose: the bridge's MatterClose cancels the
// hold-time timer, so the detection does not end — and emits no
// AmbientContextDetectEnded — after the server left the topology, as
// connectedhomeip's Shutdown cancels it
// (AmbientContextSensingCluster.cpp:90-98 at 6170af84; W3-club2-02).
func TestAmbientContextMatterClose(t *testing.T) {
	t.Parallel()
	clk := newFake()
	c := newACS(t, sensing.AmbientContextConfig{
		Features: def.FeatureHumanActivity, HoldTimeLimits: limits(10, 300, 20), AmbientContextTypeSupported: []def.Semtag{haFall}, Clock: clk,
	})
	var q contract.Lifecycle = c
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil {
		t.Fatal(err)
	}
	if n := clk.Pending(); n != 1 {
		t.Fatalf("%d timers armed, want the hold-time timer", n)
	}
	_ = q.MatterClose(context.Background())
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed after MatterClose, want 0", n)
	}
	clk.Advance(time.Hour)
	if !read[bool](t, c, uint32(def.AttrHumanActivityDetected)) {
		t.Error("the detection ended after MatterClose")
	}
}
