// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetAttributesIsOneCommit: one host set of one attribute is one commit (F-db91886c-10).
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := modebase.NewLaundryWasherMode(modebase.Config{Changer: &changer{}, SupportedModes: laundryModes})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*modebase.Server", srv, map[datatype.AttributeID]any{rvcrunmode.AttrCurrentMode: uint8(1)})
}
