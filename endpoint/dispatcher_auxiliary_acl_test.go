// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
)

type fakeAuxACL struct {
	entries []contract.ACLEntry
	err     error
	asked   []uint8
}

func (f *fakeAuxACL) AuxiliaryACL(_ context.Context, fabric datatype.FabricIndex) ([]contract.ACLEntry, error) {
	f.asked = append(f.asked, uint8(fabric))
	return f.entries, f.err
}

// TestCheckACLWithTheAuxiliaryFeature pins matter.js AccessControlServer
// #applyFabricAcl (the effective ACL is the stored entries plus the
// auxiliary ones) and FabricAccessControl's Auxiliary rule (a Group entry
// without targets does not reach endpoint 0): an auxiliary Groupcast grant
// lets a group Operate its listener endpoints and nothing beyond them, never
// a unicast subject, and an unreadable auxiliary source denies.
func TestCheckACLWithTheAuxiliaryFeature(t *testing.T) {
	t.Parallel()
	ep3, ep4 := datatype.EndpointNumber(3), datatype.EndpointNumber(4)
	aux := []contract.ACLEntry{{
		FabricIndex: 1, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup,
		Subjects: []uint64{0x0101}, Targets: []contract.ACLTarget{{Endpoint: &ep3}},
	}}
	group := func(id uint16) context.Context {
		return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Group: contract.GroupSubject{GroupID: datatype.GroupID(id), HasValidMapping: true, Endpoints: []datatype.EndpointNumber{0, 3, 4}}})
	}
	check := func(stored []contract.ACLEntry, src AuxiliaryACLLister, ctx context.Context, endpoint datatype.EndpointNumber, priv datatype.Privilege) contract.Status {
		d := &TopologyDispatcher{topology: &Topology{Version: versiontest.Profile()}}
		d.SetACLLister(fakeACLLister{entries: stored})
		d.SetAuxiliaryACL(src)
		return d.CheckACL(ctx, requestSubject(ctx, 1, 0x1B669), endpoint, 0x0006, priv)
	}

	src := &fakeAuxACL{entries: aux}
	if got := check(nil, src, group(0x0101), 3, privOperate); got != contract.StatusSuccess {
		t.Errorf("auxiliary grant on its listener endpoint: %v", got)
	}
	if len(src.asked) != 1 || src.asked[0] != 1 {
		t.Errorf("auxiliary source asked for fabrics %v, want [1]", src.asked)
	}
	for name, tc := range map[string]struct {
		ctx      context.Context
		endpoint datatype.EndpointNumber
		priv     datatype.Privilege
	}{
		"another endpoint":       {group(0x0101), ep4, privOperate},
		"another group":          {group(0x0202), ep3, privOperate},
		"beyond Operate":         {group(0x0101), ep3, privManage},
		"a unicast CASE subject": {context.Background(), ep3, privOperate},
	} {
		if got := check(nil, &fakeAuxACL{entries: aux}, tc.ctx, tc.endpoint, tc.priv); got != contract.StatusUnsupportedAccess {
			t.Errorf("%s: %v, want a denial", name, got)
		}
	}
	if got := check(nil, &fakeAuxACL{entries: aux, err: errors.New("down")}, group(0x0101), 3, privOperate); got != contract.StatusUnsupportedAccess {
		t.Errorf("unreadable auxiliary source: %v, want a denial", got)
	}

	wildcard := []contract.ACLEntry{{FabricIndex: 1, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup}}
	if got := check(wildcard, nil, group(0x0101), 0, privOperate); got != contract.StatusSuccess {
		t.Errorf("without the Auxiliary feature a wildcard Group entry reaches endpoint 0: got %v", got)
	}
	if got := check(wildcard, &fakeAuxACL{}, group(0x0101), 0, privOperate); got != contract.StatusUnsupportedAccess {
		t.Errorf("with the Auxiliary feature a wildcard Group entry reached endpoint 0: %v", got)
	}
	if got := check(wildcard, &fakeAuxACL{}, group(0x0101), 4, privOperate); got != contract.StatusSuccess {
		t.Errorf("with the Auxiliary feature a wildcard Group entry still reaches a bridged endpoint: got %v", got)
	}
	ep0 := datatype.EndpointNumber(0)
	explicit := []contract.ACLEntry{{FabricIndex: 1, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup, Targets: []contract.ACLTarget{{Endpoint: &ep0}}}}
	if got := check(explicit, &fakeAuxACL{}, group(0x0101), 0, privOperate); got != contract.StatusSuccess {
		t.Errorf("an explicit endpoint-0 target is not the wildcard the rule removes: %v", got)
	}
	(*TopologyDispatcher)(nil).SetAuxiliaryACL(nil) // nil-safe
}

// TestCheckACLAuxiliaryFollowsTheAdvertisedFeature: the endpoint 0 rule of
// the Auxiliary feature follows the root AccessControl's FeatureMap, as
// matter.js AccessControlServer.#applyFabricAcl derives
// auxiliaryFeatureEnabled from the cluster's own feature. A host that
// advertises AUX (mounting Groupcast turns it on) but never attaches the
// auxiliary lister fails closed: a target-less Group entry does not reach
// endpoint 0.
func TestCheckACLAuxiliaryFollowsTheAdvertisedFeature(t *testing.T) {
	t.Parallel()
	wildcard := []contract.ACLEntry{{FabricIndex: 1, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup}}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Group: contract.GroupSubject{GroupID: 0x0101, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{0}}})
	for _, tc := range []struct {
		featureMap any
		want       contract.Status
	}{
		{uint32(0x1), contract.StatusSuccess},                 // EXTS only: no Auxiliary rule
		{uint32(0x1 | 0x4), contract.StatusUnsupportedAccess}, // AUX advertised, no lister attached
		// A host's own server may answer its FeatureMap in another type.
		{uint8(0x4), contract.StatusUnsupportedAccess},
		{hostFeature(0x4), contract.StatusUnsupportedAccess},
	} {
		root := rootEndpointWith(&fakeServerFull{id: 0x001F, readVal: tc.featureMap, readOK: true})
		d := &TopologyDispatcher{topology: &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{root}}}
		d.SetACLLister(fakeACLLister{entries: wildcard})
		if got := d.CheckACL(ctx, requestSubject(ctx, 1, 0x1B669), 0, 0x0006, privOperate); got != tc.want {
			t.Errorf("FeatureMap %T(0x%X): a wildcard Group entry at endpoint 0 got %v, want %v", tc.featureMap, tc.featureMap, got, tc.want)
		}
	}
}

// hostFeature is a named FeatureMap type, as the generated Feature types are.
type hostFeature uint32

// requestSubject is the subject ctx carries with the fabric and node id of
// the request: a unicast CASE one when ctx carries none.
func requestSubject(ctx context.Context, fabric datatype.FabricIndex, node datatype.NodeID) contract.Subject {
	s := contract.SubjectOf(ctx)
	if s.AuthMode == datatype.AuthModeNone {
		s.AuthMode = datatype.AuthModeCASE
	}
	s.Fabric, s.NodeID = fabric, node
	return s
}
