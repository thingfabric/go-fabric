// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to support/chip-testing/src/cert/unit-testing-cluster.ts (matter.js) — pin lifts are followed function by function.

package main

import (
	"bytes"

	"thingfabric.dev/go-fabric/cluster/custom/unittesting"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// The UnitTesting cluster (--unit-testing, TESTING ONLY), chip's cluster for
// tests. The Go-TH leg writes an attribute of each data type in it
// (TC-IDM-3.1, TC-IDM-4.1) and reads it as a manufacturer-specific cluster
// (TC-IDM-2.1 step 21), on the Aggregator (endpoint 1), where matter.js's
// all-clusters test app has it. The definition is package
// cluster/custom/unittesting's; the server is [specserver.New]'s, which stores
// what a write carries, as matter.js's does.
//
// Mirrors matter.js support/chip-testing/src/cert/unit-testing-cluster.ts:63-107
// at 2fc8945be (UNIT_TESTING_ENDPOINT 1, LONG_OCTET_STRING_ENTRY,
// UnitTestingServer and its State), served unconditionally on the
// all-clusters endpoint 1 there (src/AllClustersTestInstance.ts:1198);
// here behind the flag, the daemon serving no test cluster by default.

// unitTestingLongOctetStringEntry is "0123456789abcdef" 32 times, 512 bytes: the
// entry the daemon's list starts with, four times, as on a chip TH
// (unit-testing-cluster.ts:66-70 at 2fc8945be).
var unitTestingLongOctetStringEntry = bytes.Repeat([]byte("0123456789abcdef"), 32)

// newUnitTesting registers the definition and returns its server holding
// matter.js's initial state (unit-testing-cluster.ts:91-106 at 2fc8945be):
// floatSingle 0, octetString empty, structAttr with every field at its
// zero value, listLongOctetString four long entries. Every value is
// Initial: a definition's Default renders a number only as a float64 and
// no octet string or list at all (cluster/spec defaultOf), and an
// attribute without a value is absent from reads and subscriptions.
func newUnitTesting() (*specserver.Server, error) {
	spec.Register(unittesting.Definition)
	zero8, no, empty, none := uint8(0), false, []byte{}, ""
	g, h := float32(0), float64(0)
	entries := make([][]byte, 4)
	for i := range entries {
		entries[i] = unitTestingLongOctetStringEntry
	}
	served := specserver.Selection{Attributes: []datatype.AttributeID{
		unittesting.AttrFloatSingle, unittesting.AttrOctetString, unittesting.AttrStructAttr, unittesting.AttrListLongOctetString,
	}}
	return specserver.New(unittesting.Definition, served, specserver.Config{Initial: map[datatype.AttributeID]any{
		unittesting.AttrFloatSingle: float32(0),
		unittesting.AttrOctetString: []byte{},
		unittesting.AttrStructAttr: unittesting.SimpleStruct{
			A: &zero8, B: &no, C: &zero8, D: &empty, E: &none, F: &zero8, G: &g, H: &h,
		},
		unittesting.AttrListLongOctetString: entries,
	}})
}
