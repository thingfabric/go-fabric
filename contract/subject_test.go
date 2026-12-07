// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestSubjectOfWithoutStampIsNoSubject holds the fail-closed default: a
// context without a subject yields the zero value, which is no subject —
// not the node itself, not a peer, no fabric.
func TestSubjectOfWithoutStampIsNoSubject(t *testing.T) {
	s := contract.SubjectOf(context.Background())
	if s.AuthMode != contract.AuthModeNone || s.IsPeer() || s.IsInternal() || s.IsPASE() || s.Fabric != 0 {
		t.Fatalf("SubjectOf(no stamp) = %+v, want the zero subject", s)
	}
}

// TestWithSubjectRoundTripCopies holds that the stamp hands the server the
// subject it was given, its slices copied.
func TestWithSubjectRoundTripCopies(t *testing.T) {
	cats := []uint32{0x00010001}
	eps := []datatype.EndpointNumber{1}
	in := contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 2, NodeID: 0x77, CATs: cats, Group: contract.GroupSubject{Endpoints: eps}, FabricFiltered: true}
	ctx := contract.WithSubject(context.Background(), in)
	cats[0], eps[0] = 0, 9
	got := contract.SubjectOf(ctx)
	if got.Fabric != 2 || got.NodeID != 0x77 || !got.FabricFiltered || got.CATs[0] != 0x00010001 || got.Group.Endpoints[0] != 1 {
		t.Fatalf("SubjectOf = %+v, want the stamped subject with its slices copied", got)
	}
}

// TestSubjectAuthModePredicates pins which auth modes are peers.
func TestSubjectAuthModePredicates(t *testing.T) {
	for _, tc := range []struct {
		mode                     contract.AuthMode
		peer, internal, pase, gr bool
	}{
		{contract.AuthModeNone, false, false, false, false},
		{contract.AuthModeInternal, false, true, false, false},
		{contract.AuthModePASE, true, false, true, false},
		{contract.AuthModeCASE, true, false, false, false},
		{contract.AuthModeGroup, true, false, false, true},
	} {
		s := contract.Subject{AuthMode: tc.mode}
		if s.IsPeer() != tc.peer || s.IsInternal() != tc.internal || s.IsPASE() != tc.pase || s.IsGroup() != tc.gr {
			t.Errorf("%v: peer/internal/pase/group = %v/%v/%v/%v", tc.mode, s.IsPeer(), s.IsInternal(), s.IsPASE(), s.IsGroup())
		}
		if tc.mode.String() == "unknown" {
			t.Errorf("%d has no name", tc.mode)
		}
	}
	if contract.InternalSubject().AuthMode != contract.AuthModeInternal {
		t.Fatal("InternalSubject is not internal")
	}
	if contract.AuthMode(200).String() != "unknown" {
		t.Fatal("an undefined auth mode has a name")
	}
}
