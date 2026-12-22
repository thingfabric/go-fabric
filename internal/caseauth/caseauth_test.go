// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package caseauth_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/internal/caseauth"
)

// TestIsCASE (R2-P6-sec-1111): a group message has a fabric and is not
// PASE, and is not CASE either; neither is a request without a node
// subject or without a fabric, the node itself, nor a context without a
// subject (B7: the zero subject is no one).
func TestIsCASE(t *testing.T) {
	with := func(s contract.Subject) context.Context { return contract.WithSubject(context.Background(), s) }
	for name, tc := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"CASE":            {with(contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, NodeID: 0x77, FabricFiltered: true}), true},
		"PASE":            {with(contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 3, NodeID: 0x77}), false},
		"group":           {with(contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 3, Group: contract.GroupSubject{GroupID: 1}}), false},
		"no node subject": {with(contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3}), false},
		"no fabric":       {with(contract.Subject{AuthMode: datatype.AuthModeCASE, NodeID: 0x77}), false},
		"fabric 255":      {with(contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 255, NodeID: 0x77}), false},
		"the node itself": {with(contract.InternalSubject()), false},
		"no auth mode":    {with(contract.Subject{Fabric: 3, NodeID: 0x77}), false},
		"no subject":      {context.Background(), false},
	} {
		if got := caseauth.IsCASE(tc.ctx); got != tc.want {
			t.Errorf("%s: IsCASE %v", name, got)
		}
	}
}
