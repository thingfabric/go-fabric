// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package groups

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"

	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/datatype"
)

// TestGroupcastMembershipDerivation pins matter.js GroupcastServer
// #deriveMembership: a member is a group with Groupcast properties or a
// group table entry, never one known to GroupKeyMap alone; endpoints come
// from the table, KeySetId from GroupKeyMap (0xFFFF without a binding),
// the flags from the properties or the PerGroup-capable defaults.
func TestGroupcastMembershipDerivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := newTestManager(t)
	st.mapGroup(1, 0x0202, 0x10) // GroupKeyMap alone: no member
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Legacy group: table only.
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 3, new("Kitchen")); err != nil {
		t.Fatal(err)
	}
	// Groupcast group without a binding.
	if err := m.UpdateGroupProperties(ctx, 1, 0x0303, func(p *GroupProperties) {
		p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr
		p.HasAuxiliaryACL = true
	}); err != nil {
		t.Fatal(err)
	}
	got, err := m.GroupcastMemberships(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []GroupcastMembership{
		{FabricIndex: 1, GroupID: 0x0101, Endpoints: []datatype.EndpointNumber{3}, KeySetID: 0x10, McastAddrPolicy: groupcastdef.MulticastAddrPolicyPerGroup},
		{FabricIndex: 1, GroupID: 0x0303, Endpoints: []datatype.EndpointNumber{}, KeySetID: UnmappedKeySetID, McastAddrPolicy: groupcastdef.MulticastAddrPolicyIanaAddr, HasAuxiliaryACL: true},
	}
	if len(got) != len(want) {
		t.Fatalf("Membership = %+v, want %+v", got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.FabricIndex != w.FabricIndex || g.GroupID != w.GroupID || !slices.Equal(g.Endpoints, w.Endpoints) ||
			g.KeySetID != w.KeySetID || g.McastAddrPolicy != w.McastAddrPolicy || g.HasAuxiliaryACL != w.HasAuxiliaryACL {
			t.Errorf("Membership[%d] = %+v, want %+v", i, g, w)
		}
	}
}

// TestGroupPropertiesApplyOnlyGivenFields pins #upsertGroupProperties: a
// plain re-join must not reset HasAuxiliaryAcl ("does not overwrite
// hasAuxiliaryAcl on a plain re-join"), and the properties persist.
func TestGroupPropertiesApplyOnlyGivenFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := newTestManager(t)
	if err := m.UpdateGroupProperties(ctx, 1, 0x0102, func(p *GroupProperties) {
		p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr
		p.HasAuxiliaryACL = true
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0102, func(p *GroupProperties) { p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr }); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0104, func(*GroupProperties) {}); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.GroupcastMemberships(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("after a restart: %+v, %v", got, err)
	}
	if !got[0].HasAuxiliaryACL || got[0].McastAddrPolicy != groupcastdef.MulticastAddrPolicyIanaAddr {
		t.Errorf("0x0102 = %+v, want IanaAddr with its auxiliary ACL kept", got[0])
	}
	if got[1].HasAuxiliaryACL || got[1].McastAddrPolicy != defaultMcastAddrPolicy {
		t.Errorf("0x0104 = %+v, want the defaults", got[1])
	}
}

