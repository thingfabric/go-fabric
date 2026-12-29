// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/cluster/spec/identify"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// Unit cases of the server beside the ported tables: MarkChanged's refusals
// and report, the unimplemented mandatory commands, the response check,
// the stored defaults and the conformance operators the ported tables do
// not reach.

func TestMarkChangedRefusalsAndReport(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(onoffdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	var seen []contract.Change
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { seen = append(seen, c) })
	before := srv.MatterDataVersion()
	for _, c := range []struct {
		ids  []datatype.AttributeID
		want error
	}{{nil, specserver.ErrNotReportable}, {[]datatype.AttributeID{onoffdef.AttrOnTime}, specserver.ErrNotServed}} {
		if err := srv.MarkChanged(context.Background(), c.ids...); !errors.Is(err, c.want) {
			t.Errorf("MarkChanged(%v) = %v, want %v", c.ids, err, c.want)
		}
	}
	if err := specserver.MarkChanged(context.Background(), srv, onoffdef.AttrOnOff, onoffdef.AttrOnOff); err != nil {
		t.Fatal(err)
	}
	if srv.MatterDataVersion() != before+1 || len(seen) != 1 || !slices.Equal(seen[0].Attributes, []datatype.AttributeID{onoffdef.AttrOnOff}) || seen[0].Origin != contract.OriginHostSet {
		t.Errorf("version %d (from %d), changes %+v", srv.MatterDataVersion(), before, seen)
	}
	for _, c := range []struct {
		def *spec.Cluster
		id  datatype.AttributeID
	}{{identify.Definition(versiontest.Profile()), identify.AttrIdentifyTime}, {gendiagdef.Definition(versiontest.Profile()), gendiagdef.AttrUpTime}} {
		s, err := specserver.New(c.def, specserver.Selection{}, specserver.Config{Unimplemented: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.MarkChanged(context.Background(), c.id); !errors.Is(err, specserver.ErrNotReportable) {
			t.Errorf("%s: %v, want ErrNotReportable", c.def.Name, err)
		}
	}
	if err := specserver.MarkChanged(context.Background(), nil, 0); !errors.Is(err, specserver.ErrNoMarkChanged) {
		t.Errorf("MarkChanged(nil) = %v", err)
	}
}

func TestUnimplementedMandatoryCommands(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(tcdef.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(tcdef.FeatureTemperatureNumber)}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.UnimplementedMandatoryCommands(); !slices.Equal(got, []datatype.CommandID{tcdef.CmdSetTemperature}) {
		t.Fatalf("unimplemented %v", got)
	}
	if err := srv.Handle(tcdef.CmdSetTemperature, func(context.Context, any) (any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if got := srv.UnimplementedMandatoryCommands(); len(got) != 0 {
		t.Errorf("unimplemented %v after Handle", got)
	}
}

type ctReq struct{ Enable *bool }

type ctResp struct{ Result *uint8 }

type ctOther struct{ Other uint8 }

func TestResponseFieldPresence(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{
		ID: 0xFFF1FC09, Name: "Resp", Revision: 1,
		Commands: []spec.Command{
			{
				ID: 1, Name: "Req", Direction: spec.Request, Decode: decodesAs[ctReq](), Response: "Resp", Conformance: op(schema.ConfMandatory),
				Fields: []spec.Field{{ID: 0, Name: "Enable", Type: spec.Type{Kind: spec.KindBool}, Conformance: op(schema.ConfMandatory)}},
			},
			{
				ID: 1, Name: "Resp", Direction: spec.Response, Decode: decodesAs[ctResp](), Conformance: op(schema.ConfMandatory),
				Fields: []spec.Field{{ID: 0, Name: "Result", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{
					Text: "Req.Enable", Op: schema.ConfDot, Args: []schema.Conformance{name("Req"), name("Enable")},
				}}},
			},
		},
	}
	var resp any
	srv, err := specserver.New(def, specserver.Selection{}, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{
		1: func(context.Context, any) (any, error) { return resp, nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	v, yes := uint8(1), true
	for _, c := range []struct {
		name    string
		req     any
		resp    any
		failure bool
	}{
		{"missing", ctReq{Enable: &yes}, ctResp{}, true},
		{"present", ctReq{Enable: &yes}, &ctResp{Result: &v}, false},
		{"disallowed", ctReq{}, ctResp{Result: &v}, true},
		// An absent response is judged as {} (matter.js
		// ProtocolService.ts:617-618, :710-726 at 2fc8945be): Result,
		// required by Req.Enable, is missing; without Enable it is not.
		{"absent payload", ctReq{Enable: &yes}, nil, true},
		{"nil pointer", ctReq{Enable: &yes}, (*ctResp)(nil), true},
		{"absent payload, nothing required", ctReq{}, nil, false},
		{"not a struct", ctReq{Enable: &yes}, 3, false},
		{"another type", ctReq{Enable: &yes}, ctOther{}, false},
	} {
		resp = c.resp
		_, err := wireInvoke(context.Background(), srv, 1, c.req)
		var se *spec.StatusError
		if got := errors.As(err, &se) && se.Status == contract.StatusFailure; got != c.failure {
			t.Errorf("%s: %v, want failure %v", c.name, err, c.failure)
		}
	}
}

type ctNullable struct {
	Mandatory *spec.Nullable[uint8]
	Stated    *spec.Nullable[uint8]
	List      *[]uint8
	Plain     []uint8
}

func TestStoredDefaultsOfNullsAndLists(t *testing.T) {
	t.Parallel()
	s := &spec.Struct{Name: "N", Fields: []spec.Field{
		{ID: 0, Name: "Mandatory", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: op(schema.ConfMandatory), Quality: spec.Quality{Nullable: true}},
		{ID: 1, Name: "Stated", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: op(schema.ConfMandatory), Quality: spec.Quality{Nullable: true}, Default: spec.NullDefault{}},
		{ID: 2, Name: "List", Type: spec.Type{Kind: spec.KindList}, Conformance: op(schema.ConfMandatory), Default: spec.EmptyListDefault{}},
		{ID: 3, Name: "Plain", Type: spec.Type{Kind: spec.KindList}, Conformance: op(schema.ConfOptional), Default: spec.EmptyListDefault{}},
	}}
	def := &spec.Cluster{ID: 0xFFF1FC0A, Name: "N", Revision: 1, Attributes: []spec.Attribute{{ID: 0, Name: "V", Conformance: op(schema.ConfMandatory), Type: spec.Type{Kind: spec.KindStruct, Struct: s}}}}
	inst, err := specserver.NewElements(def, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := inst.PatchDefaults(0, &ctNullable{})
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*ctNullable)
	if got.Mandatory == nil || !got.Mandatory.Null || got.Stated == nil || !got.Stated.Null || got.List == nil || len(*got.List) != 0 || got.Plain != nil {
		t.Errorf("patched %+v", got)
	}
	if v, err := inst.PatchDefaults(0, nil); v != nil || err != nil {
		t.Errorf("nil: %v, %v", v, err)
	}
	if v, err := inst.PatchDefaults(9, 1); v != 1 || err != nil {
		t.Errorf("undefined attribute: %v, %v", v, err)
	}
}

func TestConformanceOperators(t *testing.T) {
	t.Parallel()
	cases := []struct {
		conf   string
		record map[string]any
		ok     bool
	}{
		{"Value == true", map[string]any{"value": true, "test": 1.0}, true},
		{"Value == false", map[string]any{"value": true, "test": 1.0}, false},
		{"Value != null", map[string]any{"value": true, "test": 1.0}, false},
		{"Value == 1.5", map[string]any{"value": true}, true},
		{"Value ^ Other", map[string]any{"value": true, "test": 1.0}, true},
		{"Value ^ Other", map[string]any{"value": true, "other": true, "test": 1.0}, false},
		{"Value & Other", map[string]any{"value": true, "other": true, "test": 1.0}, true},
		{"Value | Other", map[string]any{}, true},
		{"!Value", map[string]any{"test": 1.0}, true},
		{"!Value", map[string]any{"value": true, "test": 1.0}, false},
		{"Value >= 1", map[string]any{"value": true}, true},
	}
	for _, c := range cases {
		fields := []confField{
			{Name: "Value", Type: "bool"},
			{Name: "Other", Type: "bool"},
			{Name: "Test", Type: "int16", Conformance: c.conf},
		}
		def := confCluster(t, nil, fields, nil)
		err := judge(t, def, 0, c.record, nil)
		if (err == nil) != c.ok {
			t.Errorf("%q over %v: %v, want ok %v", c.conf, c.record, err, c.ok)
		}
	}
}
