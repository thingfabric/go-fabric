// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"fmt"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im/subscription"
)

// TestLevelControlSetAttributesAdvancesPerReport pins the current
// behaviour of one host SetAttributes that changes CurrentLevel and
// OnLevel of a held LevelControl server on a bridged endpoint: the
// server reports the set as two changes (cluster/levelcontrol
// TestSetAttributesReportsWhatChanged) and the endpoint's DataVersion
// advances twice, the throttle's later report adding nothing. matter.js
// advances the version once per commit that changed a value
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1674 at
// db91886c), so the measured two is an open gap, not the target:
// notes/parity/matter_behaviour_findings.md F-db91886c-10. When it
// closes, this test pins one advance.
func TestLevelControlSetAttributesAdvancesPerReport(t *testing.T) {
	t.Parallel()
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprintf("ManageTransitions=%v", managed), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				clk := clocktest.New(time.Unix(5000, 0))
				l10 := uint8(10)
				srv, err := levelcontrol.New(levelcontrol.HeldConfig{
					Features: levelcontrol.FeatureOnOff | levelcontrol.FeatureLighting, Clock: clk,
					CurrentLevel: &l10, ManageTransitions: managed,
				})
				if err != nil {
					t.Fatal(err)
				}
				h := newAppHarness(t, appDevice{deviceType: 0x0101, servers: []contract.ClusterServer{srv}})
				h.bridge.AttachSubscriptionManager(subscription.NewManager(subscription.Config{}, nil))
				ep := h.bridge.Topology().FindByID(h.endpoints[0x0101])
				v0 := ep.ClusterDataVersion(lvldef.ClusterID)
				step := func(when string, advance uint32) {
					t.Helper()
					if got := ep.ClusterDataVersion(lvldef.ClusterID); got != v0+advance {
						t.Fatalf("%s: DataVersion advanced %d, want %d", when, got-v0, advance)
					}
				}
				if err := srv.SetAttributes(map[uint32]any{
					levelcontrol.AttrCurrentLevel: uint8(30), levelcontrol.AttrOnLevel: uint8(60),
				}); err != nil {
					t.Fatal(err)
				}
				// Current behaviour, F-db91886c-10: one advance per change
				// report; matter.js advances once for the commit.
				step("one SetAttributes of CurrentLevel and OnLevel", 2)
				clk.Advance(cluster.QuietMinimumInterval)
				step("the throttle's report after it", 2)
			})
		})
	}
}
