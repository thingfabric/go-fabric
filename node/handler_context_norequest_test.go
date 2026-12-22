// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestNodeHandlerContextReachesNoRequestAttributeChange: a change no
// request caused — the scene invalidation an OnOff command's change makes
// through the scenes port, a module seam without a context — reaches the
// host's OnAttributeChanged with the HandlerContext values, the run's
// (concept v15 §D row 2; review #811 MEDIUM-1).
func TestNodeHandlerContextReachesNoRequestAttributeChange(t *testing.T) {
	_, p, _, _, ep := hookedLamp(t, stamped)
	ctx := parityCtx(t)
	add, err := fabrictest.Invoke(ctx, p, ep, scenesdef.AddSceneRequest{
		SceneId: 1, SceneName: "evening",
		ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{
			ClusterId:          onoffdef.ClusterID,
			AttributeValueList: []scenesdef.AttributeValuePairStruct{{AttributeId: onoffdef.AttrOnOff, ValueUnsigned8: new(uint8(1))}},
		}},
	})
	if err != nil || add.Status != contract.StatusSuccess {
		t.Fatalf("AddScene: %v, %v", add.Status, err)
	}
	if _, err := fabrictest.Invoke(ctx, p, ep, scenesdef.RecallSceneRequest{SceneId: 1}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var surfaces []string
	defer p.Device.Node().Observe(node.Observers{OnAttributeChanged: func(ctx context.Context, c node.AttributeChange) {
		if c.Endpoint == ep && c.Cluster == scenesdef.ClusterID {
			mu.Lock()
			surfaces = append(surfaces, surfaceOf(ctx))
			mu.Unlock()
		}
	}})()
	off := onCmd()
	off.Command = datatype.CommandID(uint32(onoffdef.CmdOff))
	if _, err := fabrictest.Invoke(ctx, p, ep, off); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(surfaces) == 0 {
		t.Fatal("the Off command invalidated no scene")
	}
	for i, s := range surfaces {
		if s != "matter" {
			t.Errorf("scene change %d reached OnAttributeChanged under surface %q, want %q", i, s, "matter")
		}
	}
}

// TestNodeHandlerContextReachesNoRequestEvent: the AccessControlEntryChanged
// event AddNOC's admin entry raises through a module seam without a
// context reaches the host's OnEvent with the HandlerContext values
// (concept v15 §D row 2; review #811 MEDIUM-1).
func TestNodeHandlerContextReachesNoRequestEvent(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.HandlerContext = stamped
	n := newNode(t, cfg)
	var mu sync.Mutex
	var surfaces []string
	defer n.Observe(node.Observers{OnEvent: func(ctx context.Context, e node.Event) {
		if e.Cluster == acldef.ClusterID && e.Event == acldef.EventAccessControlEntryChanged {
			mu.Lock()
			surfaces = append(surfaces, surfaceOf(ctx))
			mu.Unlock()
		}
	}})()
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	if _, err := c.Commission(ctx); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(surfaces) == 0 {
		t.Fatal("commissioning raised no AccessControlEntryChanged")
	}
	if surfaces[0] != "matter" {
		t.Errorf("the admin entry's event reached OnEvent under surface %q, want %q", surfaces[0], "matter")
	}
}
