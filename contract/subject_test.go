// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
	if s.AuthMode != datatype.AuthModeNone || s.IsPeer() || s.IsInternal() || s.IsPASE() || s.Fabric != 0 {
		t.Fatalf("SubjectOf(no stamp) = %+v, want the zero subject", s)
	}
}

// TestWithSubjectRoundTripCopies holds that the stamp hands the server the
// subject it was given, its slices copied.
func TestWithSubjectRoundTripCopies(t *testing.T) {
	cats := []uint32{0x00010001}
	eps := []datatype.EndpointNumber{1}
	in := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x77, CATs: cats, Group: contract.GroupSubject{Endpoints: eps}, FabricFiltered: true}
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
		mode                     datatype.AuthMode
		peer, internal, pase, gr bool
	}{
		{datatype.AuthModeNone, false, false, false, false},
		{datatype.AuthModeInternal, false, true, false, false},
		{datatype.AuthModePASE, true, false, true, false},
		{datatype.AuthModeCASE, true, false, false, false},
		{datatype.AuthModeGroup, true, false, false, true},
	} {
		s := contract.Subject{AuthMode: tc.mode}
		if s.IsPeer() != tc.peer || s.IsInternal() != tc.internal || s.IsPASE() != tc.pase || s.IsGroup() != tc.gr {
			t.Errorf("%v: peer/internal/pase/group = %v/%v/%v/%v", tc.mode, s.IsPeer(), s.IsInternal(), s.IsPASE(), s.IsGroup())
		}
		if tc.mode.String() == "unknown" {
			t.Errorf("%d has no name", tc.mode)
		}
	}
	if contract.InternalSubject().AuthMode != datatype.AuthModeInternal {
		t.Fatal("InternalSubject is not internal")
	}
	if datatype.AuthMode(200).String() != "unknown" {
		t.Fatal("an undefined auth mode has a name")
	}
}

// TestFabricViewFailsClosedWithoutSubject: the node itself reads whole, a
// peer as its flag says, and any other subject — the zero value with its
// FabricFiltered field set or not — filtered to no fabric.
func TestFabricViewFailsClosedWithoutSubject(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		s        contract.Subject
		fabric   datatype.FabricIndex
		filtered bool
		request  bool
	}{
		{"internal", contract.InternalSubject(), 0, false, false},
		{"case unfiltered", contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}, 2, false, true},
		{"case filtered", contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}, 2, true, true},
		{"pase without fabric", contract.Subject{AuthMode: datatype.AuthModePASE}, 0, false, true},
		{"group", contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 3, FabricFiltered: true}, 3, true, true},
		{"zero", contract.Subject{}, 0, true, true},
		{"none with a fabric, unfiltered", contract.Subject{Fabric: 4}, 0, true, true},
	}
	for _, c := range cases {
		fabric, filtered, request := c.s.FabricView()
		if fabric != c.fabric || filtered != c.filtered || request != c.request {
			t.Errorf("%s: FabricView = (%d, %v, %v), want (%d, %v, %v)", c.name, fabric, filtered, request, c.fabric, c.filtered, c.request)
		}
	}
}
