// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/im"
)

// The branches of the conformance judge, the response check and the default
// patcher that the tables of conformance_parity_matterjs_test.go do not
// reach: features on either side, element names, malformed nodes, values of
// other shapes.

var ctDef = &spec.Cluster{
	ID: 0xFFF1FC0B, Name: "CT", Revision: 2,
	Features: []spec.Feature{{Name: "F", Title: "Foo", Bit: 0, Conformance: schema.Conformance{Op: schema.ConfOptional}}},
	Commands: []spec.Command{
		{ID: 1, Name: "Go", Direction: spec.Request, Response: "status"},
		{ID: 2, Name: "Ask", Direction: spec.Request, Response: "Answer"},
		{ID: 3, Name: "Answer", Direction: spec.Response},
	},
	Events:     []spec.Event{{ID: 0, Name: "Happened"}},
	Attributes: []spec.Attribute{{ID: 0, Name: "Peer", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}}},
}

func ctInstance(t *testing.T, features uint32) *Elements {
	t.Helper()
	inst, err := NewElements(ctDef, Selection{Features: features})
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

func cName(n string) schema.Conformance { return schema.Conformance{Op: schema.ConfName, Name: n} }

func cOp(op schema.ConformanceOp, args ...schema.Conformance) schema.Conformance {
	return schema.Conformance{Op: op, Args: args}
}

type ctRecord struct {
	Value *any
	Opts  *ctOpts
}

type ctOpts struct{ Enable *any }

// judged reads c beside the record rec.
func judged(t *testing.T, features uint32, c schema.Conformance, rec ctRecord, scope nameScope) judgement {
	t.Helper()
	s := &spec.Struct{Name: "R", Fields: []spec.Field{{ID: 0, Name: "Value"}, {ID: 1, Name: "Opts"}}}
	j := conformanceJudge{elements: ctInstance(t, features), record: &confRecord{fields: s, value: reflect.ValueOf(rec), choices: map[string]*choiceGroup{}, scope: scope}}
	return j.read(c)
}

func some(v any) *any { return &v }

func TestConformanceJudgeBranches(t *testing.T) {
	t.Parallel()
	set := ctRecord{Value: some(uint8(1))}
	empty := ctRecord{}
	for _, c := range []struct {
		name     string
		features uint32
		conf     schema.Conformance
		rec      ctRecord
		want     conformanceVerdict
	}{
		{"record & feature on", 1, cOp(schema.ConfAnd, cName("Value"), cName("F")), set, verdictRequired},
		{"record & feature off", 0, cOp(schema.ConfAnd, cName("Value"), cName("F")), set, verdictRefused},
		{"feature on | record", 1, cOp(schema.ConfOr, cName("F"), cName("Value")), empty, verdictRequired},
		{"feature off | record", 0, cOp(schema.ConfOr, cName("F"), cName("Value")), set, verdictRequired},
		{"record | feature on", 1, cOp(schema.ConfOr, cName("Value"), cName("F")), empty, verdictRequired},
		{"record | feature off", 0, cOp(schema.ConfOr, cName("Value"), cName("F")), empty, verdictRefused},
		{"feature on ^ record", 1, cOp(schema.ConfXor, cName("F"), cName("Value")), set, verdictRefused},
		{"feature off ^ record", 0, cOp(schema.ConfXor, cName("F"), cName("Value")), set, verdictRequired},
		{"record ^ feature on", 1, cOp(schema.ConfXor, cName("Value"), cName("F")), empty, verdictRequired},
		{"record ^ feature off", 0, cOp(schema.ConfXor, cName("Value"), cName("F")), empty, verdictRefused},
		{"literal & literal", 0, cOp(schema.ConfAnd, schema.Conformance{Op: schema.ConfValue, Value: "1"}, schema.Conformance{Op: schema.ConfValue, Value: "x"}), empty, verdictRequired},
		{"feature off & literal", 0, cOp(schema.ConfAnd, cName("F"), schema.Conformance{Op: schema.ConfValue, Value: "1"}), empty, verdictRefused},
		{"command name", 0, cName("Go"), empty, verdictRequired},
		{"event name", 0, cName("Happened"), empty, verdictRequired},
		{"revision met", 0, schema.Conformance{Op: schema.ConfRevision, Rev: 2}, empty, verdictRequired},
		{"!F", 0, cOp(schema.ConfNot, cName("F")), empty, verdictRequired},
		{"!F enabled", 1, cOp(schema.ConfNot, cName("F")), empty, verdictRefused},
		{"unknown op", 0, schema.Conformance{Op: "?"}, empty, verdictOptional},
		{"group with trailing D", 0, cOp(schema.ConfOtherwise, cName("F"), cName("Value"), schema.Conformance{Op: schema.ConfDeprecated}), set, verdictValue},
		{"group all nonconformant", 0, cOp(schema.ConfOtherwise, cName("F"), cName("F")), empty, verdictRefused},
		{"group runtime then optional", 0, cOp(schema.ConfOtherwise, cOp(schema.ConfAnd, cName("Value"), cName("Value")), schema.Conformance{Op: schema.ConfOptional}), empty, verdictOptional},
		{"dot rhs not a name", 0, cOp(schema.ConfDot, cName("Opts"), schema.Conformance{Op: schema.ConfValue, Value: "1"}), empty, verdictValue},
		{"dot on a literal", 0, cOp(schema.ConfDot, schema.Conformance{Op: schema.ConfValue, Value: "1"}, cName("Enable")), empty, verdictValue},
		{"dot on null value", 0, cOp(schema.ConfDot, schema.Conformance{Op: schema.ConfValue, Value: "null"}, cName("Enable")), empty, verdictValue},
		{"dot on a conformant node", 0, cOp(schema.ConfDot, schema.Conformance{Op: schema.ConfMandatory}, cName("Enable")), empty, verdictValue},
		{"dot on a sibling struct", 0, cOp(schema.ConfDot, cName("Opts"), cName("Enable")), ctRecord{Opts: &ctOpts{Enable: some(true)}}, verdictValue},
		{"dot on an absent sibling", 0, cOp(schema.ConfDot, cName("Opts"), cName("Enable")), empty, verdictValue},
		{"compare a non-value", 0, cOp(schema.ConfEq, schema.Conformance{Op: schema.ConfMandatory}, schema.Conformance{Op: schema.ConfValue, Value: "1"}), empty, verdictRefused},
		{"compare strings ==", 0, cOp(schema.ConfEq, schema.Conformance{Op: schema.ConfValue, Value: `"a"`}, schema.Conformance{Op: schema.ConfValue, Value: `"a"`}), empty, verdictRequired},
		{"compare strings !=", 0, cOp(schema.ConfNe, schema.Conformance{Op: schema.ConfValue, Value: `"a"`}, schema.Conformance{Op: schema.ConfValue, Value: `"b"`}), empty, verdictRequired},
		{"compare strings >", 0, cOp(schema.ConfGt, schema.Conformance{Op: schema.ConfValue, Value: `"a"`}, schema.Conformance{Op: schema.ConfValue, Value: `"b"`}), empty, verdictRefused},
		{"compare numbers <=", 0, cOp(schema.ConfLte, schema.Conformance{Op: schema.ConfValue, Value: "1"}, schema.Conformance{Op: schema.ConfValue, Value: "2.5"}), empty, verdictRequired},
		{"compare numbers <", 0, cOp(schema.ConfLt, schema.Conformance{Op: schema.ConfValue, Value: "1"}, schema.Conformance{Op: schema.ConfValue, Value: "0x02"}), empty, verdictRequired},
		{"compare int sibling", 0, cOp(schema.ConfGte, cName("Value"), schema.Conformance{Op: schema.ConfValue, Value: "-1"}), ctRecord{Value: some(int16(-1))}, verdictRequired},
		{"compare float sibling", 0, cOp(schema.ConfEq, cName("Value"), schema.Conformance{Op: schema.ConfValue, Value: "0.5"}), ctRecord{Value: some(float32(0.5))}, verdictRequired},
		{"choice without parameter", 0, schema.Conformance{Op: schema.ConfChoice, Args: []schema.Conformance{cName("Value")}}, set, verdictValue},
		{"choice gated off", 0, schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1}, Args: []schema.Conformance{cName("F")}}, empty, verdictRefused},
		{"choice gated off by the record", 0, schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1}, Args: []schema.Conformance{cOp(schema.ConfAnd, cName("Value"), cName("Value"))}}, empty, verdictRefused},
		{"optional-if of a feature off", 0, cOp(schema.ConfOptionalIf, cName("F")), empty, verdictRefused},
		{"attribute without peers", 0, cName("Peer"), empty, verdictValue},
		{"outer without resolver", 0, cName("Elsewhere"), empty, verdictValue},
	} {
		if got := judged(t, c.features, c.conf, c.rec, nameScope{}).verdict; got != c.want {
			t.Errorf("%s: verdict %d, want %d", c.name, got, c.want)
		}
	}
	// A name the cluster's attribute answers through peers, and one the
	// outer resolver answers.
	scope := nameScope{peers: func(datatype.AttributeID) (any, bool) { return uint8(3), true }, outer: func(string) (any, bool) { return 1, true }}
	if n := judged(t, 0, cName("Peer"), ctRecord{}, scope); !n.value.defined {
		t.Error("the peer attribute is not resolved")
	}
	if n := judged(t, 0, cName("Elsewhere"), ctRecord{}, scope); !n.value.defined {
		t.Error("the outer name is not resolved")
	}
	if lit := literalOf("word"); lit.v != "word" {
		t.Errorf("literal %v", lit.v)
	}
	if _, ok := numberOf("x"); ok {
		t.Error("a string is a number")
	}
}

