// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package aclsubject_test

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclsubject"
)

// TestCovers holds whom a subject names.
func TestCovers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		subject uint64
		node    datatype.NodeID
		cats    []uint32
		want    bool
	}{
		"the node":                      {0x42, 0x42, nil, true},
		"another node":                  {0x42, 0x43, nil, false},
		"no node id":                    {0, 0, nil, false},
		"a group id":                    {0xFFFF_FFFF_FFFF_0001, 0x42, []uint32{1}, false},
		"the tag":                       {aclsubject.OfCAT(0xABCD_0002), 0x42, []uint32{0xABCD_0002}, true},
		"a higher version":              {aclsubject.OfCAT(0xABCD_0002), 0x42, []uint32{0x0001_0001, 0xABCD_0003}, true},
		"a lower version":               {aclsubject.OfCAT(0xABCD_0002), 0x42, []uint32{0xABCD_0001}, false},
		"another identifier":            {aclsubject.OfCAT(0xABCD_0002), 0x42, []uint32{0xABCE_0002}, false},
		"version 0 in the subject":      {aclsubject.OfCAT(0xABCD_0000), 0x42, []uint32{0xABCD_0000, 0xABCD_0001}, false},
		"version 0 held":                {aclsubject.OfCAT(0xABCD_0001), 0x42, []uint32{0xABCD_0000}, false},
		"no tag held":                   {aclsubject.OfCAT(0xABCD_0001), 0x42, []uint32{0}, false},
		"a tag that reads as a node id": {aclsubject.OfCAT(0xABCD_0001), datatype.NodeID(aclsubject.OfCAT(0xABCD_0001)), nil, false},
	} {
		if got := aclsubject.Covers(tc.subject, tc.node, tc.cats); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// TestSameCATs: two lists hold the same tags whatever their order and
// repetition, and not when either has one the other lacks.
func TestSameCATs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		a, b []uint32
		want bool
	}{
		"none":              {nil, []uint32{}, true},
		"another order":     {[]uint32{1, 2}, []uint32{2, 1}, true},
		"a repetition":      {[]uint32{1, 2, 2}, []uint32{1, 2}, true},
		"one more in a":     {[]uint32{1, 2}, []uint32{1}, false},
		"one more in b":     {[]uint32{1}, []uint32{1, 2}, false},
		"another version":   {[]uint32{0xABCD_0001}, []uint32{0xABCD_0002}, false},
		"none against some": {nil, []uint32{1}, false},
	} {
		if got := aclsubject.SameCATs(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