// TestGroupcastPolicyMovesTheMulticastMembership pins Groups.multicastAddress
// and ServerGroupNetworking's rebind: an IanaAddr group is received on
// FF05::FA, a PerGroup or legacy group on its own address, and a policy
// change of a group with endpoints re-triggers the join reconciliation.
func TestGroupcastPolicyMovesTheMulticastMembership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _ := newTestManager(t)
	var rebinds int
	m.OnMembershipChanged(func() { rebinds++ })
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 3, new("")); err != nil {
		t.Fatal(err)
	}
	if err := m.AddEndpointForGroup(ctx, 1, 0x0102, 3, new("")); err != nil {
		t.Fatal(err)
	}
	rebinds = 0
	// The first properties of a group on the default policy leave its
	// address as it is.
	if err := m.AddEndpointForGroup(ctx, 1, 0x0103, 3, new("")); err != nil {
		t.Fatal(err)
	}
	rebinds = 0
	if err := m.UpdateGroupProperties(ctx, 1, 0x0103, func(p *GroupProperties) { p.HasAuxiliaryACL = true }); err != nil || rebinds != 0 {
		t.Errorf("properties without a policy change re-triggered the join %d times (%v), want none", rebinds, err)
	}
	if _, err := m.RemoveEndpoint(ctx, 1, 3, 0, true); err != nil {
		t.Fatal(err)
	}
	for _, g := range []datatype.GroupID{0x0101, 0x0102} {
		if err := m.AddEndpointForGroup(ctx, 1, g, 3, new("")); err != nil {
			t.Fatal(err)
		}
	}
	rebinds = 0
	for _, gid := range []uint16{0x0101, 0x0102} {
		if err := m.UpdateGroupProperties(ctx, 1, datatype.GroupID(gid), func(p *GroupProperties) { p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr }); err != nil {
			t.Fatal(err)
		}
	}
	if rebinds != 2 {
		t.Errorf("policy changes of two member groups re-triggered the join %d times, want 2", rebinds)
	}
	ms, err := m.Memberships(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, mb := range ms {
		if !mb.Address.Equal(IANAGroupcastAddress) {
			t.Errorf("group %#x joins %s, want ff05::fa", mb.GroupID, mb.Address)
		}
	}
	// Unchanged properties are no change.
	rebinds = 0
	if err := m.UpdateGroupProperties(ctx, 1, 0x0101, func(p *GroupProperties) { p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr }); err != nil || rebinds != 0 {
		t.Errorf("an unchanged policy rebound (%d, %v)", rebinds, err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0102, func(p *GroupProperties) { p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyPerGroup }); err != nil {
		t.Fatal(err)
	}
	if addr, _ := m.MulticastAddressFor(ctx, 1, 0x0102); !addr.Equal(MulticastAddress(0x0FAB, 0x0102)) {
		t.Errorf("PerGroup address = %s", addr)
	}
	if err := m.RemoveGroupProperties(ctx, 1, 0x0101); err != nil {
		t.Fatal(err)
	}
	if addr, _ := m.MulticastAddressFor(ctx, 1, 0x0101); !addr.Equal(MulticastAddress(0x0FAB, 0x0101)) {
		t.Errorf("a group without properties is on %s, want its per-group address", addr)
	}
	if err := m.RemoveGroupProperties(ctx, 1, 0x0101); err != nil {
		t.Errorf("removing absent properties: %v", err)
	}
	if _, err := m.MulticastAddressFor(ctx, 9, 1); !errors.Is(err, ErrNoFabric) {
		t.Errorf("unknown fabric: %v", err)
	}
}

// TestGroupLeavingTheTableLosesItsProperties pins the kDeleteGroupIfEmpty
// prune of GroupcastServer #applyPendingAndDerive: a Groupcast group whose
// last endpoint leaves the group table (a Groups RemoveGroup, say) stops
// being a member.
func TestGroupLeavingTheTableLosesItsProperties(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _ := newTestManager(t)
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 3, new("")); err != nil {
		t.Fatal(err)
	}
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 4, new("")); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0101, func(p *GroupProperties) {
		p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr
		p.HasAuxiliaryACL = true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveEndpoint(ctx, 1, 3, 0x0101, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.GroupcastMemberships(ctx); len(got) != 1 || !got[0].HasAuxiliaryACL {
		t.Fatalf("one endpoint left, membership = %+v", got)
	}
	if _, err := m.RemoveEndpoint(ctx, 1, 4, 0, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.GroupcastMemberships(ctx); len(got) != 0 {
		t.Fatalf("the emptied group is still a member: %+v", got)
	}
}

// TestGroupRetainedSenderOnly pins the retainedSenderOnly mark of
// GroupcastServer (GroupcastServer.ts:702-713 at effbe2151): a removal that keeps the
// group sender-only leaves its properties, so it stays a Membership entry
// without endpoints, without an auxiliary ACL entry and without a
// multicast membership to receive on; a later plain removal of a re-added
// endpoint prunes it again.
func TestGroupRetainedSenderOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _ := newTestManager(t)
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 3, new("kitchen")); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0101, func(p *GroupProperties) {
		p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyPerGroup
		p.HasAuxiliaryACL = true
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := m.RemoveEndpointRetainingSender(ctx, 1, 3, 0x0101); err != nil || !ok {
		t.Fatalf("RemoveEndpointRetainingSender = %v, %v", ok, err)
	}
	got, _ := m.GroupcastMemberships(ctx)
	if len(got) != 1 || len(got[0].Endpoints) != 0 || got[0].McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup || !got[0].HasAuxiliaryACL {
		t.Fatalf("sender-only membership = %+v", got)
	}
	if acl, _ := m.AuxiliaryACL(ctx, 1); len(acl) != 0 {
		t.Errorf("auxiliary ACL of a sender-only group: %+v", acl)
	}
	if ms, _ := m.Memberships(ctx); len(ms) != 0 {
		t.Errorf("multicast memberships of a sender-only group: %+v", ms)
	}
	if table, _ := m.GroupTable(ctx, 1); len(table) != 0 {
		t.Errorf("group table: %+v", table)
	}
	// Re-added, then removed without the mark: deleted (kDeleteGroupIfEmpty).
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 4, new("")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveEndpoint(ctx, 1, 4, 0x0101, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.GroupcastMemberships(ctx); len(got) != 0 {
		t.Fatalf("after an external removal: %+v", got)
	}
}

// TestAuxiliaryACLEntries pins what matter.js's emitAuxAcl does
// (GroupcastServer.ts:92-121): one Operate Group entry per member with
// HasAuxiliaryAcl and listener endpoints, the group id its subject and its
// endpoints the targets.
func TestAuxiliaryACLEntries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := newTestManager(t)
	st.addFabric(2, 0x0FAC, testCompressed)
	for _, step := range []struct {
		fabric datatype.FabricIndex
		gid    uint16
		eps    []datatype.EndpointNumber
		aux    bool
	}{
		{1, 0x0101, []datatype.EndpointNumber{3, 4}, true},
		{1, 0x0102, []datatype.EndpointNumber{5}, false},
		{1, 0x0103, nil, true}, // no listener endpoint: no entry
		{2, 0x0101, []datatype.EndpointNumber{7}, true},
	} {
		for _, ep := range step.eps {
			if err := m.AddEndpointForGroup(ctx, step.fabric, datatype.GroupID(step.gid), ep, new("")); err != nil {
				t.Fatal(err)
			}
		}
		if err := m.UpdateGroupProperties(ctx, step.fabric, datatype.GroupID(step.gid), func(p *GroupProperties) { p.HasAuxiliaryACL = step.aux }); err != nil {
			t.Fatal(err)
		}
	}
	one, err := m.AuxiliaryACL(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 {
		t.Fatalf("fabric 1 auxiliary ACL = %+v, want one entry", one)
	}
	e := one[0]
	if e.FabricIndex != 1 || e.Privilege != datatype.PrivilegeOperate || e.AuthMode != datatype.AuthModeGroup ||
		!slices.Equal(e.Subjects, []uint64{0x0101}) || len(e.Targets) != 2 ||
		*e.Targets[0].Endpoint != 3 || *e.Targets[1].Endpoint != 4 || e.Targets[0].Cluster != nil || e.Targets[0].DeviceType != nil {
		t.Errorf("entry = %+v", e)
	}
	all, err := m.AuxiliaryACL(ctx, 0)
	if err != nil || len(all) != 2 || all[1].FabricIndex != 2 {
		t.Errorf("all fabrics = %+v, %v", all, err)
	}
}

// TestGroupcastChangeSignal: every source of Membership signals a change
// with the context of the request behind it, and a removed fabric's
// properties are forgotten with it.
func TestGroupcastChangeSignal(t *testing.T) {
	t.Parallel()
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "request")
	m, st := newTestManager(t)
	var (
		mu   sync.Mutex
		seen []string
	)
	m.OnGroupcastChanged(nil)
	m.OnGroupcastChanged(func(c context.Context, fabric datatype.FabricIndex) {
		mu.Lock()
		defer mu.Unlock()
		v, _ := c.Value(key{}).(string)
		seen = append(seen, v)
		if fabric != 1 {
			t.Errorf("signal for fabric %d", fabric)
		}
	})
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 3, new("")); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0101, func(p *GroupProperties) { p.HasAuxiliaryACL = true }); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveEndpoint(ctx, 1, 3, 0x0101, false); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0101, func(p *GroupProperties) { p.HasAuxiliaryACL = true }); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveGroupProperties(ctx, 1, 0x0101); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, 1, 0x0102, func(*GroupProperties) {}); err != nil {
		t.Fatal(err)
	}
	m.ForgetFabric(1)
	mu.Lock()
	got := slices.Clone(seen)
	mu.Unlock()
	if want := []string{"request", "request", "request", "request", "request", "request", "request", ""}; !slices.Equal(got, want) {
		t.Errorf("signals = %q, want %q", got, want)
	}
	if len(st.gcast[1]) != 1 {
		t.Fatalf("store rows = %+v (the store's cascade, not the manager, drops them)", st.gcast[1])
	}
}