// TestConformanceJudgeWithoutARecord holds what a bit's conformance says
// where no record is: features and the revision decide, a name of a record
// leaves it open, and a list decides only where one term is left.
func TestConformanceJudgeWithoutARecord(t *testing.T) {
	t.Parallel()
	optional, disallowed, literal := schema.Conformance{Op: schema.ConfOptional}, schema.Conformance{Op: schema.ConfDisallowed}, schema.Conformance{Op: schema.ConfValue, Value: "1"}
	for _, c := range []struct {
		name string
		conf schema.Conformance
		want conformanceVerdict
	}{
		{"feature off", cName("F"), verdictRefused},
		{"an attribute", cName("Peer"), verdictOpen},
		{"feature off & an attribute", cOp(schema.ConfAnd, cName("F"), cName("Peer")), verdictRefused},
		{"an attribute & feature off", cOp(schema.ConfAnd, cName("Peer"), cName("F")), verdictRefused},
		{"literal & an attribute", cOp(schema.ConfAnd, literal, cName("Peer")), verdictOpen},
		{"an attribute | literal", cOp(schema.ConfOr, cName("Peer"), literal), verdictRequired},
		{"an attribute | feature off", cOp(schema.ConfOr, cName("Peer"), cName("F")), verdictOpen},
		{"an attribute ^ literal", cOp(schema.ConfXor, cName("Peer"), literal), verdictOpen},
		{"!an attribute", cOp(schema.ConfNot, cName("Peer")), verdictOpen},
		{"[an attribute]", cOp(schema.ConfOptionalIf, cName("Peer")), verdictOpen},
		{"an attribute's member", cOp(schema.ConfDot, cName("Peer"), cName("X")), verdictOpen},
		{"an attribute > 1", cOp(schema.ConfGt, cName("Peer"), literal), verdictOpen},
		{"list: feature off, disallowed", cOp(schema.ConfOtherwise, cName("F"), disallowed), verdictDisallowed},
		{"list: feature off alone", cOp(schema.ConfOtherwise, cName("F"), cName("F")), verdictOpen},
		{"list: an attribute, optional", cOp(schema.ConfOtherwise, cName("Peer"), optional), verdictOpen},
		{"list: disallowed, optional", cOp(schema.ConfOtherwise, disallowed, optional), verdictOpen},
		{"choice", schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1}, Args: []schema.Conformance{cName("F")}}, verdictRefused},
	} {
		j := conformanceJudge{elements: ctInstance(t, 0)}
		if got := j.read(c.conf).verdict; got != c.want || j.malformed {
			t.Errorf("%s: verdict %d, malformed %t; want %d", c.name, got, j.malformed, c.want)
		}
	}
	j := conformanceJudge{elements: ctInstance(t, 1)}
	j.read(cOp(schema.ConfGt, cName("F"), literal))
	if !j.malformed {
		t.Error("a feature compared with a number is not malformed")
	}
}

