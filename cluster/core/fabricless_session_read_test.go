// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"

	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// A session with no fabric yet — PASE before AddNOC, FabricIndex 0 — owns
// no entry of any fabric-scoped list. matter.js gives it nothing
// fabric-sensitive:
//
//   - a fabric-filtered read is filtered to `session.fabric`, which it does
//     not have, so every fabric-scoped list reads empty
//     (packages/node/src/behavior/state/managed/values/ListManager.ts
//     FabricFilteredListProxyHandler);
//   - an unfiltered read lists every fabric's entries, but a field with
//     the fabric-sensitive ("S") access reads as absent, because mayRead
//     refuses it to a session without `session.fabric`
//     (packages/protocol/src/action/server/AccessControl.ts
//     dataEnforcerFor, limits.fabricSensitive);
//   - OperationalCredentials CurrentFabricIndex is `session.fabric ??
//     FabricIndex.NO_FABRIC` (OperationalCredentialsServer.ts State
//     [Val.properties]).
//
// A read with no request behind it is a local actor, which matter.js lets
// see everything (AccessControl.ts hasLocalActor); the tests below hold
// the two apart.

// paseRequest is the context of a request on a PASE session that has no
// fabric yet.
func paseRequest(filtered bool) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, FabricFiltered: filtered})
}

// fabriclessFixture is two fabrics, each with an ACL entry, an Extension,
// a Groupcast membership with an auxiliary ACL (which also creates a
// GroupKeyMap entry and a group table entry) and a NOC.
type fabriclessFixture struct {
	*gcFixture
	oc *core.OperationalCredentials
}

