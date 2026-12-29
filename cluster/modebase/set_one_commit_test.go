// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of one attribute is one commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := modebase.NewLaundryWasherMode(modebase.Config{Version: versiontest.Profile(), Changer: &changer{}, SupportedModes: laundryModes})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*modebase.Server", srv, map[datatype.AttributeID]any{rvcrunmode.AttrCurrentMode: uint8(1)})
}