func TestFieldValueShapes(t *testing.T) {
	t.Parallel()
	if v := fieldValueOf(reflect.Value{}); v.defined {
		t.Error("an invalid field is defined")
	}
	if v := fieldValueOf(reflect.ValueOf(spec.NullOf[uint8]())); !v.defined || v.v != nil {
		t.Errorf("a null Nullable = %+v", v)
	}
	if v := fieldValueOf(reflect.ValueOf(spec.ValueOf(uint8(4)))); v.v != uint8(4) {
		t.Errorf("a Nullable value = %+v", v)
	}
	var nilOpts *ctOpts
	if f := fieldOfStruct(reflect.ValueOf(nilOpts), "Enable"); f.IsValid() {
		t.Error("a nil pointer has a field")
	}
	if f := fieldOfStruct(reflect.ValueOf(3), "Enable"); f.IsValid() {
		t.Error("an int has a field")
	}
	if f := fieldOfStruct(reflect.ValueOf(ctOpts{}), "Missing"); f.IsValid() {
		t.Error("a missing field was found")
	}
}

type ctEnumRec struct{ Mode *any }

func TestEnumAndValidatorBranches(t *testing.T) {
	t.Parallel()
	e := &spec.Enum{Name: "E", Bits: 8, Values: []spec.EnumValue{
		{Value: 0, Name: "Zero"},
		{Value: 1, Name: "Chosen", Conformance: schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "c", Num: 1}, Args: []schema.Conformance{cName("F")}}},
		{Value: 2, Name: "ByPeer", Conformance: cName("Peer")},
	}, Ranges: []spec.EnumRange{{Name: "Low", Min: 10, Max: 20, Conformance: cName("F")}}}
	field := spec.Field{ID: 0, Name: "Mode", Type: spec.Type{Kind: spec.KindEnum, Bits: 8, Enum: e}, Quality: spec.Quality{Nullable: true}, Conformance: schema.Conformance{Op: schema.ConfMandatory}}
	s := &spec.Struct{Name: "R", Fields: []spec.Field{field}}
	inst := ctInstance(t, 0)
	check := func(rec ctEnumRec, scope nameScope) error {
		scope.conformance, scope.enums = true, true
		return inst.checkFieldConformance("R", s, reflect.ValueOf(rec), scope)
	}
	for _, c := range []struct {
		name string
		v    any
		ok   bool
	}{
		{"defined", uint8(0), true},
		{"choice member under no feature", uint8(1), false},
		{"peer-gated member without peers", uint8(2), false},
		{"range member gated off", uint8(15), false},
		{"null", nil, true},
		{"not a number", "x", true},
		{"negative", int8(-1), true},
	} {
		if err := check(ctEnumRec{Mode: some(c.v)}, nameScope{}); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok %v", c.name, err, c.ok)
		}
	}
	if err := check(ctEnumRec{Mode: some(uint8(2))}, nameScope{peers: func(datatype.AttributeID) (any, bool) { return uint8(1), true }}); err != nil {
		t.Errorf("peer-gated member with the peer: %v", err)
	}
	// An enum with no members enforces nothing.
	bare := spec.Field{ID: 0, Name: "Mode", Type: spec.Type{Kind: spec.KindEnum, Bits: 8, Enum: &spec.Enum{Name: "B"}}}
	if err := inst.checkFieldConformance("R", &spec.Struct{Name: "R", Fields: []spec.Field{bare}}, reflect.ValueOf(ctEnumRec{Mode: some(uint8(9))}), nameScope{conformance: true, enums: true}); err != nil {
		t.Errorf("a bare enum: %v", err)
	}
	// Static value conformances, a deprecated untyped field and an or-less
	// choice group.
	fields := []spec.Field{
		{ID: 0, Name: "Mode", Conformance: schema.Conformance{Op: schema.ConfDeprecated}},
		{ID: 1, Name: "Value", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfValue, Value: "1"}},
		{ID: 2, Name: "Other", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfValue, Value: "1"}, Quality: spec.Quality{Nullable: true}},
		{ID: 3, Name: "Gone", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: cName("Missing")},
		{ID: 4, Name: "Pick", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "x", Num: 2, OrLess: true}, Args: []schema.Conformance{{Op: schema.ConfOptional}}}},
	}
	type rec struct{ Mode, Value, Other, Gone, Pick *any }
	if err := inst.checkFieldConformance("R", &spec.Struct{Name: "R", Fields: fields}, reflect.ValueOf(rec{Value: some(1)}), nameScope{conformance: true}); err != nil {
		t.Errorf("static values: %v", err)
	}
	if err := inst.checkFieldConformance("R", &spec.Struct{Name: "R", Fields: fields}, reflect.ValueOf(rec{}), nameScope{conformance: true}); err == nil {
		t.Error("a static value conformance does not require its field")
	}
}

