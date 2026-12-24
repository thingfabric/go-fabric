// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"errors"
	"math"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
)

var (
	modeEnum = &spec.Enum{Name: "ModeEnum", Bits: 8, Values: []spec.EnumValue{
		{Value: 0, Name: "Off"},
		{Value: 1, Name: "Turbo", Conformance: name("TB")},
	}}
	flagsBitmap = &spec.Bitmap{Name: "Flags", Bits: 8, Members: []spec.BitmapMember{{Name: "A", Bit: 0, Width: 1}, {Name: "B", Bit: 1, Width: 2}}}
)

type features map[string]bool // defined name → supported

func (f features) Defined(name string) bool   { _, ok := f[name]; return ok }
func (f features) Supported(name string) bool { return f[name] }

func name(n string) schema.Conformance { return schema.Conformance{Op: schema.ConfName, Name: n} }

func op(o schema.ConformanceOp, args ...schema.Conformance) schema.Conformance {
	return schema.Conformance{Op: o, Args: args}
}

func rw(id datatype.AttributeID, n string, t spec.Type, q spec.Quality, c spec.Constraint) spec.Attribute {
	return spec.Attribute{
		ID: id, Name: n, Type: t, Conformance: op(schema.ConfMandatory),
		Access: spec.Access{RW: spec.RWReadWrite, Read: datatype.PrivilegeView, Write: datatype.PrivilegeOperate}, Quality: q, Constraint: c,
	}
}

var writeCluster = &spec.Cluster{
	ID: 0xFFF1_FC02, Name: "Write", Revision: 1,
	Features: []spec.Feature{{Name: "TB", Title: "Turbo", Bit: 0, Conformance: op(schema.ConfOptional)}},
	Attributes: []spec.Attribute{
		rw(0, "Level", spec.Type{Kind: spec.KindUint, Bits: 8}, spec.Quality{}, spec.Constraint{Text: "1 to 200", Min: &spec.Bound{Int: 1}, Max: &spec.Bound{Int: 200}}),
		rw(1, "Hours", spec.Type{Kind: spec.KindUint, Bits: 24}, spec.Quality{Nullable: true}, spec.Constraint{}),
		rw(2, "Offset", spec.Type{Kind: spec.KindInt, Bits: 16}, spec.Quality{Nullable: true}, spec.Constraint{Text: "min -27315", Min: &spec.Bound{Int: -27315}}),
		rw(3, "Mode", spec.Type{Kind: spec.KindEnum, Bits: 8, Enum: modeEnum}, spec.Quality{}, spec.Constraint{}),
		rw(4, "Flags", spec.Type{Kind: spec.KindBitmap, Bits: 8, Bitmap: flagsBitmap}, spec.Quality{}, spec.Constraint{}),
		rw(5, "Scale", spec.Type{Kind: spec.KindFloat32}, spec.Quality{}, spec.Constraint{Text: "minScale to maxScale", Min: &spec.Bound{Ref: "minScale"}, Max: &spec.Bound{Ref: "maxScale"}}),
		rw(6, "On", spec.Type{Kind: spec.KindBool}, spec.Quality{}, spec.Constraint{}),
		rw(7, "Label", spec.Type{Kind: spec.KindString}, spec.Quality{}, spec.Constraint{Text: "max 4", Max: &spec.Bound{Int: 4}}),
		rw(8, "Key", spec.Type{Kind: spec.KindBytes}, spec.Quality{}, spec.Constraint{Text: "2", Value: &spec.Bound{Int: 2}}),
		rw(9, "List", spec.Type{Kind: spec.KindList}, spec.Quality{}, spec.Constraint{}),
		rw(10, "Choice", spec.Type{Kind: spec.KindUint, Bits: 8}, spec.Quality{}, spec.Constraint{Text: "0, 5 to 6", Parts: []spec.Constraint{
			{Value: &spec.Bound{Int: 0}}, {Min: &spec.Bound{Int: 5}, Max: &spec.Bound{Int: 6}},
		}}),
		rw(11, "Computed", spec.Type{Kind: spec.KindUint, Bits: 8}, spec.Quality{}, spec.Constraint{Text: "max x - 1", Max: &spec.Bound{Expr: plus("x", -1)}}),
		{ID: 12, Name: "MinScale", Type: spec.Type{Kind: spec.KindFloat32}, Conformance: op(schema.ConfMandatory), Access: spec.Access{RW: spec.RWRead}},
		{ID: 13, Name: "MaxScale", Type: spec.Type{Kind: spec.KindFloat32}, Conformance: op(schema.ConfMandatory), Access: spec.Access{RW: spec.RWRead}},
		rw(14, "Fixed", spec.Type{Kind: spec.KindUint, Bits: 8}, spec.Quality{Fixed: true}, spec.Constraint{}),
		rw(15, "Wide", spec.Type{Kind: spec.KindUint, Bits: 64}, spec.Quality{}, spec.Constraint{}),
		rw(16, "Signed", spec.Type{Kind: spec.KindInt, Bits: 64}, spec.Quality{}, spec.Constraint{}),
		{ID: 17, Name: "Unserved", Conformance: op(schema.ConfOptional), Access: spec.Access{RW: spec.RWReadWrite}},
		rw(18, "Bounded", spec.Type{Kind: spec.KindUint, Bits: 8}, spec.Quality{}, spec.Constraint{Text: "max unknownPeer", Max: &spec.Bound{Ref: "unknownPeer"}}),
	},
}

