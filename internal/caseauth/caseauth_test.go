// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package caseauth_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/internal/caseauth"
)

// TestIsCASE (R2-P6-sec-1111): a group message has a fabric and is not
// PASE, and is not CASE either; neither is a request without a node
// subject or without a fabric.
func TestIsCASE(t *testing.T) {
	base := contract.WithSubject(context.Background(), contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 3, FabricFiltered: true})
	for name, tc := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"CASE": {contract.WithSubject(base, func() contract.Subject { s := contract.SubjectOf(base); s.NodeID = 0x77; s.CATs = nil; return s }()), true},
		"PASE": {contract.WithSubject(base, func() contract.Subject {
			s := contract.SubjectOf(base)
			s.AuthMode = contract.AuthModePASE
			s.NodeID = 0x77
			s.CATs = nil
			return s
		}()), false},
		"group": {contract.WithSubject(base, func() contract.Subject {
			s := contract.SubjectOf(base)
			s.AuthMode = contract.AuthModeGroup
			s.Group = contract.GroupSubject{GroupID: 1}
			return s
		}()), false},
		"no subject": {base, false},
		"no fabric":  {contract.WithSubject(context.Background(), contract.Subject{AuthMode: contract.AuthModeCASE, NodeID: 0x77}), false},
	} {
		if got := caseauth.IsCASE(tc.ctx); got != tc.want {
			t.Errorf("%s: IsCASE %v", name, got)
		}
	}
}