type ctAnswer struct{ Yes *any }

// isStatus reports whether err carries the status want.
func isStatus(err error, want contract.Status) bool {
	var sce im.StatusCodeError
	return errors.As(err, &sce) && sce.MatterStatusCode() == want
}

func TestResponseCheckShapes(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{ID: 0xFFF1FC0C, Name: "Q", Revision: 1, Commands: []spec.Command{
		{ID: 1, Name: "Go", Direction: spec.Request, Response: "status"},
		{ID: 2, Name: "Ask", Direction: spec.Request, Response: "Answer"},
		{ID: 3, Name: "Answer", Direction: spec.Response, Decode: func(spec.Node) (any, error) { return ctAnswer{}, nil }, Fields: []spec.Field{{ID: 0, Name: "Yes", Conformance: schema.Conformance{Op: schema.ConfMandatory}, Type: spec.Type{Kind: spec.KindBool}}}},
	}}
	inst, err := NewElements(def, Selection{Commands: []datatype.CommandID{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.checkResponse(9, nil, ctAnswer{}, nil, nil); err != nil {
		t.Errorf("an unknown command: %v", err)
	}
	if err := inst.checkResponse(1, nil, ctAnswer{}, nil, nil); err != nil {
		t.Errorf("a status-only command: %v", err)
	}
	if err := inst.checkResponse(2, nil, ctAnswer{}, nil, nil); err == nil {
		t.Error("an answer without Yes was accepted")
	}
	if err := inst.checkResponse(2, nil, ctAnswer{Yes: some(true)}, nil, nil); err != nil {
		t.Errorf("an answer: %v", err)
	}
	// An absent response is judged as {}: its mandatory Yes is missing
	// (matter.js ProtocolService.ts:617-618, :711-726 at 2fc8945be).
	if err := inst.checkResponse(2, nil, nil, nil, nil); !isStatus(err, contract.StatusFailure) {
		t.Errorf("an absent answer: %v, want FAILURE", err)
	}
	if err := inst.checkResponse(2, nil, (*ctAnswer)(nil), nil, nil); !isStatus(err, contract.StatusFailure) {
		t.Errorf("a nil *answer: %v, want FAILURE", err)
	}
	if err := inst.checkResponse(1, nil, nil, nil, nil); err != nil {
		t.Errorf("a status-only command without a response: %v", err)
	}
	if err := inst.CheckConformance(9, 1, nil); err != nil {
		t.Error(err)
	}
}

type ctPatchStruct struct {
	A *uint8
	B *uint8
	C *[]uint8
	D *uint8
	E *uint8
	F *uint8
	L []ctPatchInner
	N *ctPatchInner
}

type ctPatchInner struct{ X *uint8 }

func TestPatchBranches(t *testing.T) {
	t.Parallel()
	inner := &spec.Struct{Name: "I", Fields: []spec.Field{{ID: 0, Name: "X", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Default: spec.NumberDefault(3)}}}
	s := &spec.Struct{Name: "P", Fields: []spec.Field{
		{ID: 0, Name: "A", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfOptional}, Default: spec.NumberDefault(1)},
		{ID: 1, Name: "B", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 2, Name: "C", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Default: spec.EmptyListDefault{}},
		{ID: 3, Name: "D", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Default: spec.NullDefault{}},
		{ID: 4, Name: "E", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Default: spec.StringDefault("text")},
		{ID: 5, Name: "F", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Default: spec.NumberDefault(-1)},
		{ID: 6, Name: "L", Type: spec.Type{Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Kind: spec.KindStruct, Struct: inner}}}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 7, Name: "N", Type: spec.Type{Kind: spec.KindStruct, Struct: inner}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 8, Name: "Absent", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Default: spec.NumberDefault(1)},
	}}
	def := &spec.Cluster{ID: 0xFFF1FC0D, Name: "P", Revision: 1, Attributes: []spec.Attribute{
		{ID: 0, Name: "V", Type: spec.Type{Kind: spec.KindStruct, Struct: s}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 1, Name: "L", Type: spec.Type{Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Kind: spec.KindStruct, Struct: inner}}}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 2, Name: "S", Type: spec.Type{Kind: spec.KindStruct}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
	}}
	inst, err := NewElements(def, Selection{})
	if err != nil {
		t.Fatal(err)
	}
	in := ctPatchStruct{L: []ctPatchInner{{}}, N: &ctPatchInner{}}
	out, err := inst.PatchDefaults(0, in)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(ctPatchStruct)
	if got.A != nil || got.B != nil || got.C == nil || len(*got.C) != 0 || got.D != nil || got.E != nil || got.F != nil || *got.L[0].X != 3 || *got.N.X != 3 {
		t.Errorf("patched %+v", got)
	}
	if in.L[0].X != nil || in.N.X != nil {
		t.Error("the value handed over was changed")
	}
	for _, v := range []any{(*ctPatchStruct)(nil), 7, []ctPatchInner(nil), struct{}{}} {
		if _, err := inst.PatchDefaults(0, v); err != nil {
			t.Errorf("%T: %v", v, err)
		}
	}
	if _, err := inst.PatchDefaults(1, "not a list"); err != nil {
		t.Error(err)
	}
	if _, err := inst.PatchDefaults(2, struct{}{}); err != nil {
		t.Error(err)
	}
	var iface any = ctPatchStruct{}
	if _, err := inst.PatchDefaults(0, &iface); err != nil {
		t.Error(err)
	}
	// A refusal inside a list entry and a nested struct propagates.
	type stray struct{ Y *uint8 }
	if _, err := inst.PatchDefaults(1, []stray{{Y: new(uint8)}}); err == nil {
		t.Error("a stray entry field was accepted")
	}
	type outer struct{ N *stray }
	if _, _, err := inst.patchStruct(featuresOnly(spec.Context(def, 0)), "V", &spec.Struct{Name: "O", Fields: []spec.Field{{Name: "N", Type: spec.Type{Kind: spec.KindStruct, Struct: inner}}}}, reflect.ValueOf(outer{N: &stray{Y: new(uint8)}})); err == nil {
		t.Error("a stray nested field was accepted")
	}
	srv, err := New(def, Selection{}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Set(context.Background(), 1, []stray{{Y: new(uint8)}}); err == nil {
		t.Error("Set accepted a stray entry field")
	}
	_ = context.Background
}
