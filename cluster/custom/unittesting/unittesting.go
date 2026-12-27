// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to support/chip-testing/src/cert/unit-testing-cluster.ts (matter.js) — pin lifts are followed function by function.

// Package unittesting is the UnitTesting cluster (0xFFF1FC05),
// connectedhomeip's cluster for tests, as far as matter.js states it: four
// writable attributes with data types absent from the standard clusters. It is in no
// Matter specification and not in the module's snapshot of the Matter model
// (parity/schema.json); parity/custom.json holds it.
//
// Importing the package registers nothing. A controller that reads or writes
// the cluster by its types, and a node that serves it, call
// spec.Register(unittesting.Definition) before they start; until then the
// cluster is one without a definition. The registry is the process's, so the
// registration also decides how a server of that id is decoded, and a program
// that has a definition of its own for the id registers that one alone.
package unittesting

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// ClusterID is the cluster's id, one of the vendor id 0xFFF1 for tests.
const ClusterID datatype.ClusterID = 0xFFF1FC05

// The attributes.
const (
	AttrFloatSingle         datatype.AttributeID = 0x17
	AttrOctetString         datatype.AttributeID = 0x19
	AttrStructAttr          datatype.AttributeID = 0x25
	AttrListLongOctetString datatype.AttributeID = 0x2A
)

// SimpleStruct is CHIP's SimpleStruct
// (unit-testing-cluster.ts:35-61 at 2fc8945be), without field 8, which nobody
// writes. Every field is optional — matter.js's @field states no conformance —
// so an absent one stays absent through a write and its read-back.
type SimpleStruct struct {
	A *uint8
	B *bool
	C *uint8 // SimpleEnum
	D *[]byte
	E *string
	F *uint8 // CHIP's SimpleBitmap, as the integer it is on the wire (unit-testing-cluster.ts:52)
	G *float32
	H *float64
}

// EncodeTLV implements spec.Encodable.
func (v SimpleStruct) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	spec.PutOptional(enc, tlv.ContextTag(0), v.A, spec.PutUint[uint8])
	spec.PutOptional(enc, tlv.ContextTag(1), v.B, spec.PutBool)
	spec.PutOptional(enc, tlv.ContextTag(2), v.C, spec.PutUint[uint8])
	spec.PutOptional(enc, tlv.ContextTag(3), v.D, spec.PutBytes)
	spec.PutOptional(enc, tlv.ContextTag(4), v.E, spec.PutString)
	spec.PutOptional(enc, tlv.ContextTag(5), v.F, spec.PutUint[uint8])
	spec.PutOptional(enc, tlv.ContextTag(6), v.G, spec.PutFloat32)
	spec.PutOptional(enc, tlv.ContextTag(7), v.H, spec.PutFloat64)
	_ = enc.EndContainer()
}

// DecodeTLV decodes the structure n into v.
func (v *SimpleStruct) DecodeTLV(n spec.Node) error {
	return spec.DecodeFields(n, "SimpleStruct",
		spec.Bind(0, "a", false, &v.A, spec.DecodeOptional(spec.DecodeUint[uint8](8))),
		spec.Bind(1, "b", false, &v.B, spec.DecodeOptional(spec.DecodeBool)),
		spec.Bind(2, "c", false, &v.C, spec.DecodeOptional(spec.DecodeUint[uint8](8))),
		spec.Bind(3, "d", false, &v.D, spec.DecodeOptional(spec.DecodeBytes)),
		spec.Bind(4, "e", false, &v.E, spec.DecodeOptional(spec.DecodeString)),
		spec.Bind(5, "f", false, &v.F, spec.DecodeOptional(spec.DecodeUint[uint8](8))),
		spec.Bind(6, "g", false, &v.G, spec.DecodeOptional(spec.DecodeFloat32)),
		spec.Bind(7, "h", false, &v.H, spec.DecodeOptional(spec.DecodeFloat64)),
	)
}

// Definition is the cluster's definition, one value for the process:
// [spec.Register] takes the same pointer again as a no-op.
var Definition = definition()

// definition states the cluster (unit-testing-cluster.ts:83-106 at
// 2fc8945be): no features, commands or events, four attributes, each
// "writable" — access RW, View to read and Operate to write — and not
// nonvolatile. The source states no ClusterRevision; 1 is what matter.js serves
// for such a cluster (packages/model/src/logic/SelectDefaultValue.ts:28-31, the
// ClusterRevision of packages/model/src/models/ClusterModel.ts:154-161), as its test
// application does for this one. The source
// states no conformance for them and neither does the definition, which reads as
// optional: a server names the ones it has.
//
// The definition matterjs-server registers for the same id
// (packages/custom-clusters/src/clusters/unit-testing.ts:28-75 at 9df552b)
// has the same four attributes and differs in SimpleStruct: its fields 0 to 7
// are mandatory, f is the bitmap SimpleBitmap where matter.js has the integer
// it is on the wire, and there is an optional field 8, i, of the enum
// TestGlobalEnum.
func definition() *spec.Cluster {
	rw := spec.Access{RW: spec.RWReadWrite}
	u8 := spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}
	octets := spec.Type{Name: "octstr", Kind: spec.KindBytes}
	simpleEnum := &spec.Enum{Name: "SimpleEnum", Bits: 8, Values: []spec.EnumValue{
		{Value: 0, Name: "Unspecified"}, {Value: 1, Name: "ValueA"}, {Value: 2, Name: "ValueB"}, {Value: 3, Name: "ValueC"},
	}}
	simpleStruct := &spec.Struct{Name: "SimpleStruct", Fields: []spec.Field{
		{ID: 0, Name: "a", Type: u8},
		{ID: 1, Name: "b", Type: spec.Type{Name: "bool", Kind: spec.KindBool}},
		{ID: 2, Name: "c", Type: spec.Type{Name: "SimpleEnum", Kind: spec.KindEnum, Bits: 8, Enum: simpleEnum}},
		{ID: 3, Name: "d", Type: octets},
		{ID: 4, Name: "e", Type: spec.Type{Name: "string", Kind: spec.KindString}},
		{ID: 5, Name: "f", Type: u8},
		{ID: 6, Name: "g", Type: spec.Type{Name: "single", Kind: spec.KindFloat32}},
		{ID: 7, Name: "h", Type: spec.Type{Name: "double", Kind: spec.KindFloat64}},
	}}
	return &spec.Cluster{
		ID: ClusterID, Name: "UnitTesting", Revision: 1,
		Attributes: []spec.Attribute{
			{
				ID: AttrFloatSingle, Name: "floatSingle", Type: spec.Type{Name: "single", Kind: spec.KindFloat32},
				Access: rw,
			},
			{
				ID: AttrOctetString, Name: "octetString", Type: octets,
				Access: rw,
			},
			{
				ID: AttrStructAttr, Name: "structAttr", Type: spec.Type{Name: "SimpleStruct", Kind: spec.KindStruct, Struct: simpleStruct},
				Access: rw,
				Decode: func(n spec.Node) (any, error) { return spec.DecodeStruct[SimpleStruct](n) },
			},
			{
				ID: AttrListLongOctetString, Name: "listLongOctetString",
				Type:   spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{Type: octets}},
				Access: rw,
				Decode: func(n spec.Node) (any, error) { return spec.DecodeList(spec.DecodeBytes)(n) },
			},
		},
	}
}
