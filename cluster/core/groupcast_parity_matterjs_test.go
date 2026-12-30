// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package core_test

// Behavioural parity for the Groupcast cluster and the AccessControl
// Auxiliary feature against matter.js HEAD
// packages/node/src/behaviors/groupcast/GroupcastServer.ts and
// packages/node/src/behaviors/access-control/AccessControlServer.ts, as
// matter.js's own packages/node/test/behaviors/groupcast/
// GroupcastServerTest.ts exercises them. Each case names what it pins.

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	matterparity "thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/secure/channel"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/message"
)

// gcEvent is one event a cluster emitted.
type gcEvent struct {
	cluster datatype.ClusterID
	event   datatype.EventID
	data    any
}

type gcRecordingEmitter struct {
	mu     sync.Mutex
	events []gcEvent
}

func (r *gcRecordingEmitter) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, clusterID datatype.ClusterID, event datatype.EventID, data any, _ contract.EventPriority) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, gcEvent{clusterID, event, data})
}

func (r *gcRecordingEmitter) take() []gcEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.events
	r.events = nil
	return out
}

type testingTimer struct {
	d       time.Duration
	fire    func()
	stopped bool
}

// gcFixture is a root with GroupKeyManagement, AccessControl, Groupcast and
// a Groups server on endpoint 3, over fabrics 1..n.
type gcFixture struct {
	fs      *fakeStore
	mgr     *groups.Manager
	gkm     *core.GroupKeyManagement
	acl     *core.AccessControl
	gc      *core.Groupcast
	ep3     *core.Groups
	emitter *gcRecordingEmitter
	timers  []*testingTimer
}

const gcAdminNode datatype.NodeID = 0x0000_0000_0000_0077

func newGCFixture(t *testing.T, fabrics int) *gcFixture {
	t.Helper()
	return newGCFixtureWith(t, fabrics, nil)
}

// newGCFixtureWith is newGCFixture with edit applied to the Groupcast
// configuration — matter.js's MockServerNode options for the
// GroupcastServer state.
func newGCFixtureWith(t *testing.T, fabrics int, edit func(*core.GroupcastConfig)) *gcFixture {
	t.Helper()
	return newGCFixtureLimited(t, fabrics, 0, edit)
}

// newGCFixtureLimited is newGCFixtureWith with GroupKeyManagement's
// MaxGroupsPerFabric, 0 for its default.
func newGCFixtureLimited(t *testing.T, fabrics int, maxGroups uint16, edit func(*core.GroupcastConfig)) *gcFixture {
	t.Helper()
	ctx := context.Background()
	f := &gcFixture{fs: newFakeStore(), emitter: &gcRecordingEmitter{}}
	for i := range fabrics {
		if _, err := f.fs.AddFabric(ctx, mstore.FabricRecord{FabricID: datatype.FabricID(0x0FA0 + i), CompressedID: [8]byte{byte(i), 2, 3, 4, 5, 6, 7, 8}}); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if f.mgr, err = groups.NewManager(f.fs, nil); err != nil {
		t.Fatal(err)
	}
	if f.gkm, err = core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: f.fs, Groups: f.mgr, MaxGroupsPerFabric: maxGroups}); err != nil {
		t.Fatal(err)
	}
	if f.acl, err = core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: f.fs}); err != nil {
		t.Fatal(err)
	}
	f.acl.SetMatterEventEmitter(f.emitter)
	cfg := core.GroupcastConfig{
		Version: versiontest.Profile(),
		Groups:  f.mgr, GroupKeyManagement: f.gkm, AccessControl: f.acl,
		TestingTimer: func(d time.Duration, fire func()) func() {
			tm := &testingTimer{d: d, fire: fire}
			f.timers = append(f.timers, tm)
			return func() { tm.stopped = true }
		},
	}
	if edit != nil {
		edit(&cfg)
	}
	if f.gc, err = core.NewGroupcast(cfg); err != nil {
		t.Fatal(err)
	}
	f.gc.SetMatterEventEmitter(f.emitter)
	if f.ep3, err = core.NewGroups(core.GroupsConfig{Version: versiontest.Profile(), Endpoint: 3, Manager: f.mgr}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.gc.Close)
	return f
}

// as is a CASE request of fabric holding privilege on the Groupcast server.
func as(fabric datatype.FabricIndex, privilege datatype.Privilege) context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: gcAdminNode, FabricFiltered: true})
	return im.WithAuthority(ctx, func(_ datatype.EndpointNumber, _ datatype.ClusterID, need datatype.Privilege) contract.Status {
		if need <= privilege {
			return contract.StatusSuccess
		}
		return contract.StatusUnsupportedAccess
	})
}

func statusOf(err error) contract.Status {
	if err == nil {
		return contract.StatusSuccess
	}
	var sce im.StatusCodeError
	if errors.As(err, &sce) {
		return sce.MatterStatusCode()
	}
	return contract.StatusFailure
}

func (f *gcFixture) invoke(ctx context.Context, cmd datatype.CommandID, fields any) (any, contract.Status) {
	resp, err := f.gc.MatterInvoke(ctx, cmd, fields)
	return resp, statusOf(err)
}

var testKey = make([]byte, 16)

func boolp(v bool) *bool    { return &v }
func u16p(v uint16) *uint16 { return &v }

func (f *gcFixture) join(ctx context.Context, t *testing.T, req groupcastdef.JoinGroupRequest) {
	t.Helper()
	if _, st := f.invoke(ctx, 0x00, req); st != contract.StatusSuccess {
		t.Fatalf("JoinGroup %+v: %v", req, st)
	}
}

// addressIs reports whether an event's optional address is there and is want.
func addressIs(got *[]byte, want []byte) bool { return got != nil && slices.Equal(*got, want) }

func (f *gcFixture) membership(t *testing.T) spec.List[groupcastdef.MembershipStruct] {
	t.Helper()
	v, ok := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("Membership unreadable")
	}
	return v.(spec.List[groupcastdef.MembershipStruct])
}

func (f *gcFixture) memberOf(t *testing.T, fabric datatype.FabricIndex, gid uint16) (groupcastdef.MembershipStruct, bool) {
	t.Helper()
	for _, m := range f.membership(t) {
		if m.FabricIndex == fabric && m.GroupId == datatype.GroupID(gid) {
			return m, true
		}
	}
	return groupcastdef.MembershipStruct{}, false
}

func TestGroupcastJoinGroupParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)

	t.Run("adds a membership entry on the IANA address with its key", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyIanaAddr)})
		m, ok := f.memberOf(t, 1, 1)
		if !ok || m.KeySetId != 1 || m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyIanaAddr || !slices.Equal(*m.Endpoints, []datatype.EndpointNumber{3}) || *m.HasAuxiliaryAcl {
			t.Fatalf("membership = %+v", m)
		}
		if addr, _ := f.mgr.MulticastAddressFor(context.Background(), 1, 1); !addr.Equal(net.ParseIP("ff05::fa")) {
			t.Errorf("multicast address %s, want ff05::fa", addr)
		}
		ks, err := f.fs.GetGroupKeySet(context.Background(), 1, 1)
		if err != nil || ks.EpochStart0 != 1 || ks.SecurityPolicy != mstore.SecurityPolicyTrustFirst {
			t.Errorf("created key set = %+v, %v; want TrustFirst with EpochStartTime0 1 (createKeySetForGroupcast)", ks, err)
		}
		if ok, _ := f.mgr.HasKeyMapping(context.Background(), 1, 1); !ok {
			t.Error("GroupKeyMap does not bind the group (#setGroupKeyMapping)")
		}
	})

	t.Run("McastAddrPolicy defaults to IanaAddr; PerGroup uses the group address", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)})
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyPerGroup)})
		if m, _ := f.memberOf(t, 1, 1); m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyIanaAddr {
			t.Errorf("omitted policy = %d, want IanaAddr", m.McastAddrPolicy)
		}
		if addr, _ := f.mgr.MulticastAddressFor(context.Background(), 1, 2); !addr.Equal(groups.MulticastAddress(0x0FA0, 2)) {
			t.Errorf("PerGroup address = %s", addr)
		}
		if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003); v != uint16(2) {
			t.Errorf("UsedMcastAddrCount = %v, want 2 (one IANA, one per-group)", v)
		}
	})

	t.Run("rejects invalid group ids, KeySetId 0, a short key and an unknown policy", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		for name, req := range map[string]groupcastdef.JoinGroupRequest{
			"GroupId 0":      {GroupId: 0, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)},
			"GroupId 0xFFF8": {GroupId: 0xFFF8, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)},
			"KeySetId 0":     {GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 0},
			"15-byte key":    {GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(make([]byte, 15))},
			"policy 2":       {GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyEnum(2))},
			// 21 endpoints with an unknown key set: the "desc" constraint
			// (chip kMaxCommandEndpoints, TC-GC-2.2 step 12) answers before
			// the key set is looked up.
			"21 endpoints": {GroupId: 1, Endpoints: twentyOneEndpoints(), KeySetId: 9},
		} {
			if _, st := f.invoke(admin, 0x00, req); st != contract.StatusConstraintError {
				t.Errorf("%s: %v, want ConstraintError", name, st)
			}
		}
		for _, ep := range []uint16{0, 0xFFFF} {
			if _, st := f.invoke(admin, 0x00, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{datatype.EndpointNumber(ep)}, KeySetId: 1, Key: new(testKey)}); st != contract.StatusUnsupportedEndpoint {
				t.Errorf("endpoint %d: %v, want UnsupportedEndpoint", ep, st)
			}
		}
		if len(f.membership(t)) != 0 {
			t.Error("a rejected join left a membership")
		}
	})

	// An empty endpoint list is legal with the feature Sender
	// (GroupcastServer.ts:265-268 at 2fc8945be refuses it only without Sender): the
	// group joins sender-only — a Membership entry from groupProperties
	// alone, no group table entry, no multicast membership to receive on
	// (ServerGroupNetworking joins groups with endpoints) and no
	// auxiliary ACL entry (emitAuxAcl, :99-105, core§11.27.10).
	t.Run("an empty endpoint list joins sender-only", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		ctx := context.Background()
		if _, st := f.invoke(admin, 0x00, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{}, KeySetId: 1, Key: new(testKey), UseAuxiliaryAcl: boolp(true)}); st != contract.StatusSuccess {
			t.Fatalf("empty endpoint list: %v, want Success", st)
		}
		m, ok := f.memberOf(t, 1, 1)
		if !ok || len(*m.Endpoints) != 0 || m.KeySetId != 1 || m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyIanaAddr || !*m.HasAuxiliaryAcl {
			t.Fatalf("sender-only membership = %+v (%v)", m, ok)
		}
		if table, _ := f.mgr.GroupTable(ctx, 1); len(table) != 0 {
			t.Errorf("group table = %+v, want no entry", table)
		}
		if ms, _ := f.mgr.Memberships(ctx); len(ms) != 0 {
			t.Errorf("multicast memberships = %+v, want none to receive on", ms)
		}
		if acl, _ := f.mgr.AuxiliaryACL(ctx, 0); len(acl) != 0 {
			t.Errorf("auxiliary ACL = %+v, want none for a sender-only group", acl)
		}
		if ok, _ := f.mgr.HasKeyMapping(ctx, 1, 1); !ok {
			t.Error("the GroupKeyMap binding is missing")
		}
		if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003); v != uint16(1) {
			t.Errorf("UsedMcastAddrCount = %v, want 1", v)
		}
		// A later join with endpoints adds them to the same membership.
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1})
		if m, _ := f.memberOf(t, 1, 1); !slices.Equal(*m.Endpoints, []datatype.EndpointNumber{3}) {
			t.Errorf("after joining endpoint 3: %v", *m.Endpoints)
		}
	})

	// ReplaceEndpoints with an empty list empties the group and keeps it
	// sender-only (GroupcastServer.ts:318-319, :339-342 at 2fc8945be, retainedSenderOnly).
	t.Run("replacing the endpoints with none keeps the group sender-only", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3, 4}, KeySetId: 1, Key: new(testKey), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyPerGroup)})
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{}, KeySetId: 1, ReplaceEndpoints: boolp(true), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyPerGroup)})
		m, ok := f.memberOf(t, 1, 1)
		if !ok || len(*m.Endpoints) != 0 || m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup {
			t.Fatalf("after replacing with none: %+v (%v), want a sender-only member", m, ok)
		}
		if table, _ := f.mgr.GroupTable(context.Background(), 1); len(table) != 0 {
			t.Errorf("group table = %+v", table)
		}
	})

	t.Run("KeySetId must exist without a key, must not with one", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		if _, st := f.invoke(admin, 0x00, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 99}); st != contract.StatusNotFound {
			t.Errorf("missing key set: %v, want NotFound", st)
		}
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)})
		if _, st := f.invoke(admin, 0x00, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)}); st != contract.StatusAlreadyExists {
			t.Errorf("existing key set with a key: %v, want AlreadyExists", st)
		}
	})

	t.Run("requires Admin for a key or UseAuxiliaryAcl", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		manage := as(1, 4)
		if _, st := f.invoke(manage, 0x00, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)}); st != contract.StatusUnsupportedAccess {
			t.Errorf("key at Manage: %v, want UnsupportedAccess", st)
		}
		// Before the endpoints are looked at, as in matter.js
		// (#requireAdmin, GroupcastServer.ts:253-263 at 2fc8945be).
		if _, st := f.invoke(manage, 0x00, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: twentyOneEndpoints(), KeySetId: 1, Key: new(testKey)}); st != contract.StatusUnsupportedAccess {
			t.Errorf("21 endpoints and a key at Manage: %v, want UnsupportedAccess", st)
		}
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)})
		if _, st := f.invoke(manage, 0x00, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, UseAuxiliaryAcl: boolp(false)}); st != contract.StatusUnsupportedAccess {
			t.Errorf("UseAuxiliaryAcl at Manage: %v, want UnsupportedAccess", st)
		}
		f.join(manage, t, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1})
		if _, st := f.invoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x00, groupcastdef.JoinGroupRequest{GroupId: 3, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 2, Key: new(testKey)}); st != contract.StatusUnsupportedAccess {
			t.Errorf("no access check at all: %v, want UnsupportedAccess", st)
		}
		if _, st := f.invoke(context.Background(), 0x00, groupcastdef.JoinGroupRequest{GroupId: 3, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1}); st != contract.StatusUnsupportedAccess {
			t.Errorf("no accessing fabric: %v, want UnsupportedAccess", st)
		}
	})

	t.Run("merges endpoints, or replaces them with ReplaceEndpoints", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3, 4}, KeySetId: 1, Key: new(testKey), UseAuxiliaryAcl: boolp(true)})
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{5}, KeySetId: 1})
		if m, _ := f.memberOf(t, 1, 1); !slices.Equal(*m.Endpoints, []datatype.EndpointNumber{3, 4, 5}) || !*m.HasAuxiliaryAcl {
			t.Fatalf("merge = %+v (a plain re-join must keep HasAuxiliaryAcl)", m)
		}
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{6, 4}, KeySetId: 1, ReplaceEndpoints: boolp(true)})
		m, _ := f.memberOf(t, 1, 1)
		if !slices.Equal(*m.Endpoints, []datatype.EndpointNumber{4, 6}) || !*m.HasAuxiliaryAcl {
			t.Errorf("replace = %+v, want [4 6] with the flag kept", m)
		}
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{7}, KeySetId: 1, ReplaceEndpoints: boolp(true)})
		if m, _ := f.memberOf(t, 1, 1); !slices.Equal(*m.Endpoints, []datatype.EndpointNumber{7}) || !*m.HasAuxiliaryAcl {
			t.Errorf("a disjoint replace = %+v, want [7] with the flag kept", m)
		}
	})

	t.Run("per-fabric quota, total limit, and no key installed by a refused join", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 3)
		for fabric := uint8(1); fabric <= 2; fabric++ {
			ctx := as(datatype.FabricIndex(fabric), 5)
			f.join(ctx, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)})
			for gid := uint16(2); gid <= 22; gid++ {
				f.join(ctx, t, groupcastdef.JoinGroupRequest{GroupId: datatype.GroupID(gid), Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1})
			}
		}
		if _, st := f.invoke(as(1, 5), 0x00, groupcastdef.JoinGroupRequest{GroupId: 23, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1}); st != contract.StatusResourceExhausted {
			t.Errorf("23rd group of a fabric: %v, want ResourceExhausted", st)
		}
		if _, st := f.invoke(as(3, 5), 0x00, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)}); st != contract.StatusResourceExhausted {
			t.Errorf("45th membership: %v, want ResourceExhausted", st)
		}
		if _, err := f.fs.GetGroupKeySet(context.Background(), 3, 1); !errors.Is(err, mstore.ErrGroupKeySetNotFound) {
			t.Error("the refused join installed its key")
		}
		f.join(as(1, 5), t, groupcastdef.JoinGroupRequest{GroupId: 22, Endpoints: []datatype.EndpointNumber{4}, KeySetId: 1})
	})

	t.Run("a group id outside the application range fails the GroupKeyMap binding", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		if _, st := f.invoke(admin, 0x00, groupcastdef.JoinGroupRequest{GroupId: 0xFF00, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)}); st != contract.StatusInvalidAction {
			t.Errorf("GroupId 0xFF00: %v, want InvalidAction (#validateGroupKeyMap)", st)
		}
		if len(f.membership(t)) != 0 {
			t.Error("the refused join left a membership behind")
		}
	})
}

func TestGroupcastLeaveGroupParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	setup := func(t *testing.T) *gcFixture {
		t.Helper()
		f := newGCFixture(t, 1)
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3, 4}, KeySetId: 1, Key: new(testKey), UseAuxiliaryAcl: boolp(true)})
		f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{3, 5}, KeySetId: 1})
		return f
	}

	t.Run("removes the entry and answers its endpoints", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		resp, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1})
		r := resp.(groupcastdef.LeaveGroupResponse)
		if st != contract.StatusSuccess || r.GroupId != 1 || !slices.Equal(r.Endpoints, []datatype.EndpointNumber{3, 4}) {
			t.Fatalf("LeaveGroup = %+v, %v", r, st)
		}
		if _, ok := f.memberOf(t, 1, 1); ok {
			t.Error("still a member")
		}
		if ok, _ := f.mgr.HasKeyMapping(context.Background(), 1, 1); ok {
			t.Error("the GroupKeyMap binding survived (#removeGroupKeyMapping)")
		}
	})

	// With the Sender feature the group losing its last listed endpoint
	// stays a sender-only member, binding and properties included
	// (keepsSenderOnly, GroupcastServer.ts:393-408 at 2fc8945be; connectedhomeip's
	// kKeepGroupIfEmpty, src/credentials/GroupDataProvider.h:263); a
	// LeaveGroup without endpoints then removes it
	// (entryRemoved, GroupcastServer.ts:390-392, :413-416).
	t.Run("removes only the listed endpoints, and keeps the group sender-only with the last", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		ctx := context.Background()
		resp, _ := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1, Endpoints: new([]datatype.EndpointNumber{4, 9})})
		if r := resp.(groupcastdef.LeaveGroupResponse); !slices.Equal(r.Endpoints, []datatype.EndpointNumber{4}) {
			t.Errorf("removed %v, want [4]", r.Endpoints)
		}
		if m, _ := f.memberOf(t, 1, 1); !slices.Equal(*m.Endpoints, []datatype.EndpointNumber{3}) {
			t.Errorf("remaining %v", *m.Endpoints)
		}
		resp, _ = f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1, Endpoints: new([]datatype.EndpointNumber{3})})
		if r := resp.(groupcastdef.LeaveGroupResponse); !slices.Equal(r.Endpoints, []datatype.EndpointNumber{3}) {
			t.Errorf("removed %v, want [3]", r.Endpoints)
		}
		m, ok := f.memberOf(t, 1, 1)
		if !ok || len(*m.Endpoints) != 0 || m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyIanaAddr || m.KeySetId != 1 {
			t.Fatalf("after the last endpoint left: %+v (%v), want a sender-only member", m, ok)
		}
		if ok, _ := f.mgr.HasKeyMapping(ctx, 1, 1); !ok {
			t.Error("the GroupKeyMap binding of a sender-only group was removed")
		}
		if acl, _ := f.mgr.AuxiliaryACL(ctx, 1); slices.ContainsFunc(acl, func(e contract.ACLEntry) bool { return slices.Contains(e.Subjects, 1) }) {
			t.Errorf("a sender-only group kept its auxiliary ACL entry: %+v", acl)
		}
		// Listing endpoints it no longer has removes nothing and keeps it.
		resp, _ = f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1, Endpoints: new([]datatype.EndpointNumber{3})})
		if r := resp.(groupcastdef.LeaveGroupResponse); len(r.Endpoints) != 0 {
			t.Errorf("removed %v from a sender-only group", r.Endpoints)
		}
		if _, ok := f.memberOf(t, 1, 1); !ok {
			t.Error("a sender-only group left on an empty removal")
		}
		f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1})
		if _, ok := f.memberOf(t, 1, 1); ok {
			t.Error("LeaveGroup without endpoints kept the group")
		}
		if ok, _ := f.mgr.HasKeyMapping(ctx, 1, 1); ok {
			t.Error("the binding survived the group")
		}
	})

	// A group the Groups cluster created keeps its policy when LeaveGroup
	// keeps it sender-only (GroupcastServer.ts:404-408 at 2fc8945be writes
	// its properties with entry.mcastAddrPolicy).
	t.Run("a Groups-cluster group kept sender-only keeps its policy", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		if _, err := f.gkm.MatterInvoke(admin, 0x00, keySetWrite(keySet{GroupKeySetID: 7, EpochKey0: testKey, EpochStartTime0: 5})); err != nil {
			t.Fatal(err)
		}
		if _, err := f.gkm.MatterWrite(admin, 0, []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 1}, {GroupId: 2, GroupKeySetId: 1}, {GroupId: 0x10, GroupKeySetId: 7}}); err != nil {
			t.Fatal(err)
		}
		if resp, _ := f.ep3.MatterInvoke(admin, 0x00, groupsdef.AddGroupRequest{GroupId: 0x10}); resp.(groupsdef.AddGroupResponse).Status != contract.StatusSuccess {
			t.Fatal("AddGroup failed")
		}
		f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0x10, Endpoints: new([]datatype.EndpointNumber{3})})
		m, ok := f.memberOf(t, 1, 0x10)
		if !ok || len(*m.Endpoints) != 0 || m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup {
			t.Fatalf("legacy group after LeaveGroup = %+v (%v), want sender-only on PerGroup", m, ok)
		}
	})

	t.Run("GroupID 0 applies its Endpoints to every group of the fabric (0d30528a)", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		resp, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0, Endpoints: new([]datatype.EndpointNumber{3})})
		if r := resp.(groupcastdef.LeaveGroupResponse); st != contract.StatusSuccess || r.GroupId != 0 || len(r.Endpoints) != 0 {
			t.Fatalf("wildcard response = %+v, %v", r, st)
		}
		m1, _ := f.memberOf(t, 1, 1)
		m2, _ := f.memberOf(t, 1, 2)
		if !slices.Equal(*m1.Endpoints, []datatype.EndpointNumber{4}) || !slices.Equal(*m2.Endpoints, []datatype.EndpointNumber{5}) {
			t.Errorf("after the wildcard leave: %v / %v, want [4] / [5]", *m1.Endpoints, *m2.Endpoints)
		}
		f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0})
		if len(f.membership(t)) != 0 {
			t.Error("GroupID 0 without endpoints left groups behind")
		}
		if _, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0}); st != contract.StatusNotFound {
			t.Errorf("wildcard without groups: %v, want NotFound", st)
		}
	})

	t.Run("unknown group, and an empty or long endpoint list", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		if _, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 7}); st != contract.StatusNotFound {
			t.Errorf("unknown group: %v", st)
		}
		if _, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1, Endpoints: new([]datatype.EndpointNumber{})}); st != contract.StatusConstraintError {
			t.Errorf("empty Endpoints: %v, want ConstraintError (1 to 20)", st)
		}
		if _, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1, Endpoints: new(make([]datatype.EndpointNumber, 21))}); st != contract.StatusConstraintError {
			t.Errorf("21 Endpoints: %v, want ConstraintError", st)
		}
	})

	t.Run("another fabric's group is not found", func(t *testing.T) {
		t.Parallel()
		f := setup(t)
		if _, err := f.fs.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 0xBEEF}); err != nil {
			t.Fatal(err)
		}
		if _, st := f.invoke(as(2, 5), 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1}); st != contract.StatusNotFound {
			t.Errorf("fabric 2 leaving fabric 1's group: %v, want NotFound", st)
		}
	})
}

