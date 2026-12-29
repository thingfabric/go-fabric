// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestLevelControlSetAttributesAdvancesOnce: one host SetAttributes that
// changes CurrentLevel and OnLevel of a held LevelControl server on a
// bridged endpoint is one commit — the server tells it as one change
// (cluster/levelcontrol TestSetAttributesReportsWhatChanged) and the
// endpoint's DataVersion advances once, the throttle's later report adding
// nothing —, as matter.js advances the version once per commit that
// changed a value
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be). Two separate sets are two commits, a set that changes
// nothing advances nothing, and a subscriber still gets both attributes
// reported.
func TestLevelControlSetAttributesAdvancesOnce(t *testing.T) {
	t.Parallel()
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprintf("ManageTransitions=%v", managed), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				clk := clocktest.New(time.Unix(5000, 0))
				l10 := uint8(10)
				srv, err := levelcontrol.New(levelcontrol.HeldConfig{
					Version:  versiontest.Profile(),
					Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, Clock: clk,
					CurrentLevel: &l10, ManageTransitions: managed,
				})
				if err != nil {
					t.Fatal(err)
				}
				h := newAppHarness(t, appDevice{deviceType: 0x0101, servers: []contract.ClusterServer{srv}})
				spy := &reachAttrReporterSpy{}
				mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
				attachSpied(h.bridge, mgr)
				ep := h.bridge.Topology().FindByID(datatype.EndpointNumber(h.endpoints[0x0101]))
				path := func(attr datatype.AttributeID) im.ConcreteAttributePath {
					return im.ConcreteAttributePath{
						Endpoint: ep.ID, Cluster: lvldef.ClusterID, Attribute: attr,
						HasEndpoint: true, HasCluster: true, HasAttribute: true,
					}
				}
				current, onLevel := path(lvldef.AttrCurrentLevel), path(lvldef.AttrOnLevel)
				if _, err := mgr.Subscribe(subscription.SubscribeArgs{
					PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 60,
					AttributePaths: []im.ConcreteAttributePath{current, onLevel},
				}); err != nil {
					t.Fatal(err)
				}
				v0 := ep.ClusterDataVersion(lvldef.ClusterID)
				step := func(when string, advance uint32) {
					t.Helper()
					if got := ep.ClusterDataVersion(lvldef.ClusterID); got != v0+datatype.DataVersion(advance) {
						t.Fatalf("%s: DataVersion advanced %d, want %d", when, got-v0, advance)
					}
				}
				set := func(values map[datatype.AttributeID]any) {
					t.Helper()
					if err := srv.SetAttributes(context.Background(), specbase.Values(values)); err != nil {
						t.Fatal(err)
					}
				}
				set(map[datatype.AttributeID]any{lvldef.AttrCurrentLevel: uint8(30), lvldef.AttrOnLevel: uint8(60)})
				step("one SetAttributes of CurrentLevel and OnLevel", 1)
				clk.Advance(cluster.QuietMinimumInterval)
				step("the throttle's report after it", 1)

				subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
				spy.mu.Lock()
				var reported []im.ConcreteAttributePath
				for _, call := range spy.calls {
					reported = append(reported, call...)
				}
				spy.calls = nil
				spy.mu.Unlock()
				if !slices.Contains(reported, current) || !slices.Contains(reported, onLevel) {
					t.Errorf("the subscriber was reported %v, want CurrentLevel and OnLevel", reported)
				}

				set(map[datatype.AttributeID]any{lvldef.AttrOnLevel: uint8(70)})
				set(map[datatype.AttributeID]any{lvldef.AttrCurrentLevel: uint8(40)})
				step("two separate sets", 3)
				clk.Advance(cluster.QuietMinimumInterval)
				set(map[datatype.AttributeID]any{lvldef.AttrCurrentLevel: uint8(40), lvldef.AttrOnLevel: uint8(70)})
				step("a set that changes nothing", 3)
			})
		})
	}
}
