// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSceneableAttributesParityMatterJS pins the scene-able attributes and
// how each travels, as matter.js at 2fc8945be derives them from its model: a
// regenerated schema that moves one shows here.
func TestSceneableAttributesParityMatterJS(t *testing.T) {
	t.Parallel()
	want := sceneAttrs{
		0x0006: {{id: 0x0000, boolean: true, max: 1}},
		0x0008: {
			{id: 0x0000, nullable: true, max: 254},
			{id: 0x0004, wide: true, max: 0xFFFF},
		},
		0x0300: {
			{id: 0x0001, max: 254},
			{id: 0x0003, wide: true, max: 65279},
			{id: 0x0004, wide: true, max: 65279},
			// "colorTempPhysicalMinMireds to colorTempPhysicalMaxMireds"
			// (color-control.element.ts:56-58): no number, so the type's.
			{id: 0x0007, wide: true, max: 0xFFFF},
			{id: 0x4000, wide: true, max: 0xFFFF},
			{id: 0x4001, max: 0xFF},
			{id: 0x4002, max: 1},
			{id: 0x4003, max: 0xFF},
			{id: 0x4004, wide: true, max: 0xFFFF},
		},
	}
	if got := sceneableAttributes(versiontest.Profile()); !reflect.DeepEqual(got, want) {
		t.Fatalf("scene-able attributes\n got %+v\nwant %+v", got, want)
	}
}

// TestSceneNumber: what a scene stores for the Go types a server may answer
// an attribute with.
func TestSceneNumber(t *testing.T) {
	t.Parallel()
	level := uint8(7)
	for _, tc := range []struct {
		raw      any
		n        uint64
		null, ok bool
	}{
		{nil, 0, true, true},
		{true, 1, false, true},
		{false, 0, false, true},
		{uint16(300), 300, false, true},
		{-3, 0, false, true},
		{ccdef.EnhancedColorModeColorTemperatureMireds, 2, false, true},
		{&level, 7, false, true},
		{(*uint8)(nil), 0, false, false},
		{spec.ValueOf(uint8(9)), 9, false, true},
		{spec.NullOf[uint8](), 0, true, true},
		{"9", 0, false, false},
		{[]uint8{9}, 0, false, false},
	} {
		if n, null, ok := sceneNumber(tc.raw); n != tc.n || null != tc.null || ok != tc.ok {
			t.Errorf("sceneNumber(%T %v) = %d, %v, %v; want %d, %v, %v", tc.raw, tc.raw, n, null, ok, tc.n, tc.null, tc.ok)
		}
	}
}