func TestGroupcastUpdateKeyAndAuxiliaryACLParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	f := newGCFixture(t, 1)
	f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)})

	if _, st := f.invoke(admin, 0x03, groupcastdef.UpdateGroupKeyRequest{GroupId: 1, KeySetId: 2, Key: new(testKey)}); st != contract.StatusSuccess {
		t.Fatalf("UpdateGroupKey: %v", st)
	}
	if m, _ := f.memberOf(t, 1, 1); m.KeySetId != 2 {
		t.Errorf("KeySetId = %d, want 2", m.KeySetId)
	}
	if _, st := f.invoke(admin, 0x03, groupcastdef.UpdateGroupKeyRequest{GroupId: 9, KeySetId: 1}); st != contract.StatusNotFound {
		t.Errorf("unknown group: %v", st)
	}
	if _, st := f.invoke(as(1, 4), 0x03, groupcastdef.UpdateGroupKeyRequest{GroupId: 1, KeySetId: 3, Key: new(testKey)}); st != contract.StatusUnsupportedAccess {
		t.Errorf("key at Manage: %v", st)
	}
	if _, st := f.invoke(admin, 0x03, groupcastdef.UpdateGroupKeyRequest{GroupId: 1, KeySetId: 0}); st != contract.StatusConstraintError {
		t.Errorf("KeySetId 0: %v", st)
	}

	if _, st := f.invoke(admin, 0x04, groupcastdef.ConfigureAuxiliaryAclRequest{GroupId: 1, UseAuxiliaryAcl: true}); st != contract.StatusSuccess {
		t.Fatalf("ConfigureAuxiliaryAcl: %v", st)
	}
	if m, _ := f.memberOf(t, 1, 1); !*m.HasAuxiliaryAcl {
		t.Error("flag not set")
	}
	if _, st := f.invoke(admin, 0x04, groupcastdef.ConfigureAuxiliaryAclRequest{GroupId: 9}); st != contract.StatusNotFound {
		t.Errorf("unknown group: %v", st)
	}

	// A legacy group keeps the PerGroup default when the flag is set
	// ("keeps the feature-aware mcastAddrPolicy default on a legacy-only
	// group").
	if _, err := f.gkm.MatterInvoke(admin, 0x00, keySetWrite(keySet{GroupKeySetID: 7, EpochKey0: testKey, EpochStartTime0: 5})); err != nil {
		t.Fatal(err)
	}
	if _, err := f.gkm.MatterWrite(admin, 0, []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 2}, {GroupId: 0x10, GroupKeySetId: 7}}); err != nil {
		t.Fatal(err)
	}
	if resp, _ := f.ep3.MatterInvoke(admin, 0x00, groupsdef.AddGroupRequest{GroupId: 0x10}); resp.(groupsdef.AddGroupResponse).Status != contract.StatusSuccess {
		t.Fatal("AddGroup failed")
	}
	legacy, ok := f.memberOf(t, 1, 0x10)
	if !ok || legacy.McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup || *legacy.HasAuxiliaryAcl || legacy.KeySetId != 7 {
		t.Fatalf("a Groups-cluster group in Membership = %+v, want PerGroup defaults", legacy)
	}
	f.invoke(admin, 0x04, groupcastdef.ConfigureAuxiliaryAclRequest{GroupId: 0x10, UseAuxiliaryAcl: true})
	if m, _ := f.memberOf(t, 1, 0x10); m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup || !*m.HasAuxiliaryAcl {
		t.Errorf("legacy group after ConfigureAuxiliaryAcl = %+v", m)
	}
	// A legacy RemoveAllGroups empties the group: it leaves Membership
	// (kDeleteGroupIfEmpty).
	if _, err := f.ep3.MatterInvoke(admin, 0x04, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.membership(t)) != 0 {
		t.Errorf("after RemoveAllGroups: %+v", f.membership(t))
	}
}

func TestGroupcastTestingParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	f := newGCFixture(t, 2)
	f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyPerGroup)})
	var notified int
	unsub := f.gc.OnMatterValueChanged(func(_ context.Context) { notified++ })
	defer unsub()

	for name, req := range map[string]groupcastdef.GroupcastTestingRequest{
		"unknown operation": {TestOperation: groupcastdef.GroupcastTestingEnum(3)},
		"9 seconds":         {TestOperation: groupcastdef.GroupcastTestingEnum(1), DurationSeconds: u16p(9)},
		"1201 seconds":      {TestOperation: groupcastdef.GroupcastTestingEnum(1), DurationSeconds: u16p(1201)},
	} {
		if _, st := f.invoke(admin, 0x05, req); st != contract.StatusConstraintError {
			t.Errorf("%s: %v, want ConstraintError", name, st)
		}
	}

	// Testing ends after 60 s when the request omits the duration
	// (GroupcastServer.ts:83, :458 at 2fc8945be).
	if _, st := f.invoke(admin, 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(1)}); st != contract.StatusSuccess {
		t.Fatal(st)
	}
	if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004); v != datatype.FabricIndex(1) || notified == 0 {
		t.Fatalf("FabricUnderTest = %v (notified %d), want 1", v, notified)
	}
	if len(f.timers) != 1 || f.timers[0].d != 60*time.Second {
		t.Fatalf("timers = %+v, want one of 60 s", f.timers)
	}
	f.emitter.take()

	report := func(ev groups.GroupMessageEvent) []groupcastdef.GroupcastTestingEvent {
		f.mgr.ReportGroupMessage(ev)
		var out []groupcastdef.GroupcastTestingEvent
		for _, e := range f.emitter.take() {
			if e.cluster == 0x0065 && e.event == 0 {
				out = append(out, e.data.(groupcastdef.GroupcastTestingEvent))
			}
		}
		return out
	}
	src := net.ParseIP("fe80::1")
	allowed := true
	got := report(groups.GroupMessageEvent{
		Result: groupcastdef.GroupcastTestResultSuccess, FabricIndex: 1, GroupID: 1, HasGroupID: true, SourceIP: src,
		HasPath: true, HasEndpoint: true, EndpointID: 3, ClusterID: 6, ElementID: 2, AccessAllowed: &allowed,
	})
	if len(got) != 1 {
		t.Fatalf("events = %+v", got)
	}
	ev := got[0]
	if !addressIs(ev.SourceIpAddress, src.To16()) || !addressIs(ev.DestinationIpAddress, groups.MulticastAddress(0x0FA0, 1).To16()) ||
		*ev.GroupId != 1 || *ev.EndpointId != 3 || *ev.ClusterId != 6 || *ev.ElementId != 2 || !*ev.AccessAllowed || ev.FabricIndex != 1 || ev.GroupcastTestResult != 0 {
		t.Errorf("Success event = %+v", ev)
	}
	// Another fabric's message is not reported; an unauthenticated one is,
	// on the fabric under test, from the IANA address for an unknown group.
	if got := report(groups.GroupMessageEvent{Result: groupcastdef.GroupcastTestResultMessageReplay, FabricIndex: 2, GroupID: 1, HasGroupID: true}); len(got) != 0 {
		t.Errorf("another fabric's message reported: %+v", got)
	}
	got = report(groups.GroupMessageEvent{Result: groupcastdef.GroupcastTestResultFailedAuth, CandidateFabrics: []datatype.FabricIndex{1}, HeaderGroupID: 9, HasHeaderGroupID: true, SourceIP: net.IPv4(10, 0, 0, 1)})
	if len(got) != 1 || got[0].GroupId != nil || got[0].SourceIpAddress != nil ||
		!addressIs(got[0].DestinationIpAddress, net.ParseIP("ff05::fa").To16()) || got[0].GroupcastTestResult != groupcastdef.GroupcastTestResultFailedAuth || got[0].FabricIndex != 1 {
		t.Errorf("FailedAuth event = %+v", got)
	}

	// The period ends: FabricUnderTest clears and reports stop.
	f.timers[0].fire()
	if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004); v != datatype.FabricIndex(0) {
		t.Errorf("FabricUnderTest after the period = %v", v)
	}
	if got := report(groups.GroupMessageEvent{Result: groupcastdef.GroupcastTestResultFailedAuth}); len(got) != 0 {
		t.Errorf("reported after testing ended: %+v", got)
	}

	// Disable stops a running period; a later stale timer changes nothing.
	f.invoke(admin, 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(1), DurationSeconds: u16p(10)})
	f.invoke(as(2, 5), 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(0)})
	if !f.timers[1].stopped {
		t.Error("Disable did not stop the period's timer")
	}
	f.invoke(admin, 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(1), DurationSeconds: u16p(1200)})
	f.timers[1].fire() // superseded
	if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004); v != datatype.FabricIndex(1) {
		t.Errorf("a superseded timer cleared FabricUnderTest: %v", v)
	}

	// EnableSenderTesting (conformance SD) is accepted like
	// EnableListenerTesting: FabricUnderTest is the accessing fabric for
	// 60 s by default (GroupcastServer.ts:455-476, :83 at 2fc8945be).
	if _, st := f.invoke(as(2, 5), 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(2)}); st != contract.StatusSuccess {
		t.Fatalf("EnableSenderTesting: %v", st)
	}
	last := f.timers[len(f.timers)-1]
	if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004); v != datatype.FabricIndex(2) || last.d != 60*time.Second || !f.timers[2].stopped {
		t.Fatalf("EnableSenderTesting: FabricUnderTest %v, timer %v, previous stopped %v", v, last.d, f.timers[2].stopped)
	}
	last.fire()
	if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004); v != datatype.FabricIndex(0) {
		t.Errorf("FabricUnderTest after the sender testing period = %v", v)
	}
}

func TestGroupcastAuxiliaryACLParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	f := newGCFixture(t, 2)
	ctx := context.Background()

	// Listener requires the Auxiliary feature, which NewGroupcast turned on.
	if v, _ := f.acl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(0x5) {
		t.Errorf("AccessControl FeatureMap = %v, want Extension|Auxiliary", v)
	}
	if !slices.Contains(f.acl.MatterDescribe().Attributes, 0x0007) || !slices.Contains(f.acl.MatterDescribe().Events, 0x0003) {
		t.Error("AuxiliaryAcl / AuxiliaryAccessUpdated not advertised")
	}
	if max(datatype.PrivilegeView, f.acl.MatterDescribe().ReadPrivilege[0x0007]) != 5 {
		t.Error("AuxiliaryAcl is not Administer-read")
	}
	if slices.Contains(f.acl.MatterDescribe().Reportable, 0x0007) {
		t.Error("AuxiliaryAcl (quality C) is reported on change")
	}

	f.emitter.take()
	f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3, 4, 5, 6, 7}, KeySetId: 1, Key: new(testKey), UseAuxiliaryAcl: boolp(true)})
	evs := f.emitter.take()
	var updates []acldef.AuxiliaryAccessUpdatedEvent
	for _, e := range evs {
		if e.cluster == 0x001F && e.event == 0x0003 {
			updates = append(updates, e.data.(acldef.AuxiliaryAccessUpdatedEvent))
		}
	}
	if len(updates) != 1 || updates[0].FabricIndex != 1 || updates[0].AdminNodeId.Null || updates[0].AdminNodeId.Value != gcAdminNode {
		t.Fatalf("AuxiliaryAccessUpdated = %+v, want one naming node 0x77 for fabric 1", updates)
	}

	// Five endpoints split to the four targets per entry
	// (#auxiliaryAclFor chunking).
	v, _ := f.acl.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0007)
	aux := v.([]acldef.AccessControlEntryStruct)
	if len(aux) != 2 || len(aux[0].Targets.Value) != 4 || len(aux[1].Targets.Value) != 1 {
		t.Fatalf("AuxiliaryAcl = %+v", aux)
	}
	for _, e := range aux {
		if (e.AuxiliaryType == nil || *e.AuxiliaryType != acldef.AccessControlAuxiliaryTypeGroupcast) || e.Privilege != 3 || e.AuthMode != 3 ||
			!slices.Equal(e.Subjects.Value, []uint64{1}) || e.FabricIndex != 1 {
			t.Errorf("entry = %+v", e)
		}
	}
	// Another fabric's read: filtered sees nothing, unfiltered the
	// entries whole — on the wire as their FabricIndex alone, the
	// dispatcher withholding every fabric-sensitive field.
	if v, _ := f.acl.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), 0x0007); len(v.([]acldef.AccessControlEntryStruct)) != 0 {
		t.Error("fabric 2's filtered read sees fabric 1's entries")
	}
	v, _ = f.acl.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), 0x0007)
	if r := v.([]acldef.AccessControlEntryStruct); len(r) != 2 {
		t.Errorf("fabric 2's unfiltered read = %+v, want the entries whole", r)
	}
	for _, e := range wireEntries(t, readWire(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), t, f.acl, 0x0007)) {
		if !slices.Equal(e.tags, []uint32{0xFE}) {
			t.Errorf("fabric 2's unfiltered read on the wire: fabric %d's entry carries %v, want its FabricIndex alone", e.fabric, e.tags)
		}
	}
	if v, _ := f.acl.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, FabricFiltered: true}), 0x0007); len(v.([]acldef.AccessControlEntryStruct)) != 0 {
		t.Error("a read without a fabric sees entries")
	}

	// An unchanged command emits nothing; a LeaveGroup one event.
	f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1})
	if evs := f.emitter.take(); len(evs) != 0 {
		t.Errorf("an unchanged aux ACL emitted %+v", evs)
	}
	f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 1})
	if evs := f.emitter.take(); len(evs) != 1 {
		t.Errorf("LeaveGroup emitted %d events, want one AuxiliaryAccessUpdated", len(evs))
	}
	if v, _ := f.acl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007); len(v.([]acldef.AccessControlEntryStruct)) != 0 {
		t.Error("entries left after the group was left")
	}

	// A controller may not write an AuxiliaryType: Failure, as matter.js
	// (AccessControlServer.ts:149-152 at 2fc8945be).
	auxType := acldef.AccessControlAuxiliaryTypeGroupcast
	_, err := f.acl.MatterWrite(admin, 0, []acldef.AccessControlEntryStruct{{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{uint64(gcAdminNode)}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), AuxiliaryType: &auxType}})
	if statusOf(err) != contract.StatusFailure {
		t.Errorf("ACL write with AuxiliaryType: %v, want Failure", err)
	}
}

