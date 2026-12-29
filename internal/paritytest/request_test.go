// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest_test

import (
	"errors"
	"testing"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func TestWireRequest(t *testing.T) {
	t.Parallel()
	got, err := paritytest.WireRequest(lvldef.Definition(versiontest.Profile()), lvldef.CmdMoveToLevel,
		map[uint8]any{0: uint8(7), 1: nil, 2: uint64(0), 3: uint16(0)})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := got.(lvldef.MoveToLevelRequest); !ok || r.Level != 7 || !r.TransitionTime.Null {
		t.Errorf("decoded %#v, want Level 7 and a null TransitionTime", got)
	}
	var st im.StatusCodeError
	if _, err := paritytest.WireRequest(lvldef.Definition(versiontest.Profile()), lvldef.CmdMoveToLevel,
		map[uint8]any{0: uint(1000), 1: nil, 2: uint32(0), 3: uint64(0)}); !errors.As(err, &st) || st.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("Level 1000: %v, want CONSTRAINT_ERROR", err)
	}
	for _, v := range []any{true, int(-1), int8(-1), int16(-1), int32(-1), int64(-1), "x", []byte{1}} {
		if _, err := paritytest.WireRequest(lvldef.Definition(versiontest.Profile()), lvldef.CmdMoveToLevel, map[uint8]any{0: v}); err == nil {
			t.Errorf("Level as %T decoded", v)
		}
	}
	if _, err := paritytest.WireRequest(lvldef.Definition(versiontest.Profile()), lvldef.CmdMoveToLevel, map[uint8]any{0: 1.5}); err == nil {
		t.Error("a float64 field encoded")
	}
	if _, err := paritytest.WireRequest(lvldef.Definition(versiontest.Profile()), 0x7F, nil); err == nil {
		t.Error("an unknown command decoded")
	}
}
