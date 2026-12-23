// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
)

// TestScenePairCarriesOneValueOfTheAttribute: a pair counts when it has
// exactly one value and that in the attribute's own field.
func TestScenePairCarriesOneValueOfTheAttribute(t *testing.T) {
	t.Parallel()
	type pair = scenesdef.AttributeValuePairStruct
	narrow, wide := sceneAttr{id: 1}, sceneAttr{id: 1, wide: true}
	for name, tc := range map[string]struct {
		attr sceneAttr
		pair pair
		want uint64
		ok   bool
	}{
		"8 bits":              {narrow, pair{ValueUnsigned8: new(uint8(5))}, 5, true},
		"16 bits":             {wide, pair{ValueUnsigned16: new(uint16(300))}, 300, true},
		"none":                {narrow, pair{}, 0, false},
		"8 bits for 16":       {wide, pair{ValueUnsigned8: new(uint8(5))}, 0, false},
		"16 bits for 8":       {narrow, pair{ValueUnsigned16: new(uint16(5))}, 0, false},
		"signed":              {narrow, pair{ValueSigned8: new(int8(5))}, 0, false},
		"beside a signed one": {narrow, pair{ValueUnsigned8: new(uint8(5)), ValueSigned16: new(int16(5))}, 0, false},
		"beside a wide one":   {wide, pair{ValueUnsigned16: new(uint16(5)), ValueUnsigned64: new(uint64(5))}, 0, false},
		"32 bits":             {wide, pair{ValueUnsigned32: new(uint32(5))}, 0, false},
		"signed 32 bits":      {wide, pair{ValueSigned32: new(int32(5))}, 0, false},
	} {
		if got, ok := tc.attr.valueOf(tc.pair); got != tc.want || ok != tc.ok {
			t.Errorf("%s: %d, %t; want %d, %t", name, got, ok, tc.want, tc.ok)
		}
	}
	for name, tc := range map[string]struct {
		attr sceneAttr
		v    SceneAttributeValue
		want uint64
	}{
		"8 bits":       {narrow, SceneAttributeValue{Unsigned: 5}, 5},
		"8 bits null":  {narrow, SceneAttributeValue{Null: true}, 0xFF},
		"16 bits":      {wide, SceneAttributeValue{Unsigned: 300}, 300},
		"16 bits null": {wide, SceneAttributeValue{Null: true}, 0xFFFF},
	} {
		if got, ok := tc.attr.valueOf(tc.attr.pairOf(tc.v)); !ok || got != tc.want {
			t.Errorf("%s: %d, %t; want %d", name, got, ok, tc.want)
		}
	}
}
