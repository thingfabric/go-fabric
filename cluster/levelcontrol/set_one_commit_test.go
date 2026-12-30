// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"fmt"
	"testing"
	"time"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of CurrentLevel and the
// plain OnLevel and StartUpCurrentLevel is one commit — one change, under
// the transition engine and without it.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprintf("ManageTransitions=%v", managed), func(t *testing.T) {
			t.Parallel()
			l10 := uint8(10)
			srv, err := levelcontrol.New(levelcontrol.HeldConfig{
				Version:  versiontest.Profile(),
				Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, Clock: clocktest.New(time.Unix(0, 0)),
				CurrentLevel: &l10, ManageTransitions: managed,
			})
			if err != nil {
				t.Fatal(err)
			}
			paritytest.SetIsOneCommit(t, "*levelcontrol.Server", srv, map[datatype.AttributeID]any{
				lvldef.AttrCurrentLevel:        uint8(30),
				lvldef.AttrOnLevel:             uint8(60),
				lvldef.AttrStartUpCurrentLevel: uint8(7),
			})
		})
	}
}
