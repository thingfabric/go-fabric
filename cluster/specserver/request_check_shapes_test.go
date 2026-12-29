// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

type listReq struct {
	Op    uint8
	Level *uint8
}

// TestCheckRequestShapes: the payloads CheckRequest does not judge (a nil
// pointer, no struct, a type without the definition's fields, a command
// the definition does not state), a nil payload judged as a request
// without fields (ProtocolService.ts:617-618 at 2fc8945be), a pointer
// payload, an absent
// optional field, the enum-member-list constraint, and the gate of
// InvokeHeld refusing before the host's handler.
func TestCheckRequestShapes(t *testing.T) {
	t.Parallel()
	opEnum := &spec.Enum{Name: "OpEnum", Bits: 8, Values: []spec.EnumValue{{Value: 0, Name: "Add"}, {Value: 1, Name: "Modify"}, {Value: 2, Name: "Clear"}}}
	def := &spec.Cluster{
		ID: 0xFFF1_FC0C, Name: "Shapes", Revision: 1,
		Commands: []spec.Command{{
			ID: 0, Name: "Op", Direction: spec.Request, Decode: decodesAs[listReq](), Response: "status", Conformance: op(schema.ConfMandatory),
			Access: spec.Access{Write: datatype.PrivilegeOperate}, Check: spec.RequestCheck{Refusal: contract.StatusInvalidCommand},
			Fields: []spec.Field{
				{
					ID: 0, Name: "Op", Type: spec.Type{Kind: spec.KindEnum, Bits: 8, Enum: opEnum}, Conformance: op(schema.ConfMandatory),
					Constraint: spec.Constraint{Text: "add, modify", Parts: []spec.Constraint{{Value: &spec.Bound{Ref: "add"}}, {Value: &spec.Bound{Ref: "modify"}}}},
				},
				{ID: 1, Name: "Level", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: op(schema.ConfOptional), Quality: spec.Quality{Nullable: true}},
			},
		}},
	}
	calls := 0
	srv, err := specserver.New(def, specserver.Selection{}, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{0: noop}})
	if err != nil {
		t.Fatal(err)
	}
	for name, fields := range map[string]any{
		"nil pointer": (*listReq)(nil), "no struct": 7, "other type": struct{ X int }{},
	} {
		if err := srv.CheckRequest(0, fields, nil); err != nil {
			t.Errorf("%s: %v, want not judged", name, err)
		}
	}
	if err := srv.CheckRequest(0, nil, nil); !errors.Is(err, specserver.ErrConformance) {
		t.Errorf("nil: %v, want the mandatory Op missing", err)
	}
	if err := srv.CheckRequest(9, listReq{}, nil); err != nil {
		t.Errorf("an unstated command: %v", err)
	}
	level := uint8(3)
	if err := srv.CheckRequest(0, &listReq{Op: 1, Level: &level}, nil); err != nil {
		t.Errorf("modify with a level: %v", err)
	}
	if err := srv.CheckRequest(0, listReq{Op: 2}, nil); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("clear, outside \"add, modify\": %v", err)
	}
	if err := srv.CheckRequest(0, listReq{Op: 7}, nil); err == nil {
		t.Error("an undefined enum value passed")
	}

	held := specserver.NewSelfHeld(srv)
	if err := held.Handle(0, func(context.Context, any) (any, error) { calls++; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := wireInvokeHeld(context.Background(), srv, &held, 0, listReq{Op: 2}); statusOf(err) != contract.StatusInvalidCommand || calls != 0 {
		t.Errorf("InvokeHeld of a refused request: %v, %d handler calls", err, calls)
	}

	b, err := specserver.New(bsdef.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(bsdef.FeatureChangeEvent)}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	b.SetMatterEventEmitter(em)
	bh := specserver.NewSelfHeld(b)
	bh.SetEndpoint(9)
	if err := bh.EmitEvent(context.Background(), bsdef.EventStateChange, bsdef.StateChangeEvent{}); err != nil || len(em.events) != 1 || em.events[0].endpoint != 9 {
		t.Errorf("SelfHeld.SetEndpoint: %v, %+v", err, em.events)
	}

	p, err := specserver.New(powersource.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(powersource.FeatureBattery)}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.MarkQuietChanged(context.Background(), powersource.AttrBatPercentRemaining); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("MarkQuietChanged of an unserved attribute: %v", err)
	}
}
