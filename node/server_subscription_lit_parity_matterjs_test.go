// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// The LIT ICD part of the port of matter.js
// packages/node/test/node/ServerSubscriptionTest.ts at effbe2151 (:217-243):
// a LIT-capable ICD publisher grants its IdleModeDuration as the
// subscription's MaxInterval, above or below the ceiling the controller
// requests (ServerSubscription.ts:305-315). The device is a fabrictest node
// with the test's LIT_CONFIG (icd-helpers.ts) as node.Config.ICD; matter.js's
// ServerSubscription with a mocked exchange is a subscription over the wire.
package node_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
)

func TestServerSubscriptionLITParity(t *testing.T) {
	t.Parallel()
	negotiated := func(t *testing.T, ceiling time.Duration) time.Duration {
		t.Helper()
		_, pair := icdPair(t, icdSetup{cfg: litConfig})
		sub, err := fabrictest.Subscribe(t.Context(), pair, interaction.SubscribeRequest{
			Attributes:       []im.ConcreteAttributePath{attrPath(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)},
			MinIntervalFloor: interaction.Interval(0), MaxIntervalCeiling: interaction.Interval(ceiling),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sub.Close)
		return sub.MaxInterval()
	}
	t.Run("grants LIT ICD publisher maxInterval === idleModeDuration when the client requests a higher ceiling", func(t *testing.T) {
		t.Parallel()
		if got := negotiated(t, 7200*time.Second); got != litConfig.IdleModeDuration {
			t.Fatalf("MaxInterval %v, want %v", got, litConfig.IdleModeDuration)
		}
	})
	t.Run("grants LIT ICD publisher maxInterval === idleModeDuration when the client requests a lower ceiling", func(t *testing.T) {
		t.Parallel()
		if got := negotiated(t, 1800*time.Second); got != litConfig.IdleModeDuration {
			t.Fatalf("MaxInterval %v, want %v", got, litConfig.IdleModeDuration)
		}
	})
}
