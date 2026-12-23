// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package servicearea_test

import (
	"testing"

	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetIsOneCommit: one host SetAttributes that changes SelectedAreas,
// CurrentArea and EstimatedEndTime is one commit — the change listeners
// hear one Change (F-db91886c-10).
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	srv := newServer(t, vacuum(&device{}))
	paritytest.SetIsOneCommit(t, "*servicearea.Server", srv, map[datatype.AttributeID]any{
		sa.AttrSelectedAreas:    []uint32{7},
		sa.AttrCurrentArea:      uint32(9),
		sa.AttrEstimatedEndTime: uint32(900),
	})
}