func newFabriclessFixture(t *testing.T) *fabriclessFixture {
	t.Helper()
	f := &fabriclessFixture{gcFixture: newGCFixture(t, 2)}
	ctx := context.Background()
	for _, fabric := range []uint8{1, 2} {
		if err := f.fs.ReplaceACL(ctx, datatype.FabricIndex(fabric), []mstore.ACLEntry{{
			FabricIndex: datatype.FabricIndex(fabric), Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE,
			Subjects: []uint64{0x1000 + uint64(fabric)},
		}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.acl.MatterWrite(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(fabric), FabricFiltered: true}), 0x0001,
			[]acldef.AccessControlExtensionStruct{{Data: []byte{0x17, 0x18}}}); err != nil {
			t.Fatalf("Extension write for fabric %d: %v", fabric, err)
		}
		f.join(as(datatype.FabricIndex(fabric), 5), t, groupcastdef.JoinGroupRequest{
			GroupId: datatype.GroupID(fabric), Endpoints: []datatype.EndpointNumber{3}, KeySetId: uint16(fabric), Key: new(testKey), UseAuxiliaryAcl: boolp(true),
		})
		if err := f.fs.UpsertIdentity(ctx, mstore.IdentityRecord{
			FabricIndex: datatype.FabricIndex(fabric), NOC: []byte{0x15, fabric, 0x18}, ICAC: []byte{0x15, 0x18},
		}); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if f.oc, err = core.NewOperationalCredentials(core.OpcredsConfig{Store: f.fs, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5}); err != nil {
		t.Fatal(err)
	}
	// The legacy hooks a local write is scoped by. Neither a fabric-less
	// request nor a local read may fall back to them.
	return f
}

// fabricScopedReader is the read side under test.
type fabricScopedReader interface {
	MatterRead(context.Context, datatype.AttributeID) (any, bool)
}

// read reads one attribute of a fabric-scoped reader.
func read[T spec.Encodable](ctx context.Context, t *testing.T, r fabricScopedReader, attr datatype.AttributeID) []T {
	t.Helper()
	v, ok := r.MatterRead(ctx, attr)
	if !ok {
		t.Fatalf("attribute 0x%04X unreadable", attr)
	}
	switch list := v.(type) {
	case []T:
		return list
	case spec.List[T]:
		return list
	}
	t.Fatalf("attribute 0x%04X is %T", attr, v)
	return nil
}

func TestFabricFilteredReadOnFabriclessSessionIsEmpty(t *testing.T) {
	t.Parallel()
	f := newFabriclessFixture(t)
	ctx := paseRequest(true)

	cases := map[string]int{
		"AccessControl.Acl":              len(read[acldef.AccessControlEntryStruct](ctx, t, f.acl, 0x0000)),
		"AccessControl.Extension":        len(read[acldef.AccessControlExtensionStruct](ctx, t, f.acl, 0x0001)),
		"AccessControl.AuxiliaryAcl":     len(read[acldef.AccessControlEntryStruct](ctx, t, f.acl, 0x0007)),
		"OperationalCredentials.NOCs":    len(read[opcredsdef.NOCStruct](ctx, t, f.oc, 0x0000)),
		"OperationalCredentials.Fabrics": len(read[opcredsdef.FabricDescriptorStruct](ctx, t, f.oc, 0x0001)),
		"GroupKeyManagement.GroupKeyMap": len(read[gkmdef.GroupKeyMapStruct](ctx, t, f.gkm, 0x0000)),
		"GroupKeyManagement.GroupTable":  len(read[gkmdef.GroupInfoMapStruct](ctx, t, f.gkm, 0x0001)),
		"Groupcast.Membership":           len(read[groupcastdef.MembershipStruct](ctx, t, f.gc, 0x0000)),
	}
	for name, n := range cases {
		if n != 0 {
			t.Errorf("%s: fabric-less fabric-filtered read carries %d entries, want none", name, n)
		}
	}
}

func TestUnfilteredReadOnFabriclessSessionWithholdsFabricSensitiveFields(t *testing.T) {
	t.Parallel()
	f := newFabriclessFixture(t)
	ctx := paseRequest(false)

	// AccessControl Acl / Extension / AuxiliaryAcl: every fabric's
	// entries, each read as its FabricIndex alone — every other field of
	// their structs is fabric-sensitive. Groupcast Membership: every
	// fabric's, KeySetId (2, "S") withheld. The servers return the entries
	// whole; the dispatcher scopes them ([readWire]).
	for _, c := range []struct {
		name string
		srv  contract.ClusterServer
		attr datatype.AttributeID
		want []uint32
	}{
		{"Acl", f.acl, 0x0000, []uint32{0xFE}},
		{"Extension", f.acl, 0x0001, []uint32{0xFE}},
		{"AuxiliaryAcl", f.acl, 0x0007, []uint32{0xFE}},
		{"Membership", f.gc, 0x0000, []uint32{0, 1, 3, 4, 0xFE}},
	} {
		entries := wireEntries(t, readWire(ctx, t, c.srv, c.attr))
		fabrics := make([]datatype.FabricIndex, 0, len(entries))
		for _, e := range entries {
			fabrics = append(fabrics, e.fabric)
			if !slices.Equal(e.tags, c.want) {
				t.Errorf("%s entry of fabric %d goes to a fabric-less session with fields %v, want %v", c.name, e.fabric, e.tags, c.want)
			}
		}
		if !slices.Equal(fabrics, []datatype.FabricIndex{1, 2}) {
			t.Errorf("%s fabrics %v, want [1 2]", c.name, fabrics)
		}
	}

	// No fabric-sensitive field in these: every fabric's entries whole.
	nocs := read[opcredsdef.NOCStruct](ctx, t, f.oc, 0x0000)
	if got := fabricsOf(nocs, func(n opcredsdef.NOCStruct) datatype.FabricIndex { return n.FabricIndex }); !slices.Equal(got, []datatype.FabricIndex{1, 2}) || nocs[0].Noc == nil {
		t.Errorf("NOCs %+v, want both fabrics whole", nocs)
	}
	if fabrics := read[opcredsdef.FabricDescriptorStruct](ctx, t, f.oc, 0x0001); len(fabrics) != 2 {
		t.Errorf("Fabrics carries %d entries, want 2", len(fabrics))
	}
	gkm := read[gkmdef.GroupKeyMapStruct](ctx, t, f.gkm, 0x0000)
	if got := fabricsOf(gkm, func(m gkmdef.GroupKeyMapStruct) datatype.FabricIndex { return m.FabricIndex }); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
		t.Errorf("GroupKeyMap fabrics %v, want [1 2]", got)
	}
	table := read[gkmdef.GroupInfoMapStruct](ctx, t, f.gkm, 0x0001)
	if got := fabricsOf(table, func(m gkmdef.GroupInfoMapStruct) datatype.FabricIndex { return m.FabricIndex }); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
		t.Errorf("GroupTable fabrics %v, want [1 2]", got)
	}
}

func TestCurrentFabricIndexOnFabriclessSessionIsZero(t *testing.T) {
	t.Parallel()
	f := newFabriclessFixture(t)
	for _, filtered := range []bool{true, false} {
		if v, ok := f.oc.MatterRead(paseRequest(filtered), 0x0005); !ok || v != datatype.FabricIndex(0) {
			t.Errorf("fabric-less CurrentFabricIndex (filtered=%v) = %v, %v; want 0", filtered, v, ok)
		}
	}
	if v, ok := f.oc.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), 0x0005); !ok || v != datatype.FabricIndex(2) {
		t.Errorf("CASE CurrentFabricIndex = %v, %v; want the session's fabric 2", v, ok)
	}
}

