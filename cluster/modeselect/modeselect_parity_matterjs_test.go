// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package modeselect_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/modeselect"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestServerMatchesTheGeneratedDefinition holds the server against
// matter.js mode-select-cluster.element.ts for the one feature selection
// it serves (none, DEPONOFF clear).
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	spectest.CheckServer(t, mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: coffeeSource()})), msdef.Definition(versiontest.Profile()), 0)
}

// TestBoundsMatchTheDefinition pins Description's encode-time bound to the
// constraint of the element file; the list and label bounds are pinned in
// cluster/spec/modeselect, where they live.
func TestBoundsMatchTheDefinition(t *testing.T) {
	t.Parallel()
	maxOf := func(name string) int64 {
		a := msdef.Definition(versiontest.Profile()).AttributeByName(name)
		if a == nil || a.Constraint.Max == nil {
			t.Fatalf("%s has no max constraint", name)
		}
		return a.Constraint.Max.Int
	}
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: coffeeSource()}))
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.AttrDescription)
	if got, ok := v.(tlv.BoundedString); !ok || int64(got.MaxBytes) != maxOf("Description") {
		t.Errorf("Description = %#v, want the bound %d", v, maxOf("Description"))
	}
}

// TestChangeToModeTakesTheGeneratedRequest pins the shape the bridge hands
// over once the definition is registered.
func TestChangeToModeTakesTheGeneratedRequest(t *testing.T) {
	t.Parallel()
	src := coffeeSource()
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 1}); err != nil {
		t.Fatalf("ChangeToMode: %v", err)
	}
	if len(src.changed) != 1 || src.changed[0] != 1 {
		t.Errorf("host saw %v, want [1]", src.changed)
	}
}
