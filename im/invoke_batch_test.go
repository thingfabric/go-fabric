// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
)

// concretePath is a fully-qualified command path helper for the batch tests.
func concretePath(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, command datatype.CommandID) ConcreteCommandPath {
	return ConcreteCommandPath{
		Endpoint: endpoint,
		Cluster:  cluster,
		Command:  command,
	}
}

// TestValidateInvokeBatch mirrors the batch-invoke guards in matter.js
// packages/protocol/src/action/server/CommandInvokeResponse.ts:68-99, :196-212 at effbe2151
// (process/#processConcrete): a wildcard-endpoint path in a batch, a concrete
// path missing its CommandRef in a batch, a duplicate CommandRef, and a
// duplicate concrete path all abort the whole invoke with InvalidAction, while
// a single command (wildcard or concrete) and a well-formed distinct-path batch
// pass.
func TestValidateInvokeBatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		req  InvokeRequest
		want contract.Status
	}{
		{
			name: "single_concrete_no_ref_ok",
			req: InvokeRequest{Invokes: []CommandInvocation{
				{Path: concretePath(1, 0x0006, 0x01)},
			}},
			want: contract.StatusSuccess,
		},
		{
			name: "single_wildcard_endpoint_ok",
			req: InvokeRequest{Invokes: []CommandInvocation{
				{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x01}},
			}},
			want: contract.StatusSuccess,
		},
		{
			name: "batch_distinct_paths_with_refs_ok",
			req: InvokeRequest{Invokes: []CommandInvocation{
				{Path: concretePath(1, 0x0006, 0x01), CommandRef: 1, HasCommandRef: true},
				{Path: concretePath(2, 0x0006, 0x00), CommandRef: 2, HasCommandRef: true},
			}},
			want: contract.StatusSuccess,
		},
		{
			name: "batch_missing_commandref_invalid",
			req: InvokeRequest{Invokes: []CommandInvocation{
				{Path: concretePath(1, 0x0006, 0x01), CommandRef: 1, HasCommandRef: true},
				{Path: concretePath(2, 0x0006, 0x00)}, // no CommandRef
			}},
			want: contract.StatusInvalidAction,
		},
		{
			name: "batch_duplicate_commandref_invalid",
			req: InvokeRequest{Invokes: []CommandInvocation{
				{Path: concretePath(1, 0x0006, 0x01), CommandRef: 7, HasCommandRef: true},
				{Path: concretePath(2, 0x0006, 0x00), CommandRef: 7, HasCommandRef: true},
			}},
			want: contract.StatusInvalidAction,
		},
		{
			name: "batch_duplicate_concrete_path_invalid",
			req: InvokeRequest{Invokes: []CommandInvocation{
				{Path: concretePath(1, 0x0006, 0x01), CommandRef: 1, HasCommandRef: true},
				{Path: concretePath(1, 0x0006, 0x01), CommandRef: 2, HasCommandRef: true},
			}},
			want: contract.StatusInvalidAction,
		},
		{
			name: "batch_wildcard_endpoint_invalid",
			req: InvokeRequest{Invokes: []CommandInvocation{
				{Path: concretePath(1, 0x0006, 0x01), CommandRef: 1, HasCommandRef: true},
				{Path: WildcardCommandPath{Cluster: 0x0006, Command: 0x00}, CommandRef: 2, HasCommandRef: true},
			}},
			want: contract.StatusInvalidAction,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ValidateInvokeBatch(tc.req, DefaultMaxPathsPerInvoke); got != tc.want {
				t.Fatalf("ValidateInvokeBatch = %v, want %v", got, tc.want)
			}
		})
	}
}

// batchOfN builds an InvokeRequest with n distinct, individually
// well-formed CommandInvocations — each on its own endpoint with a
// distinct CommandRef — so a rejection can only be attributed to the
// path-count check, not to any of ValidateInvokeBatch's other guards.
func batchOfN(n int) InvokeRequest {
	invokes := make([]CommandInvocation, n)
	for i := range invokes {
		//nolint:gosec // test fixture, n bounded by callers below.
		invokes[i] = CommandInvocation{
			Path:          concretePath(datatype.EndpointNumber(i+1), 0x0006, 0x01),
			CommandRef:    uint16(i + 1),
			HasCommandRef: true,
		}
	}
	return InvokeRequest{Invokes: invokes}
}

// TestValidateInvokeBatch_MaxPathsPerInvoke pins the batch-size ceiling
// mirroring matter.js InteractionServer.ts:1022-1027 at effbe2151
// (`if (invokeRequests.length > this.#maxPathsPerInvoke) throw new
// StatusResponseError(..., Status.InvalidAction)`), evaluated before any
// command in the batch is dispatched. A batch at exactly the ceiling
// passes; one past it is rejected regardless of every individual
// command being otherwise well-formed.
func TestValidateInvokeBatch_MaxPathsPerInvoke(t *testing.T) {
	t.Parallel()
	if got := ValidateInvokeBatch(batchOfN(DefaultMaxPathsPerInvoke), DefaultMaxPathsPerInvoke); got != contract.StatusSuccess {
		t.Errorf("batch of %d (at ceiling): got %v, want StatusSuccess", DefaultMaxPathsPerInvoke, got)
	}
	if got := ValidateInvokeBatch(batchOfN(DefaultMaxPathsPerInvoke+1), DefaultMaxPathsPerInvoke); got != contract.StatusInvalidAction {
		t.Errorf("batch of %d (over ceiling): got %v, want StatusInvalidAction", DefaultMaxPathsPerInvoke+1, got)
	}
}

// TestHandleInvokeRequest_ResponseSuppressResponseAlwaysFalse pins that the
// InvokeResponseMessage the bridge marshals never carries SuppressResponse=true
// even when the request set it: matter.js always emits the deprecated field as
// false (InteractionServer.ts:1124 at effbe2151 `emptyInvokeResponse.suppressResponse:
// false`) and lets the send/no-send decision live at the dispatch layer.
func TestHandleInvokeRequest_ResponseSuppressResponseAlwaysFalse(t *testing.T) {
	t.Parallel()
	d := &fakeDispatcher{invokeStat: contract.StatusSuccess}
	req := InvokeRequest{
		SuppressResponse: true,
		Invokes:          []CommandInvocation{{Path: concretePath(1, 0x0006, 0x01)}},
	}
	ir := HandleInvokeRequest(context.Background(), d, contract.InternalSubject(), req)
	if ir.SuppressResponse {
		t.Error("HandleInvokeRequest must not echo req.SuppressResponse into the response message")
	}
}