// TestLocalReadSeesEveryFabricWhole pins the other half: a read with no
// request behind it — a host's MatterRead, or MatterReadFiltered with no
// fabric filter stamped, the facade's Node.ReadAttribute — is not a
// fabric-less session but a local actor, and sees every fabric's entries
// whole, whatever the SetCurrentFabric hooks hold (the fixture sets them
// to fabric 1). Mirrors matter.js
// packages/protocol/src/action/server/AccessControl.ts:250-253 and
// :342-345 at effbe2151 (mayRead grants a local actor every attribute and
// every fabric-sensitive field) and
// packages/node/src/behavior/state/managed/values/ListManager.ts:608-618
// (createProxy filters a fabric-scoped list for a remote actor only).
func TestLocalReadSeesEveryFabricWhole(t *testing.T) {
	t.Parallel()
	f := newFabriclessFixture(t)
	local := contract.WithSubject(context.Background(), contract.InternalSubject())
	direct := func(r interface {
		MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool)
	}, attr datatype.AttributeID,
	) any {
		v, ok := r.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
		if !ok {
			t.Fatalf("MatterRead(0x%04X) unreadable", attr)
		}
		return v
	}

	for name, acl := range map[string][]acldef.AccessControlEntryStruct{
		"MatterReadFiltered": read[acldef.AccessControlEntryStruct](local, t, f.acl, 0x0000),
		"MatterRead":         direct(f.acl, 0x0000).([]acldef.AccessControlEntryStruct),
	} {
		if got := fabricsOf(acl, func(e acldef.AccessControlEntryStruct) datatype.FabricIndex { return e.FabricIndex }); len(acl) != 2 || !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
			t.Errorf("local Acl read (%s) = %+v, want one entry of each fabric", name, acl)
		}
		for _, e := range acl {
			if e.Privilege != acldef.AccessControlEntryPrivilegeAdminister || len(e.Subjects.Value) != 1 || e.Subjects.Value[0] != 0x1000+uint64(e.FabricIndex) {
				t.Errorf("local Acl read (%s): the entry of fabric %d is not whole: %+v", name, e.FabricIndex, e)
			}
		}
	}
	for name, ext := range map[string][]acldef.AccessControlExtensionStruct{
		"MatterReadFiltered": read[acldef.AccessControlExtensionStruct](local, t, f.acl, 0x0001),
		"MatterRead":         direct(f.acl, 0x0001).([]acldef.AccessControlExtensionStruct),
	} {
		if got := fabricsOf(ext, func(e acldef.AccessControlExtensionStruct) datatype.FabricIndex { return e.FabricIndex }); len(ext) != 2 || !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
			t.Errorf("local Extension read (%s) = %+v, want one entry of each fabric", name, ext)
		}
		for _, e := range ext {
			if e.Data == nil {
				t.Errorf("local Extension read (%s): the entry of fabric %d is not whole: %+v", name, e.FabricIndex, e)
			}
		}
	}
	for name, gkm := range map[string][]gkmdef.GroupKeyMapStruct{
		"MatterReadFiltered": read[gkmdef.GroupKeyMapStruct](local, t, f.gkm, 0x0000),
		"MatterRead":         direct(f.gkm, 0x0000).([]gkmdef.GroupKeyMapStruct),
	} {
		if got := fabricsOf(gkm, func(m gkmdef.GroupKeyMapStruct) datatype.FabricIndex { return m.FabricIndex }); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
			t.Errorf("local GroupKeyMap read (%s) covers fabrics %v, want [1 2]", name, got)
		}
	}
	for name, table := range map[string][]gkmdef.GroupInfoMapStruct{
		"MatterReadFiltered": read[gkmdef.GroupInfoMapStruct](local, t, f.gkm, 0x0001),
		"MatterRead":         direct(f.gkm, 0x0001).([]gkmdef.GroupInfoMapStruct),
	} {
		if got := fabricsOf(table, func(m gkmdef.GroupInfoMapStruct) datatype.FabricIndex { return m.FabricIndex }); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
			t.Errorf("local GroupTable read (%s) covers fabrics %v, want [1 2]", name, got)
		}
	}
}

func fabricsOf[T any](list []T, fabric func(T) datatype.FabricIndex) []datatype.FabricIndex {
	out := make([]datatype.FabricIndex, 0, len(list))
	for _, e := range list {
		out = append(out, fabric(e))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
