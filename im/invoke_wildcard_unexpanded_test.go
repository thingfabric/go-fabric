// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestWildcardInvokeNeverReachesANonExpandingDispatcher: a dispatcher
// that expands no wildcard endpoint ([AuthorizingInvoker]) never gets a
// wildcard-endpoint command — not on endpoint 0, not on any — and nothing
// answers it, fail-closed as matter.js's CommandInvokeResponse.ts:344-347.
// A nil path is skipped alike, and a batch carrying one is InvalidAction.
func TestWildcardInvokeNeverReachesANonExpandingDispatcher(t *testing.T) {
	t.Parallel()
	d := &invokeCountingDispatcher{}
	if _, ok := any(d).(AuthorizingInvoker); ok {
		t.Fatal("the test dispatcher expands wildcards; it must not")
	}
	for name, path := range map[string]CommandPath{
		"wildcard": WildcardCommandPath{Cluster: 0x0006, Command: 0x01},
		"nil":      nil,
	} {
		resp := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), InvokeRequest{Invokes: []CommandInvocation{{Path: path}}})
		if d.invokes != 0 || len(resp.Responses) != 0 {
			t.Errorf("%s: %d invokes, responses %+v; want none", name, d.invokes, resp.Responses)
		}
	}
	if got := ValidateInvokeBatch(InvokeRequest{Invokes: []CommandInvocation{{}}}, 0); got != contract.StatusInvalidAction {
		t.Errorf("ValidateInvokeBatch of a nil path = %v, want InvalidAction", got)
	}
}
