// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of two attributes is one
// commit, for ClosureControl (MainState and CurrentErrorList) and
// ClosureDimension (UnitRange and LimitRange).
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	ctl, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: closure.PositioningVentilationFeatures})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*closure.ControlServer", ctl, map[datatype.AttributeID]any{
		closuredef.AttrMainState:        uint8(closuredef.MainStateMoving),
		closuredef.AttrCurrentErrorList: []closuredef.ClosureErrorEnum{closuredef.ClosureErrorBlockedBySensor},
	})
	dim := newDimension(t, chipPanel(&panel{}))
	paritytest.SetIsOneCommit(t, "*closure.DimensionServer", dim, map[datatype.AttributeID]any{
		cd.AttrUnitRange:  cd.UnitRangeStruct{Min: 0, Max: 5000},
		cd.AttrLimitRange: cd.RangePercent100thsStruct{Min: 1000, Max: 9000},
	})
}