func TestGroupcastMembershipReadsAndSurfaceParityMatterJS(t *testing.T) {
	t.Parallel()
	f := newGCFixture(t, 2)
	f.join(as(1, 5), t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: new(testKey)})
	f.join(as(2, 5), t, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{4}, KeySetId: 1, Key: new(testKey)})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	read := func(filtered bool, fabric datatype.FabricIndex) spec.List[groupcastdef.MembershipStruct] {
		v, ok := f.gc.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: filtered}), 0x0000)
		if !ok {
			t.Fatal("Membership unreadable")
		}
		return v.(spec.List[groupcastdef.MembershipStruct])
	}
	if got := read(true, 1); len(got) != 1 || got[0].FabricIndex != 1 || got[0].KeySetId == 0 {
		t.Errorf("filtered = %+v", got)
	}
	got := read(false, 1)
	if len(got) != 2 || got[0].KeySetId == 0 || got[1].KeySetId == 0 || got[1].GroupId != 2 || !slices.Equal(*got[1].Endpoints, []datatype.EndpointNumber{4}) {
		t.Errorf("unfiltered = %+v, want both entries whole", got)
	}
	// On the wire the dispatcher withholds fabric 2's KeySetId (2, access S).
	wire := wireEntries(t, readWire(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), t, f.gc, 0x0000))
	if len(wire) != 2 || !slices.Contains(wire[0].tags, 2) || slices.Contains(wire[1].tags, 2) || !slices.Contains(wire[1].tags, 1) {
		t.Errorf("unfiltered on the wire = %+v, want fabric 2's KeySetId withheld", wire)
	}

	// FeatureMap and ClusterRevision are what matter.js derives from
	// groupcast.element.ts with Listener, Sender and PerGroup; the two
	// limits of 44 are its server's own (maxMembershipCount,
	// GroupcastServer.ts:958; maxMcastAddrCount, GroupcastServer.ts:960).
	for attr, want := range map[datatype.AttributeID]any{
		0x0001: uint16(44), 0x0002: uint16(44), 0x0003: uint16(1),
		spec.AttrFeatureMap: uint32(0x7), spec.AttrClusterRevision: uint16(1),
	} {
		if v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); v != want {
			t.Errorf("attribute 0x%04X = %v, want %v", attr, v, want)
		}
	}
	if _, ok := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005); ok {
		t.Error("an unknown attribute read succeeded")
	}
	if !slices.Equal(f.gc.MatterDescribe().Attributes, []datatype.AttributeID{0, 1, 2, 3, 4}) ||
		!slices.Equal(f.gc.MatterDescribe().AcceptedCommands, []datatype.CommandID{0, 1, 3, 4, 5}) ||
		!slices.Equal(f.gc.MatterDescribe().GeneratedCommands, []datatype.CommandID{2}) ||
		!slices.Equal(f.gc.MatterDescribe().Events, []datatype.EventID{0}) {
		t.Error("attribute / command / event lists differ from groupcast.element.ts")
	}
	for cmd, want := range map[uint32]datatype.Privilege{0: 4, 1: 4, 3: 4, 4: 5, 5: 5} {
		if got := max(datatype.PrivilegeOperate, f.gc.MatterDescribe().InvokePrivilege[datatype.CommandID(cmd)]); got != want {
			t.Errorf("command %d privilege %d, want %d", cmd, got, want)
		}
	}
	if _, err := f.gc.MatterWrite(ctx, 0, nil); err == nil {
		t.Error("a write succeeded")
	}
	if _, st := f.invoke(as(1, 5), 0x09, nil); st != contract.StatusUnsupportedCommand {
		t.Errorf("unknown command: %v", st)
	}
	for _, cmd := range []uint32{0, 1, 3, 4, 5} {
		if _, st := f.invoke(as(1, 5), datatype.CommandID(cmd), "wrong"); st != contract.StatusInvalidCommand {
			t.Errorf("command %d with a wrong payload: %v, want InvalidCommand", cmd, st)
		}
	}
	// Fabric removal forgets the fabric's memberships.
	if err := f.fs.RemoveFabric(ctx, 2); err != nil {
		t.Fatal(err)
	}
	f.mgr.ForgetFabric(2)
	if got := read(false, 1); len(got) != 1 {
		t.Errorf("after fabric 2's removal: %+v", got)
	}
}

