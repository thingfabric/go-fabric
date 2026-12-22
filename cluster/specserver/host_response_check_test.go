// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// TestHostHandlerResponseCheckedEverywhere: the same host handler, whose
// response leaves out a field the request makes mandatory, answers
// FAILURE on the generated server (Handle), on a self-held server over a
// Server (SelfHeld, InvokeHeld) and through HostHandlers called directly, once the dispatcher holds the response
// to the definition (specserver.CheckResponse, decision 339 with H-2); a direct
// call is a local one and is not judged; a correct response passes on
// each (R2-P5-apispec-06).
func TestHostHandlerResponseCheckedEverywhere(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{
		ID: 0xFFF1FC0A, Name: "HostResp", Revision: 1,
		Commands: []spec.Command{
			{
				ID: 1, Name: "Req", Direction: spec.Request, Decode: decodesAs[ctReq](), Response: "Resp", Conformance: op(schema.ConfMandatory),
				Fields: []spec.Field{{ID: 0, Name: "Enable", Type: spec.Type{Kind: spec.KindBool}, Conformance: op(schema.ConfOptional)}},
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
	host := func(context.Context, any) (any, error) { return resp, nil }
	own := func(context.Context, any) (any, error) { return nil, errors.New("the server's own logic ran") }
	newServer := func() *specserver.Server {
		srv, err := specserver.New(def, specserver.Selection{}, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{1: own}})
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	generated := newServer()
	if err := generated.Handle(1, host); err != nil {
		t.Fatal(err)
	}
	held := specserver.NewSelfHeld(newServer())
	if err := held.Handle(1, host); err != nil {
		t.Fatal(err)
	}
	inst, err := specserver.NewElements(def, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	var direct specserver.HostHandlers
	if err := direct.Register(inst, 1, host); err != nil {
		t.Fatal(err)
	}
	paths := map[string]func(ctx context.Context, req any) (any, error){
		"generated": func(ctx context.Context, req any) (any, error) { return generated.MatterInvoke(ctx, 1, req) },
		"SelfHeld":  func(ctx context.Context, req any) (any, error) { return specserver.InvokeHeld(ctx, &held, 1, req) },
		"HostHandlers": func(ctx context.Context, req any) (any, error) {
			r, _, err := direct.Invoke(ctx, 1, req)
			return r, err
		},
	}
	// wire is the call as the dispatcher makes it: the server, then the
	// response held to the definition (specserver.CheckResponse).
	wire := func(call func(context.Context, any) (any, error), req any) error {
		r, err := call(context.Background(), req)
		if err != nil {
			return err
		}
		return specserver.CheckResponse(context.Background(), def, 0, 1, req, r, nil)
	}
	v, yes := uint8(1), true
	for name, call := range paths {
		resp = ctResp{}
		if st := statusOf(wire(call, ctReq{Enable: &yes})); st != contract.StatusFailure {
			t.Errorf("%s: a response without the mandatory Result answered %v over the wire, want FAILURE", name, st)
		}
		if _, err := call(context.Background(), ctReq{Enable: &yes}); err != nil {
			t.Errorf("%s: a local call judged the response: %v", name, err)
		}
		resp = &ctResp{Result: &v}
		if err := wire(call, ctReq{Enable: &yes}); err != nil {
			t.Errorf("%s: a correct response: %v", name, err)
		}
	}
}
