// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/schema"
)

// hooksAdmitDefinition states one request whose mandatory field the
// gate holds, with a Refusal so a misfit is refused rather than logged.
func hooksAdmitDefinition() *spec.Cluster {
	return &spec.Cluster{
		ID: 0xFFF1FC0A, Name: "HooksAdmit", Revision: 1,
		Commands: []spec.Command{{
			ID: 1, Name: "Req", Direction: spec.Request, Decode: decodesAs[ctReq](), Response: "status", Conformance: op(schema.ConfMandatory),
			Fields: []spec.Field{{ID: 0, Name: "Enable", Type: spec.Type{Kind: spec.KindBool}, Conformance: op(schema.ConfMandatory)}},
			Check:  spec.RequestCheck{Refusal: contract.StatusInvalidCommand},
		}},
	}
}

// TestHostHandlersInvokeAdmitsTheRequestFirst: a self-held server's
// command is held by the one request gate in front of every server
// ([specserver.CheckRequest]): a request its definition refuses answers the
// command's Refusal there, so neither the host's handler nor the server's own
// logic runs; HostHandlers.Invoke itself is a local call and does not
// validate (matter.js validates only the commands its interaction layer
// invokes, ProtocolService.ts:340-343 at effbe2151). Earlier the gate sat in
// the removed Hooks.Invoke.
func TestHostHandlersInvokeAdmitsTheRequestFirst(t *testing.T) {
	t.Parallel()
	def := hooksAdmitDefinition()
	inst, err := specserver.NewElements(def, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	var h specserver.HostHandlers
	yes := true
	ctx := context.Background()

	// The gate: a misfit is refused with the Refusal, a fit request passes.
	var se *spec.StatusError
	if err := specserver.CheckRequest(ctx, def, inst.FeatureMap(), 1, ctReq{}, nil); !errors.As(err, &se) || se.Status != contract.StatusInvalidCommand {
		t.Errorf("misfit at the gate: %v, want INVALID_COMMAND", err)
	}
	if err := specserver.CheckRequest(ctx, def, inst.FeatureMap(), 1, ctReq{Enable: &yes}, nil); err != nil {
		t.Errorf("fit at the gate: %v", err)
	}

	// HostHandlers.Invoke on its own: no host handler leaves the server's own
	// logic to run; a host handler runs, misfit or not (a local call).
	if _, handled, err := h.Invoke(ctx, 1, ctReq{}); handled || err != nil {
		t.Errorf("misfit, no handler: handled %v, %v; want the server's own logic", handled, err)
	}
	ran := 0
	if err := h.Register(inst, 1, func(context.Context, any) (any, error) { ran++; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, handled, err := h.Invoke(ctx, 1, ctReq{}); !handled || err != nil || ran != 1 {
		t.Errorf("misfit, host handler, local call: handled %v, %v, ran %d; want the handler", handled, err, ran)
	}
}
