// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// failNext fails the reads of the entries failures counts.
type failNext struct {
	auxSource
	failures atomic.Int32
}

func (s *failNext) AuxiliaryACL(ctx context.Context, fabric datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if s.failures.Add(-1) >= 0 {
		return nil, errors.New("source down")
	}
	return s.auxSource.AuxiliaryACL(ctx, fabric)
}

// TestAuxiliaryACLViewIsTheReaders: who reads the AuxiliaryAcl sees every
// fabric's entries only as the node itself or in an unfiltered request; a
// filtered one sees its fabric's, and a request that lost its subject, or has
// no fabric, none. A read the source fails answers no reader but the node
// from the whole list.
func TestAuxiliaryACLViewIsTheReaders(t *testing.T) {
	t.Parallel()
	entry := func(fabric datatype.FabricIndex) contract.ACLEntry {
		return contract.ACLEntry{FabricIndex: fabric, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup, Subjects: []uint64{uint64(fabric)}}
	}
	src := &failNext{auxSource: auxSource{entries: []contract.ACLEntry{entry(1), entry(2)}, fabrics: []datatype.FabricIndex{1, 2}}}
	acl, _ := newAuxACL(t, src)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want []datatype.FabricIndex
		// node: the node itself, which a failed read answers from a second one.
		node bool
	}{
		{"no subject", context.Background(), nil, false},
		{"the zero subject", contract.WithSubject(context.Background(), contract.Subject{}), nil, false},
		{"no auth mode, unfiltered", contract.WithSubject(context.Background(), contract.Subject{Fabric: 2}), nil, false},
		{"PASE without a fabric", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, FabricFiltered: true}), nil, false},
		{"fabric 1, filtered", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), []datatype.FabricIndex{1}, false},
		{"fabric 3, filtered", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, FabricFiltered: true}), nil, false},
		{"fabric 1, unfiltered", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), []datatype.FabricIndex{1, 2}, false},
		{"the node itself", contract.WithSubject(context.Background(), contract.InternalSubject()), []datatype.FabricIndex{1, 2}, true},
	} {
		read := func() ([]datatype.FabricIndex, bool) {
			v, ok := acl.MatterRead(tc.ctx, acldef.AttrAuxiliaryAcl)
			if !ok {
				return nil, false
			}
			var got []datatype.FabricIndex
			for _, e := range v.([]acldef.AccessControlEntryStruct) {
				got = append(got, e.FabricIndex)
			}
			return got, true
		}
		if got, ok := read(); !ok || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, %t; want %v", tc.name, got, ok, tc.want)
		}
		src.failures.Store(1)
		got, ok := read()
		src.failures.Store(0)
		switch {
		case tc.node:
			if !ok || !slices.Equal(got, tc.want) {
				t.Errorf("%s, the first read failed: %v, %t; want %v", tc.name, got, ok, tc.want)
			}
		case len(got) > len(tc.want) || ok && !slices.Equal(got, tc.want):
			t.Errorf("%s, the first read failed: %v, %t; want no answer from the whole list", tc.name, got, ok)
		}
	}
}

// TestAuxiliaryACLUnfilteredOverPASE: an unfiltered read of the AuxiliaryAcl
// by a commissioner without a fabric is served every fabric's entries by the
// server, and the dispatcher leaves the peer their FabricIndex alone: no
// privilege, subject or target of any fabric.
func TestAuxiliaryACLUnfilteredOverPASE(t *testing.T) {
	t.Parallel()
	src := &auxSource{fabrics: []datatype.FabricIndex{1, 2}}
	for _, fabric := range src.fabrics {
		src.entries = append(src.entries, contract.ACLEntry{
			FabricIndex: fabric, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup,
			Subjects: []uint64{0x0101}, Targets: []contract.ACLTarget{{Endpoint: ptrTo(datatype.EndpointNumber(3))}},
		})
	}
	acl, _ := newAuxACL(t, src)
	pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	wantWire(t, "unfiltered read over PASE", readWire(pase, t, acl, acldef.AttrAuxiliaryAcl), fabricIndexOnly(1), fabricIndexOnly(2))
	filtered := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, FabricFiltered: true})
	wantWire(t, "filtered read over PASE", readWire(filtered, t, acl, acldef.AttrAuxiliaryAcl))
}
