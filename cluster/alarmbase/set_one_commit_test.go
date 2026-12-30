// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package alarmbase_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/alarmbase"
	dwa "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of Mask and State is one
// commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := alarmbase.NewDishwasherAlarm(alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Supported: 0x3, Latch: 0x1})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*alarmbase.Server", srv, map[datatype.AttributeID]any{
		dwa.AttrMask: uint32(0x3), dwa.AttrState: uint32(0x1),
	})
}