// TestGroupcastStoreFailures surfaces persistence failures.
func TestGroupcastStoreFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := newTestManager(t)
	if err := m.UpdateGroupProperties(ctx, 1, 0x0101, func(*GroupProperties) {}); err != nil {
		t.Fatal(err)
	}
	st.failPut = errors.New("disk full")
	if err := m.UpdateGroupProperties(ctx, 1, 0x0101, func(p *GroupProperties) { p.HasAuxiliaryACL = true }); err == nil {
		t.Error("UpdateGroupProperties swallowed a store failure")
	}
	if err := m.RemoveGroupProperties(ctx, 1, 0x0101); err == nil {
		t.Error("RemoveGroupProperties swallowed a store failure")
	}
	if err := m.UpdateGroupProperties(ctx, 9, 1, func(*GroupProperties) {}); !errors.Is(err, ErrNoFabric) {
		t.Errorf("unknown fabric: %v", err)
	}
	if err := m.RemoveGroupProperties(ctx, 9, 1); !errors.Is(err, ErrNoFabric) {
		t.Errorf("unknown fabric: %v", err)
	}
}

// TestGroupMessageListeners pins SessionManager.onGroupMessage: reports
// reach every listener until it unsubscribes, and cost nothing without one.
func TestGroupMessageListeners(t *testing.T) {
	t.Parallel()
	m, _ := newTestManager(t)
	m.ReportGroupMessage(GroupMessageEvent{Result: groupcastdef.GroupcastTestResultFailedAuth}) // no listener
	var a, b []GroupMessageEvent
	unA := m.OnGroupMessage(func(ev GroupMessageEvent) { a = append(a, ev) })
	unB := m.OnGroupMessage(func(ev GroupMessageEvent) { b = append(b, ev) })
	m.OnGroupMessage(nil)()
	m.ReportGroupMessage(GroupMessageEvent{Result: groupcastdef.GroupcastTestResultMessageReplay, FabricIndex: 1})
	unA()
	m.ReportGroupMessage(GroupMessageEvent{Result: groupcastdef.GroupcastTestResultSuccess})
	unB()
	m.ReportGroupMessage(GroupMessageEvent{Result: groupcastdef.GroupcastTestResultNoAvailableKey})
	if len(a) != 1 || a[0].Result != groupcastdef.GroupcastTestResultMessageReplay || len(b) != 2 || b[1].Result != groupcastdef.GroupcastTestResultSuccess {
		t.Errorf("a=%+v b=%+v", a, b)
	}
}

