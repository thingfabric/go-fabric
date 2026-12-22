// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/schema"
)

type peerReq struct {
	Level uint8
}

// TestInvokeHeldResolvesSiblingAttributes: the request gate in front of a
// self-held server ([specserver.CheckRequest] with the server's attributes as
// peers, as endpoint.TopologyDispatcher runs it) admits a request
// whose field constraint names a sibling attribute ("max Limit") against
// the attribute's current value — the server's peers — before the host's
// handler and before the server's own logic. A level at the limit is
// admitted, one above it refused without a handler call, and a raised
// limit admits it (review II, N6a-test-3, R2-P6-test-3113).
func TestInvokeHeldResolvesSiblingAttributes(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{
		ID: 0xFFF1_FC3A, Name: "Peers", Revision: 1,
		Attributes: []spec.Attribute{{
			ID: 0, Name: "Limit", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: op(schema.ConfMandatory),
		}},
		Commands: []spec.Command{{
			ID: 0, Name: "Op", Direction: spec.Request, Decode: decodesAs[peerReq](), Response: "status", Conformance: op(schema.ConfMandatory),
			Access: spec.Access{Write: datatype.PrivilegeOperate}, Check: spec.RequestCheck{Refusal: contract.StatusInvalidCommand},
			Fields: []spec.Field{{
				ID: 0, Name: "Level", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: op(schema.ConfMandatory),
				Constraint: spec.Constraint{Text: "max Limit", Max: &spec.Bound{Ref: "Limit"}},
			}},
		}},
	}
	for _, path := range []string{"host handler", "server logic"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			calls := 0
			count := func(context.Context, any) (any, error) { calls++; return nil, nil }
			cfg := specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{0: noop}}
			if path == "server logic" {
				cfg.Handlers[0] = count
			}
			srv, err := specserver.New(def, specserver.Selection{}, cfg)
			if err != nil {
				t.Fatal(err)
			}
			held := specserver.NewSelfHeld(srv)
			if path == "host handler" {
				if err := held.Handle(0, count); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			if err := held.SetAttributes(context.Background(), specbase.Values{0: uint8(5)}); err != nil {
				t.Fatal(err)
			}
			if _, err := wireInvokeHeld(ctx, srv, &held, 0, peerReq{Level: 5}); err != nil || calls != 1 {
				t.Fatalf("level 5 under Limit 5: %v, %d calls; want admitted", err, calls)
			}
			if _, err := wireInvokeHeld(ctx, srv, &held, 0, peerReq{Level: 6}); statusOf(err) != contract.StatusInvalidCommand || calls != 1 {
				t.Fatalf("level 6 over Limit 5: %v, %d calls; want INVALID_COMMAND before the handler", err, calls)
			}
			if err := held.SetAttributes(context.Background(), specbase.Values{0: uint8(6)}); err != nil {
				t.Fatal(err)
			}
			if _, err := wireInvokeHeld(ctx, srv, &held, 0, peerReq{Level: 6}); err != nil || calls != 2 {
				t.Fatalf("level 6 under Limit 6: %v, %d calls; want admitted", err, calls)
			}
		})
	}
}
