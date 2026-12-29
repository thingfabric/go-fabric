// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestRestoreAppliesStartUpCurrentLevelWhereNewDid: a restored
// StartUpCurrentLevel is applied to CurrentLevel as New applies it
// (initializeLighting, LevelControlServer.ts:209-246), not under the
// Aggregator, and a value the server refuses fails the restore.
func TestRestoreAppliesStartUpCurrentLevelWhereNewDid(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	level, startUp := uint8(10), uint8(80)
	for _, c := range []struct {
		name    string
		bridged bool
		want    uint8
	}{{"the rule applied", false, 80}, {"bridged: as kept", true, 120}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
				Version:      versiontest.Profile(),
				Features:     lvldef.FeatureOnOff | lvldef.FeatureLighting,
				CurrentLevel: &level, Bridged: c.bridged,
			}))
			if err := srv.RestoreAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: uint8(120), lvldef.AttrStartUpCurrentLevel: startUp}); err != nil {
				t.Fatal(err)
			}
			if got, _ := srv.MatterRead(ctx, lvldef.AttrCurrentLevel); got != c.want {
				t.Errorf("CurrentLevel %v, want %d", got, c.want)
			}
			if err := srv.RestoreAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: "not a level"}); err == nil {
				t.Error("a value of another type was restored")
			}
		})
	}
}
