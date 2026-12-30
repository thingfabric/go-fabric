// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	admincommdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
)

// TestCommissioningCompleteEndsTheWindow pins that a successful
// CommissioningComplete closes the commissioning window it came through,
// whichever of AttachRootClusters and AttachCommissioningWindow ran first,
// so the next OpenCommissioningWindow is not answered BUSY. matter.js
// DeviceCommissioner ends commissioning on failsafeContext.commissioned
// (DeviceCommissioner.ts:164); connectedhomeip's TC-CADMIN-1.3 step 9
// opens a window after a commissioning through one.
func TestCommissioningCompleteEndsTheWindow(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		for _, windowFirst := range []bool{true, false} {
			b := newStartedBridge(t)
			gc, gcRole := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{
				Version:            versiontest.Profile(),
				LocationCapability: gencommdef.RegulatoryLocationTypeIndoor, FailSafeExpiryLengthSeconds: 600,
			})
			w := NewDisarmedWindowForTest()
			if windowFirst {
				b.AttachCommissioningWindow(w)
				mustAttachRoot(t, b, []contract.ClusterServer{gc})
			} else {
				mustAttachRoot(t, b, []contract.ClusterServer{gc})
				b.AttachCommissioningWindow(w)
			}
			ctx := context.Background()
			if err := w.OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 600}); err != nil {
				t.Fatal(err)
			}
			// The commissioner arms the fail-safe over PASE (fabric 0); AddNOC
			// moves it onto the new fabric (FailSafeControl.SetCurrentFabric),
			// over whose CASE session CommissioningComplete arrives. An arm
			// over CASE while the window is open is BusyWithOtherAdmin (matter.js #4602).
			pase := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModePASE})
			if r, err := gc.MatterInvoke(pase, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60}); err != nil || r.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
				t.Fatalf("ArmFailSafe over PASE: %v %+v", err, r)
			}
			gcRole.Control().SetCurrentFabric(1)
			fabric := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
			resp, err := gc.MatterInvoke(fabric, 0x04, nil)
			if err != nil || resp.(gencommdef.CommissioningCompleteResponse).ErrorCode != gencommdef.CommissioningErrorOk {
				t.Fatalf("CommissioningComplete: %v %+v", err, resp)
			}
			if s := w.CurrentWindow(context.Background()).Status; s != admincommdef.CommissioningWindowStatusWindowNotOpen {
				t.Fatalf("window-first=%v: window status %v after CommissioningComplete, want closed", windowFirst, s)
			}
			if err := w.OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 600}); err != nil {
				t.Fatalf("window-first=%v: the next OpenWindow failed: %v", windowFirst, err)
			}
		}
	})
}

// TestWindowTransitionsReachSubscribers pins that a window opening and
// closing marks WindowStatus dirty, so a subscription to it reports a
// change (one report after both transitions) — matter.js sets the
// AdministratorCommissioning state, whose $Changed reports it.
// connectedhomeip's TC-CADMIN-1.3 step 9 waits on its WindowStatus
// subscription for the window to close.
func TestWindowTransitionsReachSubscribers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		spy := &reachAttrReporterSpy{}
		mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{
			PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{{
				HasEndpoint: true, HasCluster: true, HasAttribute: true,
				Endpoint: 0, Cluster: admincommdef.ClusterID, Attribute: 0x0000,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		attachSpied(b, mgr)
		w := NewDisarmedWindowForTest()
		b.AttachCommissioningWindow(w)
		if err := w.OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600}); err != nil {
			t.Fatal(err)
		}
		if err := w.RevokeWindow(context.Background()); err != nil {
			t.Fatal(err)
		}
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		spy.mu.Lock()
		defer spy.mu.Unlock()
		if len(spy.calls) == 0 || len(spy.calls[0]) == 0 {
			t.Fatal("a window transition reported nothing to a WindowStatus subscription")
		}
	})
}