func statusOf(err error) contract.Status {
	var sce im.StatusCodeError
	if errors.As(err, &sce) {
		return sce.MatterStatusCode()
	}
	return contract.StatusSuccess
}

func TestValidateWrite(t *testing.T) {
	t.Parallel()
	inst, err := specserver.NewElements(writeCluster, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	peers := func(id datatype.AttributeID) (any, bool) {
		switch id {
		case 12:
			return float32(0.5), true
		case 13:
			return float32(2), true
		}
		return nil, false
	}
	ok := []struct {
		attr  datatype.AttributeID
		value any
		want  any
	}{
		{0, uint8(1), uint64(1)},
		{0, int64(200), uint64(200)},
		{1, nil, nil},
		{1, uint32(0xFFFFFE), uint64(0xFFFFFE)},
		{2, int16(-27315), int64(-27315)},
		{2, uint8(5), int64(5)},
		{3, uint64(0), uint64(0)},
		{4, uint8(0b111), uint64(0b111)},
		{5, float32(1.5), float64(1.5)},
		{5, int64(1), float64(1)},
		{6, true, true},
		{7, "abcd", "abcd"},
		{7, "äö", "äö"}, // four bytes in UTF-8 (matter.js #4995)
		{8, []byte{1, 2}, []byte{1, 2}},
		{9, []any{1}, []any{1}},
		{10, uint8(0), uint64(0)},
		{10, uint8(6), uint64(6)},
		{11, uint8(250), uint64(250)},
		{15, uint64(math.MaxUint64), uint64(math.MaxUint64)},
		{16, int64(math.MinInt64), int64(math.MinInt64)},
		{18, uint8(9), uint64(9)},
		{0, uint(3), uint64(3)},
		{2, int32(1), int64(1)},
		{2, int(1), int64(1)},
		{2, uint16(1), int64(1)},
		{0, int8(4), uint64(4)},
	}
	for _, tc := range ok {
		got, err := inst.ValidateWrite(tc.attr, tc.value, peers)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("attr %d = %v (%T): (%v %T, %v), want %v", tc.attr, tc.value, tc.value, got, got, err, tc.want)
		}
	}
	bad := []struct {
		attr   datatype.AttributeID
		value  any
		status contract.Status
	}{
		{99, uint8(1), contract.StatusUnsupportedAttribute},
		{17, uint8(1), contract.StatusUnsupportedAttribute},
		{12, float32(1), contract.StatusUnsupportedWrite},
		{14, uint8(1), contract.StatusUnsupportedWrite},
		{0, nil, contract.StatusConstraintError},
		{0, uint8(0), contract.StatusConstraintError},
		{0, uint16(256), contract.StatusConstraintError},
		{0, int64(-1), contract.StatusConstraintError},
		{0, "1", contract.StatusConstraintError},
		{7, "äöü", contract.StatusConstraintError}, // three characters, six bytes over "max 4" (matter.js #4995)
		{1, uint32(0xFFFFFF), contract.StatusConstraintError},
		{2, int64(-32768), contract.StatusConstraintError},
		{2, int64(-27316), contract.StatusConstraintError},
		{2, uint64(math.MaxUint64), contract.StatusConstraintError},
		{2, "x", contract.StatusConstraintError},
		{3, uint8(1), contract.StatusConstraintError}, // Turbo needs TB
		{3, uint8(7), contract.StatusConstraintError},
		{4, uint8(0b1000), contract.StatusConstraintError},
		{5, float32(3), contract.StatusConstraintError},
		{5, math.NaN(), contract.StatusConstraintError},
		{5, "x", contract.StatusConstraintError},
		{6, uint8(1), contract.StatusConstraintError},
		{7, "abcde", contract.StatusConstraintError},
		{7, 5, contract.StatusConstraintError},
		{8, []byte{1}, contract.StatusConstraintError},
		{8, "ab", contract.StatusConstraintError},
		{10, uint8(3), contract.StatusConstraintError},
	}
	for _, tc := range bad {
		if _, err := inst.ValidateWrite(tc.attr, tc.value, peers); statusOf(err) != tc.status {
			t.Errorf("attr %d = %v: %v, want status 0x%02X", tc.attr, tc.value, err, uint8(tc.status))
		}
	}
	// Without peers, a reference bound admits every value.
	if _, err := inst.ValidateWrite(5, float32(9), nil); err != nil {
		t.Errorf("unresolved reference: %v", err)
	}
	turbo, err := specserver.NewElements(writeCluster, specserver.Selection{Features: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turbo.ValidateWrite(3, uint8(1), nil); err != nil {
		t.Errorf("Turbo with TB: %v", err)
	}
	if e := (&spec.StatusError{Status: contract.StatusFailure, Msg: "m"}); e.Error() != "m" || e.MatterStatusCode() != contract.StatusFailure {
		t.Error("StatusError")
	}
}

// TestValidateWriteGlobalIsUnsupportedWrite holds the direct write on a
// global attribute to UNSUPPORTED_WRITE, the status the dispatcher answers
// on the wire (endpoint/dispatcher.go, WriteAuthorized) — the generated
// definitions do not list the globals, so without the early answer a
// direct MatterWrite would report UNSUPPORTED_ATTRIBUTE. The IDs either side
// of the range stay UNSUPPORTED_ATTRIBUTE.
func TestValidateWriteGlobalIsUnsupportedWrite(t *testing.T) {
	t.Parallel()
	inst, err := specserver.NewElements(writeCluster, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		attr   datatype.AttributeID
		value  any
		status contract.Status
	}{
		{"GeneratedCommandList", spec.AttrGeneratedCommandList, []any{}, contract.StatusUnsupportedWrite},
		{"AcceptedCommandList", spec.AttrAcceptedCommandList, []any{}, contract.StatusUnsupportedWrite},
		{"EventList", spec.AttrEventList, []any{}, contract.StatusUnsupportedWrite},
		{"AttributeList", spec.AttrAttributeList, []any{}, contract.StatusUnsupportedWrite},
		{"FeatureMap", spec.AttrFeatureMap, uint32(1), contract.StatusUnsupportedWrite},
		{"ClusterRevision", spec.AttrClusterRevision, uint16(1), contract.StatusUnsupportedWrite},
		{"below the range", 0xFFF7, uint8(1), contract.StatusUnsupportedAttribute},
		{"above the range", 0xFFFE, uint8(1), contract.StatusUnsupportedAttribute},
	} {
		if _, err := inst.ValidateWrite(tc.attr, tc.value, nil); statusOf(err) != tc.status {
			t.Errorf("%s (0x%04X): %v, want status 0x%02X", tc.name, uint32(tc.attr), err, uint8(tc.status))
		}
	}
}
