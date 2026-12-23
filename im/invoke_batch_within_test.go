// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestValidateInvokeBatchWithin: the batch limit is the node's own
// MaxPathsPerInvoke, 0 being DefaultMaxPathsPerInvoke (matter.js
// InteractionServer.ts:198, :1022).
func TestValidateInvokeBatchWithin(t *testing.T) {
	t.Parallel()
	batch := InvokeRequest{Invokes: []CommandInvocation{
		{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 6, Command: 0}, CommandRef: 1, HasCommandRef: true},
		{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 6, Command: 1}, CommandRef: 2, HasCommandRef: true},
	}}
	for _, tc := range []struct {
		maxPaths int
		want     contract.Status
	}{
		{1, contract.StatusInvalidAction},
		{2, contract.StatusSuccess},
		{0, contract.StatusSuccess},
	} {
		if got := ValidateInvokeBatch(batch, tc.maxPaths); got != tc.want {
			t.Errorf("two paths within %d: %v, want %v", tc.maxPaths, got, tc.want)
		}
	}
	if got := ValidateInvokeBatch(batch, DefaultMaxPathsPerInvoke); got != contract.StatusSuccess {
		t.Errorf("ValidateInvokeBatch: %v, want Success", got)
	}
}