func TestNewGroupcastRequiresItsCollaborators(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	mgr, _ := groups.NewManager(fs, nil)
	other, _ := groups.NewManager(fs, nil)
	gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Groups: mgr})
	acl, _ := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: fs})
	for name, cfg := range map[string]core.GroupcastConfig{
		"no group state":           {Version: versiontest.Profile(), GroupKeyManagement: gkm, AccessControl: acl},
		"no GroupKeyManagement":    {Version: versiontest.Profile(), Groups: mgr, AccessControl: acl},
		"a different group state":  {Version: versiontest.Profile(), Groups: other, GroupKeyManagement: gkm, AccessControl: acl},
		"no AccessControl for AUX": {Version: versiontest.Profile(), Groups: mgr, GroupKeyManagement: gkm},
	} {
		if _, err := core.NewGroupcast(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	gc, err := core.NewGroupcast(core.GroupcastConfig{Version: versiontest.Profile(), Groups: mgr, GroupKeyManagement: gkm, AccessControl: acl})
	if err != nil {
		t.Fatal(err)
	}
	gc.SetEndpoint(0)
	gc.Close()
	if gc.MatterDescribe().ID != 0x0065 || gc.MatterDataVersion() == 0 {
		t.Error("identity")
	}
}

// schemaSurface is the attribute, command and event surface parity/schema.json
// (the matter.js HEAD extract) gives a cluster under a feature set.
type schemaSurface struct {
	attrs               []datatype.AttributeID
	accepted, generated []datatype.CommandID
	events              []datatype.EventID
	featureMap          uint32
}

func surfaceFromSchema(t *testing.T, clusterID datatype.ClusterID, features ...string) schemaSurface {
	t.Helper()
	var doc struct {
		Clusters []struct {
			ID         uint32 `json:"id"`
			Attributes []struct {
				ID          uint32 `json:"id"`
				Conformance string `json:"conformance"`
			} `json:"attributes"`
			Commands []struct {
				ID          uint32 `json:"id"`
				Direction   string `json:"direction"`
				Conformance string `json:"conformance"`
			} `json:"commands"`
			Events []struct {
				ID          uint32 `json:"id"`
				Conformance string `json:"conformance"`
			} `json:"events"`
			Features []struct {
				Name string `json:"name"`
				Bit  uint32 `json:"bit"`
			} `json:"features"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(matterparity.SchemaJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	on := func(conformance string) bool {
		return conformance == "M" || slices.Contains(features, conformance)
	}
	for _, c := range doc.Clusters {
		if datatype.ClusterID(c.ID) != clusterID {
			continue
		}
		var s schemaSurface
		for _, a := range c.Attributes {
			if a.ID < 0xFFF8 && on(a.Conformance) {
				s.attrs = append(s.attrs, datatype.AttributeID(a.ID))
			}
		}
		for _, cmd := range c.Commands {
			if !on(cmd.Conformance) {
				continue
			}
			if cmd.Direction == "request" {
				s.accepted = append(s.accepted, datatype.CommandID(cmd.ID))
			} else {
				s.generated = append(s.generated, datatype.CommandID(cmd.ID))
			}
		}
		for _, e := range c.Events {
			if on(e.Conformance) {
				s.events = append(s.events, datatype.EventID(e.ID))
			}
		}
		for _, f := range c.Features {
			if slices.Contains(features, f.Name) {
				s.featureMap |= 1 << f.Bit
			}
		}
		return s
	}
	t.Fatalf("cluster 0x%04X not in parity/schema.json", clusterID)
	return schemaSurface{}
}

// TestGroupcastAndAuxiliarySurfaceMatchSchema pins the attribute, command
// and event lists and FeatureMap of Groupcast (Listener + Sender + PerGroup,
// GroupcastBase, GroupcastServer.ts:125 at 2fc8945be), and the attribute and
// event lists and FeatureMap of AccessControl (Extension + Auxiliary), to
// parity/schema.json, the matter.js pin.
func TestGroupcastAndAuxiliarySurfaceMatchSchema(t *testing.T) {
	t.Parallel()
	f := newGCFixture(t, 1)
	gc := surfaceFromSchema(t, 0x0065, "LN", "SD", "PGA")
	fm, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !slices.Equal(f.gc.MatterDescribe().Attributes, gc.attrs) || !slices.Equal(f.gc.MatterDescribe().AcceptedCommands, gc.accepted) ||
		!slices.Equal(f.gc.MatterDescribe().GeneratedCommands, gc.generated) || !slices.Equal(f.gc.MatterDescribe().Events, gc.events) || fm != gc.featureMap {
		t.Errorf("Groupcast surface (%v %v %v %v %#x) != schema (%v %v %v %v %#x)",
			f.gc.MatterDescribe().Attributes, f.gc.MatterDescribe().AcceptedCommands, f.gc.MatterDescribe().GeneratedCommands, f.gc.MatterDescribe().Events, fm,
			gc.attrs, gc.accepted, gc.generated, gc.events, gc.featureMap)
	}
	ac := surfaceFromSchema(t, 0x001F, "EXTS", "AUX")
	afm, _ := f.acl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !slices.Equal(f.acl.MatterDescribe().Attributes, ac.attrs) || !slices.Equal(f.acl.MatterDescribe().Events, ac.events) || afm != ac.featureMap {
		t.Errorf("AccessControl surface (%v %v %#x) != schema (%v %v %#x)",
			f.acl.MatterDescribe().Attributes, f.acl.MatterDescribe().Events, afm, ac.attrs, ac.events, ac.featureMap)
	}
	// Without Groupcast the AccessControl surface stays Extension-only.
	plain, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	ext := surfaceFromSchema(t, 0x001F, "EXTS")
	pfm, _ := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !slices.Equal(plain.MatterDescribe().Attributes, ext.attrs) || !slices.Equal(plain.MatterDescribe().Events, ext.events) || pfm != ext.featureMap {
		t.Errorf("AccessControl without AUX: (%v %v %#x) != schema (%v %v %#x)", plain.MatterDescribe().Attributes, plain.MatterDescribe().Events, pfm, ext.attrs, ext.events, ext.featureMap)
	}
	if _, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007); ok {
		t.Error("AuxiliaryAcl readable without the Auxiliary feature")
	}
}

// twentyOneEndpoints is a JoinGroup endpoint list one past the limit.
func twentyOneEndpoints() []datatype.EndpointNumber {
	out := make([]datatype.EndpointNumber, 21)
	for i := range out {
		out[i] = datatype.EndpointNumber(i + 1)
	}
	return out
}

// The cases below port GroupcastServerTest.ts describe by describe, one
// test per describe group with the `it` titles as subtests; each names
// its lines. matter.js's node.addFabric() is a fabric of the fixture,
// node.online with a MockExchange of fabric fi is as(fi, Administer),
// node.stateOf(GroupcastServer).groupProperties is the store's
// matter_groupcast_groups rows (gcProps), a local write of
// GroupKeyManagementServer state.groupKeyMap is a GroupKeyMap write of the
// fabric, state.groupTable = [] is every endpoint removed from the
// fabric's groups (gkm.removeEndpoint, the Groups-cluster path), and a
// status matter.js rejects with is the IM status plus the Go error text.

// gcProps is node.stateOf(GroupcastServer).groupProperties of a fabric.
func (f *gcFixture) gcProps(t *testing.T, fabric datatype.FabricIndex) map[uint16]mstore.GroupcastGroup {
	t.Helper()
	rows, err := f.fs.ListGroupcastGroups(context.Background(), fabric)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[uint16]mstore.GroupcastGroup, len(rows))
	for _, r := range rows {
		out[uint16(r.GroupID)] = r
	}
	return out
}

// keyMap is the fabric's GroupKeyManagement GroupKeyMap.
func (f *gcFixture) keyMap(t *testing.T, fabric datatype.FabricIndex) []gkmdef.GroupKeyMapStruct {
	t.Helper()
	v, ok := f.gkm.MatterRead(as(fabric, 5), 0x0000)
	if !ok {
		t.Fatal("GroupKeyMap unreadable")
	}
	var out []gkmdef.GroupKeyMapStruct
	for _, e := range v.([]gkmdef.GroupKeyMapStruct) {
		if e.FabricIndex == fabric {
			out = append(out, e)
		}
	}
	return out
}

// groupTable is the fabric's GroupKeyManagement GroupTable.
func (f *gcFixture) groupTable(t *testing.T, fabric datatype.FabricIndex) []gkmdef.GroupInfoMapStruct {
	t.Helper()
	v, ok := f.gkm.MatterRead(as(fabric, 5), 0x0001)
	if !ok {
		t.Fatal("GroupTable unreadable")
	}
	var out []gkmdef.GroupInfoMapStruct
	for _, e := range v.([]gkmdef.GroupInfoMapStruct) {
		if e.FabricIndex == fabric {
			out = append(out, e)
		}
	}
	return out
}

// auxACL is the fabric's entries of AccessControl AuxiliaryAcl.
func (f *gcFixture) auxACL(t *testing.T, fabric datatype.FabricIndex) []acldef.AccessControlEntryStruct {
	t.Helper()
	v, ok := f.acl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007)
	if !ok {
		t.Fatal("AuxiliaryAcl unreadable")
	}
	var out []acldef.AccessControlEntryStruct
	for _, e := range v.([]acldef.AccessControlEntryStruct) {
		if e.FabricIndex == fabric {
			out = append(out, e)
		}
	}
	return out
}

// writeKeyMap is a local write of state.groupKeyMap for the fabric.
func (f *gcFixture) writeKeyMap(t *testing.T, fabric datatype.FabricIndex, list ...gkmdef.GroupKeyMapStruct) {
	t.Helper()
	if list == nil {
		list = []gkmdef.GroupKeyMapStruct{}
	}
	if _, err := f.gkm.MatterWrite(as(fabric, 5), 0x0000, list); err != nil {
		t.Fatalf("GroupKeyMap write: %v", err)
	}
}

// clearGroupTable is state.groupTable = [] for the fabric: every endpoint
// leaves every group, the external removal path.
func (f *gcFixture) clearGroupTable(t *testing.T, fabric datatype.FabricIndex) {
	t.Helper()
	ctx := context.Background()
	table, err := f.mgr.GroupTable(ctx, fabric)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range table {
		for _, ep := range e.Endpoints {
			if _, err := f.mgr.RemoveEndpoint(ctx, fabric, ep, e.GroupID, false); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// ianaReq is the file's usual JoinGroup: key set 1, the key when it
// creates the set, the IanaAddr policy.
func ianaReq(groupID datatype.GroupID, endpoints []datatype.EndpointNumber, withKey bool) groupcastdef.JoinGroupRequest {
	req := groupcastdef.JoinGroupRequest{GroupId: groupID, Endpoints: endpoints, KeySetId: 1, McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyIanaAddr)}
	if withKey {
		req.Key = new(testKey)
	}
	return req
}

// refusal checks a rejected command: the IM status and a part of the Go
// error's text — matter.js's message where the Go error carries it.
func refusal(t *testing.T, err error, want contract.Status, msg string) {
	t.Helper()
	if st := statusOf(err); st != want || err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(msg)) {
		t.Errorf("refusal %v (%v), want %v %q", err, st, want, msg)
	}
}

// uintOf reads an unsigned attribute value: uintOf(t)(server.MatterRead(id)).
func uintOf(t *testing.T) func(v any, ok bool) int {
	t.Helper()
	return func(v any, ok bool) int {
		t.Helper()
		if !ok {
			t.Fatal("attribute unreadable")
		}
		return int(reflect.ValueOf(v).Uint()) //nolint:gosec // an attribute's small count
	}
}

// TestGroupcastJoinGroupPropertiesParityMatterJS ports the groupProperties
// cases of the describe "joinGroup" (GroupcastServerTest.ts:110-161).
func TestGroupcastJoinGroupPropertiesParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)

	t.Run("records groupProperties flags", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0102, []datatype.EndpointNumber{1}, true))
		p, ok := f.gcProps(t, 1)[0x0102]
		if !ok || p.FabricIndex != 1 || p.McastAddrPolicy != uint8(groupcastdef.MulticastAddrPolicyIanaAddr) || p.HasAuxiliaryACL {
			t.Errorf("groupProperties entry %+v (%v), want fabric 1, IanaAddr, no auxiliary ACL", p, ok)
		}
	})

	t.Run("does not overwrite hasAuxiliaryAcl on a plain re-join", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		req := ianaReq(0x0102, []datatype.EndpointNumber{1}, true)
		req.UseAuxiliaryAcl = boolp(true)
		f.join(admin, t, req)
		f.join(admin, t, ianaReq(0x0102, []datatype.EndpointNumber{2}, false))
		if p := f.gcProps(t, 1)[0x0102]; !p.HasAuxiliaryACL {
			t.Errorf("a re-join without UseAuxiliaryAcl reset the flag: %+v", p)
		}
	})
}

// TestGroupcastLeaveGroupMirrorParityMatterJS ports the remaining cases of
// the describe "leaveGroup" (GroupcastServerTest.ts:368-468). Of the
// loop-generated pair (:368-414) the Sender case runs; the case without
// the Sender feature is in the register's missing list, the Go server
// always has it.
func TestGroupcastLeaveGroupMirrorParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)

	t.Run("keeps a group a wildcard request empties as sender-only", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		f.join(admin, t, ianaReq(0x0002, []datatype.EndpointNumber{1, 2}, false))
		if _, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0, Endpoints: new([]datatype.EndpointNumber{1})}); st != contract.StatusSuccess {
			t.Fatal(st)
		}
		m1, ok1 := f.memberOf(t, 1, 0x0001)
		m2, _ := f.memberOf(t, 1, 0x0002)
		if !ok1 || len(*m1.Endpoints) != 0 || !slices.Equal(*m2.Endpoints, []datatype.EndpointNumber{2}) {
			t.Errorf("after the wildcard leave: group 1 %+v (%v), group 2 %v", m1, ok1, *m2.Endpoints)
		}
		if !slices.ContainsFunc(f.keyMap(t, 1), func(e gkmdef.GroupKeyMapStruct) bool { return e.GroupId == 0x0001 }) {
			t.Error("the sender-only group lost its GroupKeyMap entry")
		}
	})

	t.Run("removes groupProperties entry", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0102, []datatype.EndpointNumber{1}, true))
		f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0x0102})
		if _, ok := f.gcProps(t, 1)[0x0102]; ok {
			t.Error("LeaveGroup kept the groupProperties entry")
		}
	})

	t.Run("leaves all groups of the fabric with the wildcard group id", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		f.join(admin, t, ianaReq(0x0002, []datatype.EndpointNumber{1}, false))
		resp, st := f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0})
		if r, ok := resp.(groupcastdef.LeaveGroupResponse); st != contract.StatusSuccess || !ok || r.GroupId != 0 {
			t.Fatalf("LeaveGroup(0) = %+v, %v", resp, st)
		}
		if ms, props, km, table := f.membership(t), f.gcProps(t, 1), f.keyMap(t, 1), f.groupTable(t, 1); len(ms) != 0 || len(props) != 0 || len(km) != 0 || len(table) != 0 {
			t.Errorf("after the wildcard leave: membership %v, groupProperties %v, groupKeyIdMap %v, endpoints %v", ms, props, km, table)
		}
	})
}

// TestGroupcastUpdateGroupKeyMirrorParityMatterJS ports "updates keySetId
// for an existing group" (GroupcastServerTest.ts:515-540).
func TestGroupcastUpdateGroupKeyMirrorParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("updates keySetId for an existing group", func(t *testing.T) {
		t.Parallel()
		admin := as(1, 5)
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		if _, st := f.invoke(admin, 0x03, groupcastdef.UpdateGroupKeyRequest{GroupId: 0x0001, KeySetId: 2, Key: new(testKey)}); st != contract.StatusSuccess {
			t.Fatal(st)
		}
		if ms := f.membership(t); len(ms) != 1 || ms[0].KeySetId != 2 {
			t.Errorf("membership %+v, want KeySetId 2", ms)
		}
	})
}

// TestGroupcastConfigureAuxiliaryACLMirrorParityMatterJS ports the describe
// "configureAuxiliaryAcl" (GroupcastServerTest.ts:560-635).
func TestGroupcastConfigureAuxiliaryACLMirrorParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)

	t.Run("sets hasAuxiliaryAcl on a membership entry", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		if _, st := f.invoke(admin, 0x04, groupcastdef.ConfigureAuxiliaryAclRequest{GroupId: 0x0001, UseAuxiliaryAcl: true}); st != contract.StatusSuccess {
			t.Fatal(st)
		}
		if ms := f.membership(t); len(ms) != 1 || !*ms[0].HasAuxiliaryAcl {
			t.Errorf("membership %+v, want hasAuxiliaryAcl", ms)
		}
		if p := f.gcProps(t, 1)[0x0001]; !p.HasAuxiliaryACL {
			t.Errorf("groupProperties %+v, want hasAuxiliaryAcl", p)
		}
		if aux := f.auxACL(t, 1); len(aux) != 1 {
			t.Errorf("auxiliary ACL of fabric 1: %+v, want one entry", aux)
		}
	})

	t.Run("keeps the feature-aware mcastAddrPolicy default on a legacy-only group", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		if err := f.mgr.AddEndpointForGroup(context.Background(), 1, 0x0400, 1, new("Legacy")); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.gcProps(t, 1)[0x0400]; ok {
			t.Fatal("a legacy group has groupProperties")
		}
		if _, st := f.invoke(admin, 0x04, groupcastdef.ConfigureAuxiliaryAclRequest{GroupId: 0x0400, UseAuxiliaryAcl: true}); st != contract.StatusSuccess {
			t.Fatal(st)
		}
		if m, _ := f.memberOf(t, 1, 0x0400); m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup {
			t.Errorf("membership policy %d, want PerGroup", m.McastAddrPolicy)
		}
		if p := f.gcProps(t, 1)[0x0400]; p.McastAddrPolicy != uint8(groupcastdef.MulticastAddrPolicyPerGroup) {
			t.Errorf("groupProperties policy %d, want PerGroup", p.McastAddrPolicy)
		}
	})

	// matter.js refuses the node at start with an ImplementationError;
	// the Go AccessControl's Auxiliary feature is the provider NewGroupcast
	// registers, so the Go form of "AccessControl lacks it" is none, and
	// the assertion is on the Go error.
	t.Run("rejects the Listener feature when AccessControl lacks the Auxiliary feature", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		_, err := core.NewGroupcast(core.GroupcastConfig{Version: versiontest.Profile(), Groups: f.mgr, GroupKeyManagement: f.gkm})
		if err == nil || !strings.Contains(err.Error(), "requires AccessControl with the Auxiliary feature") {
			t.Errorf("NewGroupcast without AccessControl: %v", err)
		}
	})
}

// TestGroupcastGKMMirrorParityMatterJS ports eight of the nine cases of the
// describe "GKM mirror" (GroupcastServerTest.ts:637-947). Not ported:
// "removes auxiliary ACLs of a membership change whose storage commit
// fails" (GroupcastServerTest.ts:762-798).
func TestGroupcastGKMMirrorParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	ctx := context.Background()

	t.Run("propagates Membership keySetId mappings to GKM groupKeyMap", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		if got, want := f.keyMap(t, 1), []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 1, FabricIndex: 1}}; !slices.Equal(got, want) {
			t.Errorf("GroupKeyMap %+v, want %+v", got, want)
		}
		// EpochStartTime0 1 on the wire (core§11.27.7.1.4); matter.js's
		// MATTER_EPOCH_OFFSET_US + 1 is its unix-based internal form.
		ks, err := f.fs.GetGroupKeySet(ctx, 1, 1)
		if err != nil || ks.EpochStart0 != 1 {
			t.Errorf("auto-created key set %+v, %v, want EpochStartTime0 1", ks, err)
		}
	})

	t.Run("preserves legacy group configuration not owned by Groupcast", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.writeKeyMap(t, 1, gkmdef.GroupKeyMapStruct{GroupId: 0x0300, GroupKeySetId: 5})
		if err := f.mgr.AddEndpointForGroup(ctx, 1, 0x0300, 1, new("Legacy")); err != nil {
			t.Fatal(err)
		}
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		km := map[uint16]uint16{}
		for _, e := range f.keyMap(t, 1) {
			km[uint16(e.GroupId)] = e.GroupKeySetId
		}
		if km[0x0300] != 5 || km[0x0001] != 1 {
			t.Errorf("GroupKeyMap %v, want 0x0300→5 and 0x0001→1", km)
		}
		name := func() string {
			for _, e := range f.groupTable(t, 1) {
				if e.GroupId == 0x0300 && e.GroupName != nil {
					return *e.GroupName
				}
			}
			return "<absent>"
		}
		if got := name(); got != "Legacy" {
			t.Errorf("legacy group name %q", got)
		}
		f.join(admin, t, ianaReq(0x0300, []datatype.EndpointNumber{2}, false))
		if got := name(); got != "Legacy" {
			t.Errorf("legacy group name after the Groupcast join %q", got)
		}
	})

	t.Run("shrinks Membership and auxiliary ACLs when groups are removed via the GKM group table", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		req := ianaReq(0x0001, []datatype.EndpointNumber{1}, true)
		req.UseAuxiliaryAcl = boolp(true)
		f.join(admin, t, req)
		if aux := f.auxACL(t, 1); len(aux) != 1 {
			t.Fatalf("auxiliary ACL %+v, want one entry", aux)
		}
		f.clearGroupTable(t, 1)
		if ms := f.membership(t); len(ms) != 0 {
			t.Errorf("membership after the external removal %+v", ms)
		}
		if aux := f.auxACL(t, 1); len(aux) != 0 {
			t.Errorf("auxiliary ACL after the external removal %+v", aux)
		}
	})

	t.Run("membership KeySetId follows the GroupKeyMap link", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		f.writeKeyMap(t, 1)
		if ms := f.membership(t); len(ms) != 1 || ms[0].KeySetId != groups.UnmappedKeySetID {
			t.Errorf("membership after clearing GroupKeyMap %+v, want KeySetId 0xFFFF", ms)
		}
		f.writeKeyMap(t, 1, gkmdef.GroupKeyMapStruct{GroupId: 1, GroupKeySetId: 1})
		if ms := f.membership(t); len(ms) != 1 || ms[0].KeySetId != 1 {
			t.Errorf("membership after restoring GroupKeyMap %+v, want KeySetId 1", ms)
		}
	})

	t.Run("keeps unmapped groups out of the operational group key map", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		f.join(admin, t, ianaReq(0x0002, []datatype.EndpointNumber{1}, false))
		f.writeKeyMap(t, 1, gkmdef.GroupKeyMapStruct{GroupId: 1, GroupKeySetId: 1})
		if m, _ := f.memberOf(t, 1, 0x0002); m.KeySetId != groups.UnmappedKeySetID {
			t.Errorf("group 2 KeySetId %d, want 0xFFFF", m.KeySetId)
		}
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1, 2}, false))
		if ok, _ := f.mgr.HasKeyMapping(ctx, 1, 0x0001); !ok {
			t.Error("group 1 left the operational key map")
		}
		if ok, _ := f.mgr.HasKeyMapping(ctx, 1, 0x0002); ok {
			t.Error("the unmapped group 2 reappeared in the operational key map")
		}
		if !slices.ContainsFunc(f.groupTable(t, 1), func(e gkmdef.GroupInfoMapStruct) bool { return e.GroupId == 0x0002 }) {
			t.Error("the unmapped group lost its endpoints")
		}
	})

	t.Run("Groupcast per-fabric cap aligns with GKM maxGroupsPerFabric", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		gkmCap := uintOf(t)(f.gkm.MatterRead(admin, 0x0002))
		gcMax := uintOf(t)(f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001))
		if gcMax/2 != gkmCap {
			t.Errorf("floor(MaxMembershipCount %d / 2) != MaxGroupsPerFabric %d", gcMax, gkmCap)
		}
	})

	t.Run("mirror fills GKM up to maxGroupsPerFabric without tripping the validator", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		gkmCap := uintOf(t)(f.gkm.MatterRead(admin, 0x0002))
		for i := 1; i <= gkmCap; i++ {
			f.join(admin, t, ianaReq(datatype.GroupID(i), []datatype.EndpointNumber{1}, i == 1)) //nolint:gosec // i ≤ 22
		}
		if n, km := len(f.membership(t)), len(f.keyMap(t, 1)); n != gkmCap || km != gkmCap {
			t.Errorf("membership %d, GroupKeyMap %d, want %d each", n, km, gkmCap)
		}
		_, err := f.gc.MatterInvoke(admin, 0x00, ianaReq(datatype.GroupID(gkmCap+1), []datatype.EndpointNumber{1}, false)) //nolint:gosec // 23
		refusal(t, err, contract.StatusResourceExhausted, "Per-fabric membership limit reached")
	})

	t.Run("direct GKM attribute write still enforces maxGroupsPerFabric", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		gkmCap := uintOf(t)(f.gkm.MatterRead(admin, 0x0002))
		tooMany := make([]gkmdef.GroupKeyMapStruct, 0, gkmCap+1)
		for i := range gkmCap + 1 {
			tooMany = append(tooMany, gkmdef.GroupKeyMapStruct{GroupId: datatype.GroupID(i + 1), GroupKeySetId: 1, FabricIndex: 1}) //nolint:gosec // ≤ 23
		}
		refusal(t, func() error { _, err := f.gkm.MatterWrite(admin, 0x0000, tooMany); return err }(), contract.StatusResourceExhausted, "a fabric maps at most")
	})
}

// TestGroupcastEndpointMirrorParityMatterJS ports two of the three cases of
// the describe "endpoint mirror" (GroupcastServerTest.ts:949-1020). The
// third, "creates the GKM groupTable entry without a GroupName"
// (GroupcastServerTest.ts:974-992), is held by
// TestParityMatterJS_GroupTableNameOfAJoinedGroup.
func TestGroupcastEndpointMirrorParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)

	t.Run("propagates Membership endpoints to GKM groupTable and FabricGroups.endpoints", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0103, []datatype.EndpointNumber{1, 2}, true))
		table := f.groupTable(t, 1)
		if len(table) != 1 || table[0].GroupId != 0x0103 || !slices.Equal(slices.Sorted(slices.Values(table[0].Endpoints)), []datatype.EndpointNumber{1, 2}) {
			t.Errorf("GroupTable %+v, want group 0x0103 on [1 2]", table)
		}
		entries, err := f.mgr.GroupTable(context.Background(), 1)
		if err != nil || len(entries) != 1 || !slices.Equal(entries[0].Endpoints, []datatype.EndpointNumber{1, 2}) {
			t.Errorf("FabricGroups endpoints %+v, %v", entries, err)
		}
	})

	t.Run("removes endpoints from GKM groupTable and FabricGroups when group is left", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0103, []datatype.EndpointNumber{1}, true))
		f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0x0103})
		if table := f.groupTable(t, 1); len(table) != 0 {
			t.Errorf("GroupTable after the leave %+v", table)
		}
		if entries, _ := f.mgr.GroupTable(context.Background(), 1); len(entries) != 0 {
			t.Errorf("FabricGroups endpoints after the leave %+v", entries)
		}
	})
}

// TestGroupcastLegacyRemovalPruneParityMatterJS ports four of the seven
// cases of the describe "legacy removal prune"
// (GroupcastServerTest.ts:1022-1280);
// gkm.removeEndpoint(fabric, 1) — Groups RemoveAllGroups on endpoint 1 —
// is the group state's RemoveEndpoint of endpoint 1 from every group. The
// two cases of a departing fabric are node's
// TestGroupcastFabricRemovalParityMatterJS; the group created through the
// Groups cluster is a subtest of TestGroupcastLeaveGroupParityMatterJS
// ("a Groups-cluster group kept sender-only keeps its policy").
func TestGroupcastLegacyRemovalPruneParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	ctx := context.Background()
	removeAll := func(t *testing.T, f *gcFixture, ep datatype.EndpointNumber) {
		t.Helper()
		if _, err := f.mgr.RemoveEndpoint(ctx, 1, ep, 0, true); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("legacy RemoveAllGroups fully removes a groupcast listener group", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		req := ianaReq(0x0103, []datatype.EndpointNumber{1}, true)
		req.UseAuxiliaryAcl = boolp(true)
		f.join(admin, t, req)
		if aux := f.auxACL(t, 1); len(aux) != 1 {
			t.Fatalf("auxiliary ACL %+v", aux)
		}
		removeAll(t, f, 1)
		if _, ok := f.memberOf(t, 1, 0x0103); ok {
			t.Error("the group is still a member")
		}
		if _, ok := f.gcProps(t, 1)[0x0103]; ok {
			t.Error("the group kept its groupProperties")
		}
		for _, e := range f.auxACL(t, 1) {
			if slices.Contains(e.Subjects.Value, 0x0103) {
				t.Errorf("auxiliary ACL entry of the removed group: %+v", e)
			}
		}
	})

	t.Run("legacy RemoveAllGroups does not touch a sender-only group", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0104, []datatype.EndpointNumber{}, true))
		f.join(admin, t, ianaReq(0x0103, []datatype.EndpointNumber{1}, false))
		removeAll(t, f, 1)
		if _, ok := f.memberOf(t, 1, 0x0104); !ok {
			t.Error("the sender-only group left")
		}
		if _, ok := f.memberOf(t, 1, 0x0103); ok {
			t.Error("the listener group stayed")
		}
	})

	t.Run("leaveGroup keeps a Sender-feature group as sender-only after emptying its endpoints", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0106, []datatype.EndpointNumber{1}, true))
		f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0x0106, Endpoints: new([]datatype.EndpointNumber{1})})
		if _, ok := f.memberOf(t, 1, 0x0106); !ok {
			t.Error("the group left instead of staying sender-only")
		}
	})

	t.Run("a no-op leaveGroup on an already sender-only group does not leak a stale retained mark", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0107, []datatype.EndpointNumber{}, true))
		f.invoke(admin, 0x01, groupcastdef.LeaveGroupRequest{GroupId: 0x0107, Endpoints: new([]datatype.EndpointNumber{9})})
		f.join(admin, t, ianaReq(0x0107, []datatype.EndpointNumber{1}, false))
		f.clearGroupTable(t, 1)
		if _, ok := f.memberOf(t, 1, 0x0107); ok {
			t.Error("the externally removed group stayed a member")
		}
		if _, ok := f.gcProps(t, 1)[0x0107]; ok {
			t.Error("the externally removed group kept its groupProperties")
		}
	})
}

// TestGroupcastPerFabricQuotaFillParityMatterJS ports "two fabrics each
// fill to quota using full M_max (even alignment, no spillover)"
// (GroupcastServerTest.ts:1406-1449).
func TestGroupcastPerFabricQuotaFillParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("two fabrics each fill to quota using full M_max (even alignment, no spillover)", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 2)
		maxCount := uintOf(t)(f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001))
		quota := maxCount / 2
		if 2*quota != maxCount {
			t.Fatalf("MaxMembershipCount %d is odd", maxCount)
		}
		fill := func(fabric datatype.FabricIndex, start int) {
			for i := range quota {
				f.join(as(fabric, 5), t, ianaReq(datatype.GroupID(start+i), []datatype.EndpointNumber{1}, i == 0)) //nolint:gosec // ≤ 44
			}
		}
		fill(1, 1)
		fill(2, quota+1)
		if n := len(f.membership(t)); n != maxCount {
			t.Errorf("membership %d, want %d", n, maxCount)
		}
		_, err := f.gc.MatterInvoke(as(1, 5), 0x00, ianaReq(datatype.GroupID(2*quota+1), []datatype.EndpointNumber{1}, false)) //nolint:gosec // 45
		refusal(t, err, contract.StatusResourceExhausted, "Per-fabric membership limit reached")
	})
}

// TestGroupcastMembershipLimitFollowsTheGroupLimit: MaxMembershipCount is twice
// GroupKeyManagement's MaxGroupsPerFabric and at least 10, MaxMcastAddrCount the
// same unless it is set, and JoinGroup admits a fabric's groups up to that
// limit. Mirrors the relation matter.js states for its two constants
// (packages/node/src/behaviors/groupcast/GroupcastServer.ts:953-960 at
// 2fc8945be: maxMembershipCount and maxMcastAddrCount 44, twice 22).
func TestGroupcastMembershipLimitFollowsTheGroupLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		groups, mcast, wantMembers, wantMcast uint16
	}{
		{0, 0, 44, 44},
		{30, 0, 60, 60},
		{30, 7, 60, 7},
		{4, 0, 10, 10},
		{65535, 0, 65534, 65534},
	} {
		f := newGCFixtureLimited(t, 1, tc.groups, func(cfg *core.GroupcastConfig) { cfg.MaxMcastAddrCount = tc.mcast })
		read := func(attr datatype.AttributeID) uint16 {
			return uint16(uintOf(t)(f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)))
		}
		if members, mcast := read(0x0001), read(0x0002); members != tc.wantMembers || mcast != tc.wantMcast {
			t.Errorf("MaxGroupsPerFabric %d, MaxMcastAddrCount %d: %d and %d, want %d and %d", tc.groups, tc.mcast, members, mcast, tc.wantMembers, tc.wantMcast)
		}
	}
	admin := as(1, 5)
	f := newGCFixtureLimited(t, 1, 23, nil)
	for id := range datatype.GroupID(23) {
		f.join(admin, t, ianaReq(id+1, []datatype.EndpointNumber{1}, id == 0))
	}
	if n := len(f.membership(t)); n != 23 {
		t.Errorf("%d memberships, want the 23 the raised limit admits", n)
	}
}

// TestGroupcastMaxMcastAddrCountParityMatterJS ports the describe
// "MaxMcastAddrCount" (GroupcastServerTest.ts:1628-1675 at 2fc8945be) on a server
// configured with MaxMcastAddrCount 4, as matter.js's
// `groupcast: { maxMcastAddrCount: 4 }`.
func TestGroupcastMaxMcastAddrCountParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	nodeWithAddrLimit := func(t *testing.T) (*gcFixture, func(groupID datatype.GroupID, policy groupcastdef.MulticastAddrPolicyEnum) error) {
		t.Helper()
		f := newGCFixtureWith(t, 1, func(cfg *core.GroupcastConfig) { cfg.MaxMcastAddrCount = 4 })
		join := func(groupID datatype.GroupID, policy groupcastdef.MulticastAddrPolicyEnum) error {
			req := ianaReq(groupID, []datatype.EndpointNumber{1}, groupID == 1)
			req.McastAddrPolicy = new(policy)
			_, err := f.gc.MatterInvoke(admin, 0x00, req)
			return err
		}
		for _, id := range []uint16{1, 2, 3} {
			if err := join(datatype.GroupID(id), groupcastdef.MulticastAddrPolicyPerGroup); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []uint16{4, 5} {
			if err := join(datatype.GroupID(id), groupcastdef.MulticastAddrPolicyIanaAddr); err != nil {
				t.Fatal(err)
			}
		}
		if used := uintOf(t)(f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)); used != 4 {
			t.Fatalf("UsedMcastAddrCount %d, want 4", used)
		}
		return f, join
	}

	t.Run("rejects a new per-group address beyond the limit and accepts another IANA group", func(t *testing.T) {
		t.Parallel()
		f, join := nodeWithAddrLimit(t)
		refusal(t, join(6, groupcastdef.MulticastAddrPolicyPerGroup), contract.StatusResourceExhausted, "MaxMcastAddrCount limit reached")
		if err := join(6, groupcastdef.MulticastAddrPolicyIanaAddr); err != nil {
			t.Fatalf("another IANA group: %v", err)
		}
		if used := uintOf(t)(f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)); used != 4 {
			t.Errorf("UsedMcastAddrCount %d, want 4", used)
		}
	})

	t.Run("rejects switching an existing group to a per-group address beyond the limit", func(t *testing.T) {
		t.Parallel()
		f, join := nodeWithAddrLimit(t)
		refusal(t, join(5, groupcastdef.MulticastAddrPolicyPerGroup), contract.StatusResourceExhausted, "MaxMcastAddrCount limit reached")
		if used := uintOf(t)(f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)); used != 4 {
			t.Errorf("UsedMcastAddrCount %d, want 4", used)
		}
	})
}

// TestGroupcastTestingDurationParityMatterJS ports the describe
// "groupcastTesting duration" (GroupcastServerTest.ts:1798-1836) on a fake
// clock, MockTime.
func TestGroupcastTestingDurationParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	withClock := func(t *testing.T) (*gcFixture, *clocktest.Fake) {
		t.Helper()
		clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		f := newGCFixtureWith(t, 1, func(cfg *core.GroupcastConfig) { cfg.TestingTimer, cfg.Clock = nil, clk })
		return f, clk
	}
	underTest := func(t *testing.T, f *gcFixture) int {
		t.Helper()
		return uintOf(t)(f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004))
	}
	runTesting := func(t *testing.T, f *gcFixture, op uint8, seconds *uint16) {
		t.Helper()
		if _, st := f.invoke(admin, 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(op), DurationSeconds: seconds}); st != contract.StatusSuccess {
			t.Fatal(st)
		}
	}

	t.Run("ends testing with the fabric under test", func(t *testing.T) { // no case of matter.js
		t.Parallel()
		f, clk := withClock(t)
		runTesting(t, f, 1, nil)
		if err := f.gc.MatterDropFabric(t.Context(), 2); err != nil || underTest(t, f) != 1 || !slices.Equal(f.gc.MatterHeldFabrics(), []datatype.FabricIndex{1}) {
			t.Fatalf("after another fabric's drop: under test %d, held %v, %v", underTest(t, f), f.gc.MatterHeldFabrics(), err)
		}
		if err := f.gc.MatterDropFabric(t.Context(), 1); err != nil || underTest(t, f) != 0 || len(f.gc.MatterHeldFabrics()) != 0 {
			t.Fatalf("after the drop: under test %d, held %v, %v", underTest(t, f), f.gc.MatterHeldFabrics(), err)
		}
		// The dropped period's timer does not end the next one.
		clk.Advance(30 * time.Second)
		runTesting(t, f, 1, nil)
		clk.Advance(45 * time.Second)
		if got := underTest(t, f); got != 1 {
			t.Errorf("FabricUnderTest 45 s into the next period %d, want 1", got)
		}
	})

	t.Run("ends testing after 60 seconds when the request omits the duration", func(t *testing.T) {
		t.Parallel()
		f, clk := withClock(t)
		runTesting(t, f, 1, nil)
		if got := underTest(t, f); got != 1 {
			t.Fatalf("FabricUnderTest %d, want 1", got)
		}
		clk.Advance(59 * time.Second)
		if got := underTest(t, f); got != 1 {
			t.Errorf("FabricUnderTest after 59 s %d, want 1", got)
		}
		clk.Advance(time.Second)
		if got := underTest(t, f); got != 0 {
			t.Errorf("FabricUnderTest after 60 s %d, want none", got)
		}
	})

	t.Run("ends testing after the duration of the latest request once disabled and enabled again", func(t *testing.T) {
		t.Parallel()
		f, clk := withClock(t)
		runTesting(t, f, 1, u16p(10))
		clk.Advance(5 * time.Second)
		runTesting(t, f, 0, nil)
		runTesting(t, f, 1, u16p(100))
		clk.Advance(10 * time.Second)
		if got := underTest(t, f); got != 1 {
			t.Errorf("FabricUnderTest 10 s into the second period %d, want 1", got)
		}
		clk.Advance(90 * time.Second)
		if got := underTest(t, f); got != 0 {
			t.Errorf("FabricUnderTest after the second period %d, want none", got)
		}
	})
}

// TestGroupcastTestingEventsParityMatterJS ports the describe
// "groupcastTesting events" (GroupcastServerTest.ts:1838-2249).
// SessionManager.emitGroupMessage is the group state's ReportGroupMessage;
// its sourceIp "fe80::1%en0" arrives here without the zone, which the
// receive path keeps in the UDP address, not the IP.
func TestGroupcastTestingEventsParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	iana := groups.IANAGroupcastAddress.To16()
	enable := func(t *testing.T, f *gcFixture, fabric datatype.FabricIndex) {
		t.Helper()
		if _, st := f.invoke(as(fabric, 5), 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(1), DurationSeconds: u16p(60)}); st != contract.StatusSuccess {
			t.Fatal(st)
		}
		f.emitter.take()
	}
	events := func(f *gcFixture) []groupcastdef.GroupcastTestingEvent {
		var out []groupcastdef.GroupcastTestingEvent
		for _, e := range f.emitter.take() {
			if e.cluster == 0x0065 && e.event == 0 {
				out = append(out, e.data.(groupcastdef.GroupcastTestingEvent))
			}
		}
		return out
	}
	allowed := true

	t.Run("derives multicast destination and source addresses for testing events", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		enable(t, f, 1)
		f.mgr.ReportGroupMessage(groups.GroupMessageEvent{
			Result: groupcastdef.GroupcastTestResultSuccess, FabricIndex: 1, GroupID: 1, HasGroupID: true,
			SourceIP: net.ParseIP("fd00::1"), HasEndpoint: true, EndpointID: 1, AccessAllowed: &allowed,
		})
		f.mgr.ReportGroupMessage(groups.GroupMessageEvent{
			Result: groupcastdef.GroupcastTestResultNoAvailableKey, HeaderGroupID: 1, HasHeaderGroupID: true, SourceIP: net.ParseIP("fe80::1"),
		})
		f.mgr.ReportGroupMessage(groups.GroupMessageEvent{Result: groupcastdef.GroupcastTestResultNoAvailableKey, SourceIP: net.ParseIP("fd00::2")})
		evs := events(f)
		if len(evs) != 3 {
			t.Fatalf("events %+v, want 3", evs)
		}
		if e := evs[2]; e.GroupcastTestResult != groupcastdef.GroupcastTestResultNoAvailableKey || e.GroupId != nil || !addressIs(e.DestinationIpAddress, iana) {
			t.Errorf("event 2 %+v", e)
		}
		if e := evs[0]; e.GroupcastTestResult != groupcastdef.GroupcastTestResultSuccess || e.GroupId == nil || *e.GroupId != 1 || e.AccessAllowed == nil || !*e.AccessAllowed ||
			!addressIs(e.SourceIpAddress, net.ParseIP("fd00::1").To16()) || !addressIs(e.DestinationIpAddress, iana) {
			t.Errorf("event 0 %+v", e)
		}
		if e := evs[1]; e.GroupcastTestResult != groupcastdef.GroupcastTestResultNoAvailableKey || e.GroupId != nil ||
			!addressIs(e.SourceIpAddress, net.ParseIP("fe80::1").To16()) || !addressIs(e.DestinationIpAddress, iana) {
			t.Errorf("event 1 %+v", e)
		}
	})

	// The cases of GroupcastServerTest.ts:1955-2191 at 2fc8945be on two
	// fabrics, the first under test (twoFabricTestingNode,
	// :1910-1936). A message no candidate key passed names no fabric; the
	// one under test gets the event, with the result
	// GroupMessageRejection.resultFor gives it, without its group id, from
	// the address of the fabric that owns the group id
	// (GroupcastServer.ts:530-538, :565-571 at 2fc8945be).
	twoFabrics := func(t *testing.T) *gcFixture {
		t.Helper()
		f := newGCFixture(t, 2)
		enable(t, f, 1)
		return f
	}
	// joinOn is joinGroup (GroupcastServerTest.ts:1938-1953 at 2fc8945be): endpoint 1,
	// key set 1, TEST_KEY, the given policy.
	joinOn := func(t *testing.T, f *gcFixture, fabric datatype.FabricIndex, group datatype.GroupID, policy groupcastdef.MulticastAddrPolicyEnum) {
		t.Helper()
		f.join(as(fabric, 5), t, groupcastdef.JoinGroupRequest{GroupId: group, Endpoints: []datatype.EndpointNumber{1}, KeySetId: 1, Key: new(testKey), McastAddrPolicy: new(policy)})
		f.emitter.take()
	}
	rejection := func(candidates []datatype.FabricIndex, group datatype.GroupID, owner uint8) groups.GroupMessageEvent {
		return groups.GroupMessageEvent{
			Result: groupcastdef.GroupcastTestResultNoAvailableKey, CandidateFabrics: candidates,
			HeaderGroupID: group, HasHeaderGroupID: true, HeaderGroupFabricIndex: datatype.FabricIndex(owner), SourceIP: net.ParseIP("fd00::1"),
		}
	}

	t.Run("drops authenticated messages of another fabric", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		for _, fabric := range []uint8{2, 1} {
			for _, result := range []groupcastdef.GroupcastTestResultEnum{groupcastdef.GroupcastTestResultSuccess, groupcastdef.GroupcastTestResultMessageReplay} {
				f.mgr.ReportGroupMessage(groups.GroupMessageEvent{
					Result: result, FabricIndex: datatype.FabricIndex(fabric), GroupID: 1, HasGroupID: true, SourceIP: net.ParseIP("fd00::1"),
				})
			}
		}
		evs := events(f)
		if len(evs) != 2 || evs[0].FabricIndex != 1 || evs[0].GroupcastTestResult != groupcastdef.GroupcastTestResultSuccess ||
			evs[1].FabricIndex != 1 || evs[1].GroupcastTestResult != groupcastdef.GroupcastTestResultMessageReplay {
			t.Errorf("events %+v, want Success and MessageReplay of fabric 1", evs)
		}
	})

	t.Run("reports a message without candidate key on the fabric under test although another fabric's key named the group", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		f.mgr.ReportGroupMessage(rejection(nil, 1, 2))
		evs := events(f)
		if len(evs) != 1 || evs[0].FabricIndex != 1 || evs[0].GroupcastTestResult != groupcastdef.GroupcastTestResultNoAvailableKey ||
			evs[0].GroupId != nil || !addressIs(evs[0].DestinationIpAddress, iana) {
			t.Errorf("events %+v, want one NoAvailableKey on fabric 1 from the IANA address", evs)
		}
	})

	t.Run("reports failed authentication only to a fabric whose key was a candidate", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		for _, candidates := range [][]datatype.FabricIndex{{2}, {2, 1}} {
			f.mgr.ReportGroupMessage(rejection(candidates, 1, 0))
		}
		evs := events(f)
		if len(evs) != 2 || evs[0].GroupcastTestResult != groupcastdef.GroupcastTestResultNoAvailableKey || evs[1].GroupcastTestResult != groupcastdef.GroupcastTestResultFailedAuth ||
			evs[0].FabricIndex != 1 || evs[1].FabricIndex != 1 || evs[0].GroupId != nil || evs[1].GroupId != nil {
			t.Errorf("events %+v, want NoAvailableKey then FailedAuth on fabric 1 without a group id", evs)
		}
	})

	t.Run("does not use the fabric under test's address for a group id that another fabric owns", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		joinOn(t, f, 1, 1, groupcastdef.MulticastAddrPolicyPerGroup)
		f.mgr.ReportGroupMessage(rejection([]datatype.FabricIndex{1}, 1, 2))
		if evs := events(f); len(evs) != 1 || !addressIs(evs[0].DestinationIpAddress, iana) {
			t.Errorf("events %+v, want one from the IANA address", evs)
		}
	})

	t.Run("derives the arrival address from the fabric that owns the group id", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		joinOn(t, f, 1, 1, groupcastdef.MulticastAddrPolicyIanaAddr)
		joinOn(t, f, 2, 1, groupcastdef.MulticastAddrPolicyPerGroup)
		f.mgr.ReportGroupMessage(rejection([]datatype.FabricIndex{1}, 1, 2))
		addr, err := f.mgr.MulticastAddressFor(context.Background(), 2, 1)
		if err != nil || addr.Equal(groups.IANAGroupcastAddress) {
			t.Fatalf("fabric 2's address for group 1: %v, %v", addr, err)
		}
		if evs := events(f); len(evs) != 1 || !addressIs(evs[0].DestinationIpAddress, addr.To16()) {
			t.Errorf("events %+v, want one from %v", evs, addr)
		}
	})

	t.Run("uses the shared IANA address when the fabric that owns the group id no longer exists", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		if err := f.fs.RemoveFabric(context.Background(), 2); err != nil {
			t.Fatal(err)
		}
		f.mgr.ForgetFabric(2)
		f.mgr.ReportGroupMessage(rejection([]datatype.FabricIndex{1}, 1, 2))
		if evs := events(f); len(evs) != 1 || !addressIs(evs[0].DestinationIpAddress, iana) {
			t.Errorf("events %+v, want one from the IANA address", evs)
		}
	})

	t.Run("reports a received datagram that a key of another group authenticated as failed authentication", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		joinOn(t, f, 1, 1, groupcastdef.MulticastAddrPolicyPerGroup)
		other := []byte{0xf0, 0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8, 0xf9, 0xfa, 0xfb, 0xfc, 0xfd, 0xfe, 0xff}
		f.join(as(1, 5), t, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{1}, KeySetId: 2, Key: new(other), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyPerGroup)})
		f.emitter.take()
		// Group 1 has no mapping to key set 2, so that key authenticates
		// no message for it.
		msg, err := f.mgr.Decode(context.Background(), gcSealGroup(t, f, 1, other, 1, 0x1000, 0x1234))
		var rejected *groups.DecodeError
		if msg != nil || !errors.As(err, &rejected) {
			t.Fatalf("Decode = %+v, %v; want a DecodeError", msg, err)
		}
		f.mgr.ReportGroupMessage(rejected.Event(net.ParseIP("fd00::1")))
		addr, err := f.mgr.MulticastAddressFor(context.Background(), 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		evs := events(f)
		if len(evs) != 1 || evs[0].GroupcastTestResult != groupcastdef.GroupcastTestResultFailedAuth || evs[0].GroupId != nil ||
			evs[0].FabricIndex != 1 || !addressIs(evs[0].DestinationIpAddress, addr.To16()) {
			t.Errorf("events %+v, want one FailedAuth on fabric 1 without a group id from %v", evs, addr)
		}
	})

	// Without a fabric in a plain header, the address is derived for the
	// fabric under test.
	t.Run("derives the arrival address of an unauthenticated plain header group id from the fabric under test", func(t *testing.T) {
		t.Parallel()
		f := twoFabrics(t)
		joinOn(t, f, 1, 1, groupcastdef.MulticastAddrPolicyPerGroup)
		f.mgr.ReportGroupMessage(rejection(nil, 1, 0))
		addr, err := f.mgr.MulticastAddressFor(context.Background(), 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if evs := events(f); len(evs) != 1 || !addressIs(evs[0].DestinationIpAddress, addr.To16()) {
			t.Errorf("events %+v, want one from %v", evs, addr)
		}
	})

	t.Run("derives the destination from each group's policy when groups share a key set", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		perGroup := ianaReq(0x0002, []datatype.EndpointNumber{1}, false)
		perGroup.McastAddrPolicy = new(groupcastdef.MulticastAddrPolicyPerGroup)
		f.join(admin, t, perGroup)
		enable(t, f, 1)
		for _, gid := range []uint16{1, 2} {
			f.mgr.ReportGroupMessage(groups.GroupMessageEvent{
				Result: groupcastdef.GroupcastTestResultSuccess, FabricIndex: 1, GroupID: datatype.GroupID(gid), HasGroupID: true,
				SourceIP: net.ParseIP("fd00::1"), HasEndpoint: true, EndpointID: 1, AccessAllowed: &allowed,
			})
		}
		addr, err := f.mgr.MulticastAddressFor(context.Background(), 1, 0x0002)
		if err != nil || addr.Equal(groups.IANAGroupcastAddress) {
			t.Fatalf("per-group address %v, %v", addr, err)
		}
		evs := events(f)
		if len(evs) != 2 || !addressIs(evs[0].DestinationIpAddress, iana) || !addressIs(evs[1].DestinationIpAddress, addr.To16()) {
			t.Errorf("destinations %+v, want [IANA, %v]", evs, addr)
		}
	})

	// The group's own address only when the group table holds endpoints
	// for it — the address the node joined; a sender-only PerGroup group
	// was never joined, so its message most likely arrived on the IANA
	// address. Mirrors matter.js GroupcastServer.ts:565-571 at 2fc8945be
	// (#arrivalAddress, `!groups.endpoints.has(groupId)`).
	t.Run("a sender-only group's message arrives on the IANA address", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		if _, st := f.invoke(admin, 0x00, groupcastdef.JoinGroupRequest{
			GroupId: 2, Endpoints: []datatype.EndpointNumber{}, KeySetId: 1, Key: new(testKey), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyPerGroup),
		}); st != contract.StatusSuccess {
			t.Fatalf("sender-only PerGroup join: %v", st)
		}
		enable(t, f, 1)
		f.mgr.ReportGroupMessage(groups.GroupMessageEvent{
			Result: groupcastdef.GroupcastTestResultSuccess, FabricIndex: 1, GroupID: 2, HasGroupID: true,
			SourceIP: net.ParseIP("fd00::1"), AccessAllowed: &allowed,
		})
		evs := events(f)
		if len(evs) != 1 || !addressIs(evs[0].DestinationIpAddress, iana) {
			t.Errorf("events %+v, want one from the IANA address", evs)
		}
	})
}

// gcSealGroup is groupDatagram of matter.js packages/protocol/test/session/
// group-datagrams.ts:37-89 at 2fc8945be for fabric's key epochKey: a
// privacy group message to groupID from source with counter, an initiator
// payload header (exchange 0x1234, protocol 1, opcode 8) and no payload,
// as GroupcastServerTest.ts:2114-2149 encodes it.
func gcSealGroup(t *testing.T, f *gcFixture, fabric datatype.FabricIndex, epochKey []byte, groupID datatype.GroupID, counter datatype.MessageCounter, source uint64) []byte {
	t.Helper()
	rec, err := f.fs.GetFabric(context.Background(), fabric)
	if err != nil {
		t.Fatal(err)
	}
	op, err := groups.OperationalKey(epochKey, rec.CompressedID)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := groups.SessionID(op)
	if err != nil {
		t.Fatal(err)
	}
	privacyKey, err := groups.PrivacyKey(op)
	if err != nil {
		t.Fatal(err)
	}
	hdr := message.Header{
		SessionID: sid, MessageCounter: counter, HasSourceNodeID: true, SourceNodeID: source,
		DestSize: message.DestGroup, DestGroupID: uint16(groupID), SessionType: message.SessionGroup, Privacy: true,
	}
	ph := message.ProtocolHeader{Initiator: true, Opcode: 0x08, ExchangeID: 0x1234, ProtocolID: 0x0001}
	raw, ct, err := channel.EncryptGroup(op, datatype.NodeID(source), hdr, headerBytes(ph))
	if err != nil {
		t.Fatal(err)
	}
	if raw, err = channel.ObfuscateGroupHeader(privacyKey, sid, raw, ct); err != nil {
		t.Fatal(err)
	}
	return append(slices.Clone(raw), ct...)
}

// TestGroupcastDerivedMembershipParityMatterJS ports the server-side cases
// of the describe "derived membership" (GroupcastServerTest.ts:2252-2275,
// GroupcastServerTest.ts:2310-2334, GroupcastServerTest.ts:2479-2501); the reload cases run in node/.
func TestGroupcastDerivedMembershipParityMatterJS(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)

	t.Run("derives Membership from groupProperties + GKM tables", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		req := ianaReq(0x0102, []datatype.EndpointNumber{1}, true)
		req.KeySetId, req.UseAuxiliaryAcl = 3, boolp(true)
		f.join(admin, t, req)
		m, ok := f.memberOf(t, 1, 0x0102)
		if !ok || !slices.Equal(*m.Endpoints, []datatype.EndpointNumber{1}) || m.KeySetId != 3 || !*m.HasAuxiliaryAcl || m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyIanaAddr {
			t.Errorf("membership %+v (%v)", m, ok)
		}
	})

	t.Run("legacy-only group appears in Membership with default flags", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		if err := f.mgr.AddEndpointForGroup(context.Background(), 1, 0x0201, 1, new("Legacy")); err != nil {
			t.Fatal(err)
		}
		f.writeKeyMap(t, 1, gkmdef.GroupKeyMapStruct{GroupId: 0x0201, GroupKeySetId: 5})
		if _, ok := f.gcProps(t, 1)[0x0201]; ok {
			t.Fatal("a legacy group has groupProperties")
		}
		m, ok := f.memberOf(t, 1, 0x0201)
		if !ok || m.McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup || *m.HasAuxiliaryAcl {
			t.Errorf("membership %+v (%v), want PerGroup without auxiliary ACL", m, ok)
		}
	})

	t.Run("Membership$Changed fires on join", func(t *testing.T) {
		t.Parallel()
		f := newGCFixture(t, 1)
		var fired atomic.Bool
		unsub := f.gc.OnMatterValueChanged(func(_ context.Context) { fired.Store(true) })
		defer unsub()
		f.join(admin, t, ianaReq(0x0001, []datatype.EndpointNumber{1}, true))
		if !fired.Load() {
			t.Error("no change notification on JoinGroup")
		}
	})
}
