// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAListenerMayCommandTheServer: a listener told a command's level or a
// step's sends the server a command and returns. Neither the engine nor the
// command queue is held while it runs.
func TestAListenerMayCommandTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		level := uint8(1)
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version: versiontest.Profile(), Features: lvldef.FeatureLighting, CurrentLevel: &level, ManageTransitions: true,
		}))
		stops := 0
		defer srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
			if _, ok := c.Value(lvldef.AttrCurrentLevel); !ok {
				return
			}
			stops++
			if _, err := srv.MatterInvoke(ctx, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
				t.Error(err)
			}
		})()
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100}); err != nil {
			t.Fatal(err)
		}
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(20))}); err != nil {
			t.Fatal(err)
		}
		sleep(3 * time.Second)
		if stops != 2 {
			t.Errorf("%d changes of the level, want the command's and the one step the listener stopped the transition at", stops)
		}
	})
}

// TestTheChangeAfterARestoreStartsFromTheRestoredLevel: the level the start-up
// rule left is the one the next change replaces, and going back to the kept one
// is a change.
func TestTheChangeAfterARestoreStartsFromTheRestoredLevel(t *testing.T) {
	t.Parallel()
	srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: lvldef.FeatureLighting}))
	if err := srv.RestoreAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: uint8(120), lvldef.AttrStartUpCurrentLevel: uint8(80)}); err != nil {
		t.Fatal(err)
	}
	var told []contract.Change
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })()
	if err := srv.SetAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: uint8(120)}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 {
		t.Fatalf("%d changes, want one", len(told))
	}
	if old, _ := told[0].Old(lvldef.AttrCurrentLevel); old != uint8(80) {
		t.Errorf("the change replaced %v, want 80", old)
	}
}