// TestGroupMessageListenersInOrder: the listeners hear of a message in the
// order they registered, one that panics ends neither the delivery nor the
// receive path, and none can change what the caller or a later report holds.
func TestGroupMessageListenersInOrder(t *testing.T) {
	t.Parallel()
	m, _ := newTestManager(t)
	var order []int
	for i := range 20 {
		m.OnGroupMessage(func(GroupMessageEvent) {
			order = append(order, i)
			if i == 3 {
				panic("a listener's own fault")
			}
		})
	}
	m.OnGroupMessage(func(ev GroupMessageEvent) { ev.CandidateFabrics[0], ev.SourceIP[0] = 9, 9 })
	sent := GroupMessageEvent{CandidateFabrics: []datatype.FabricIndex{1}, SourceIP: net.IP{1, 2, 3, 4}}
	m.ReportGroupMessage(sent)
	if len(order) != 20 || !slices.IsSorted(order) {
		t.Errorf("listeners ran in the order %v", order)
	}
	if sent.CandidateFabrics[0] != 1 || sent.SourceIP[0] != 1 {
		t.Errorf("a listener changed the caller's event: %+v", sent)
	}
}

// TestDecodeNeverTriesAnUnmappedKeySet: a key set without a group in
// GroupKeyMap is no candidate (GroupSession.decodeWithCandidateKeys,
// GroupSession.ts:372-375, :455-462 at effbe2151), though its key would open
// the message. So the error names no fabric, and a group only if the header is
// plain.
func TestDecodeNeverTriesAnUnmappedKeySet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st := newTestManager(t)
	op, sid := opKeyOf(t, 0xA1)
	st.mapGroup(1, 0x0101, 0x77) // key set 0x10 is now mapped to nothing
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatal(err)
	}
	_, err := m.Decode(ctx, sealGroup(t, op, datatype.GroupID(sid), 0x0101, 1, 5, true, imPayload([]byte("x"))))
	var rejected *DecodeError
	if !errors.As(err, &rejected) || !errors.Is(err, ErrNoKey) || err.Error() != ErrNoKey.Error() {
		t.Fatalf("Decode = %v, want a DecodeError without a candidate", err)
	}
	if len(rejected.CandidateFabrics) != 0 || rejected.HasGroupID || rejected.GroupFabricIndex != 0 {
		t.Errorf("DecodeError = %+v, want no candidate and no group", rejected)
	}
	// A key nobody holds: the plain header's group, without a fabric.
	other, otherSID := opKeyOf(t, 0x55)
	_, err = m.Decode(ctx, sealGroup(t, other, datatype.GroupID(otherSID), 0x0101, 1, 6, false, imPayload([]byte("x"))))
	if !errors.As(err, &rejected) || len(rejected.CandidateFabrics) != 0 || !rejected.HasGroupID ||
		rejected.GroupID != 0x0101 || rejected.GroupFabricIndex != 0 {
		t.Errorf("unknown key: %v (%+v)", err, rejected)
	}
}
