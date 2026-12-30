// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// The Go types of a cluster of which a later version has more: the field Late,
// the mode 2 and the flag 0x2. laterDefinition is the earlier version's.
type (
	laterStruct struct {
		Mode uint8
		Late *uint8
	}
	laterPayload struct {
		Item  *laterStruct
		Items *[]laterStruct
		Flags *uint8
		Late  *uint8
	}
)

func laterDefinition() *spec.Cluster {
	may := schema.Conformance{Text: "O", Op: schema.ConfOptional}
	must := schema.Conformance{Text: "M", Op: schema.ConfMandatory}
	item := spec.Type{Name: "ItemStruct", Kind: spec.KindStruct, Struct: &spec.Struct{Name: "ItemStruct", Fields: []spec.Field{
		{ID: 0, Name: "Mode", Type: spec.Type{Name: "ModeEnum", Kind: spec.KindEnum, Bits: 8, Enum: &spec.Enum{Name: "ModeEnum", Values: []spec.EnumValue{{Name: "Off", Value: 0}, {Name: "On", Value: 1}}}}, Conformance: must},
	}}}
	fields := []spec.Field{
		{ID: 0, Name: "Item", Type: item, Conformance: may},
		{ID: 1, Name: "Items", Type: spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{Name: "entry", Type: item}}, Conformance: may},
		{ID: 2, Name: "Flags", Type: spec.Type{Name: "FlagsBitmap", Kind: spec.KindBitmap, Bits: 8, Bitmap: &spec.Bitmap{Name: "FlagsBitmap", Members: []spec.BitmapMember{{Name: "First", Bit: 0, Width: 1}}}}, Conformance: may},
	}
	decode := func(spec.Node) (any, error) { return laterPayload{}, nil }
	return &spec.Cluster{
		ID: 0xFFF1FC02, Name: "Earlier", Revision: 1,
		Attributes: []spec.Attribute{{ID: 0, Name: "Item", Type: item, Conformance: must, Access: spec.Access{RW: spec.RWRead, Read: datatype.PrivilegeView}}},
		Commands: []spec.Command{
			{ID: 0, Name: "Do", Direction: spec.Request, Response: "DoResponse", Conformance: must, Fields: fields, Decode: decode},
			{ID: 1, Name: "DoResponse", Direction: spec.Response, Conformance: must, Fields: fields, Decode: decode},
		},
		Events: []spec.Event{{ID: 0, Name: "Done", Conformance: must, Fields: fields, Decode: decode}},
	}
}

// TestWhatTheVersionLacksIsRefused: a payload's Go type has every version's
// fields, and one the server's definition does not state is refused by name
// where the node would send it: in a value set, a request, a response and an
// event, whose enum values and bits are held too, at any depth.
func TestWhatTheVersionLacksIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	def := laterDefinition()
	srv, err := specserver.New(def, specserver.Selection{}, specserver.Config{
		Initial:  map[datatype.AttributeID]any{0: laterStruct{}},
		Handlers: map[datatype.CommandID]specserver.CommandHandler{0: func(context.Context, any) (any, error) { return laterPayload{}, nil }},
	})
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	srv.SetEndpoint(1)
	one, two := uint8(1), uint8(2)

	if err := srv.Set(ctx, 0, laterStruct{Late: &one}); !errors.Is(err, specserver.ErrInvalidValue) || !strings.Contains(err.Error(), "Late") {
		t.Errorf("Set with a field the version lacks: %v", err)
	}
	if err := srv.Set(ctx, 0, laterStruct{Mode: 1}); err != nil {
		t.Errorf("Set of what the version has: %v", err)
	}
	late := laterPayload{Late: &one}
	if err := srv.CheckRequest(0, late, nil); err == nil || !strings.Contains(err.Error(), "Late") {
		t.Errorf("a request with the field: %v", err)
	}
	if err := specserver.CheckResponse(ctx, def, 0, 0, laterPayload{}, late, nil); specserver.StatusOf(err) != contract.StatusFailure || !strings.Contains(err.Error(), "Late") {
		t.Errorf("a response with the field: %v", err)
	}
	for want, data := range map[string]any{
		"Done has no field Late":              late,
		"Done.Item has no field Late":         &laterPayload{Item: &laterStruct{Late: &one}},
		"Done.Items[1].Mode: ModeEnum has no": laterPayload{Items: &[]laterStruct{{}, {Mode: 2}}},
		"Done.Flags: FlagsBitmap has no bits": laterPayload{Flags: &two},
	} {
		if err := srv.EmitEvent(ctx, 0, data); !errors.Is(err, specserver.ErrInvalidValue) || !strings.Contains(err.Error(), want) {
			t.Errorf("EmitEvent: %v, want ErrInvalidValue with %q", err, want)
		}
	}
	if len(em.events) != 0 {
		t.Errorf("a refused event was emitted: %+v", em.events)
	}
	if err := srv.EmitEvent(ctx, 0, laterPayload{Item: &laterStruct{Mode: 1}, Flags: &one}); err != nil || len(em.events) != 1 {
		t.Errorf("EmitEvent of what the version has: %v, %d emitted", err, len(em.events))
	}
	if err := srv.EmitEvent(ctx, 0, struct{ Other *uint8 }{&one}); err != nil {
		t.Errorf("a payload in another form: %v", err)
	}
}
