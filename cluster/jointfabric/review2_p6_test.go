// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package jointfabric

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// tableOf is a fabric table holding one fabric of index idx whose root
// public key is root.
func tableOf(idx datatype.FabricIndex, root byte) *fakeFabrics {
	return &fakeFabrics{fabrics: []store.FabricRecord{{FabricIndex: idx, FabricID: datatype.FabricID(0xF0 + uint64(idx)), RootPublicKey: []byte{4, root}}}}
}

// anchorAt attaches a fabric table holding idx and records idx as the
// anchor, its identity taken from the table.
func anchorAt(t *testing.T, d *Datastore, idx datatype.FabricIndex) {
	t.Helper()
	d.AttachNode(tableOf(idx, 0xA), nil)
	mustOK(t, d.SetAnchorFabricIndex(t.Context(), idx))
}

// peerOf is a request of a node of the fabric over CASE.
func peerOf(fabric datatype.FabricIndex) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: 0x77, FabricFiltered: true})
}

// TestDatastoreCommandsAreTheAnchorFabrics: every
// command of a request of a fabric other than the anchor fabric, or of
// any fabric while none is recorded, answers UNSUPPORTED_ACCESS before
// it runs; the anchor fabric's and the host's calls run. The loop over
// the whole command table is the guard for a command added later.
func TestDatastoreCommandsAreTheAnchorFabrics(t *testing.T) {
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	d := newStore(t, &refreshSync{trackingSync: newTrackingSync()})
	for id := range d.commandTable() {
		if _, err := d.MatterInvoke(peerOf(2), id, nil); statusOf(err) != contract.StatusUnsupportedAccess {
			t.Errorf("command 0x%02X without an anchor: %v", id, err)
		}
	}
	anchorAt(t, d, 1)
	for id := range d.commandTable() {
		if _, err := d.MatterInvoke(peerOf(2), id, nil); statusOf(err) != contract.StatusUnsupportedAccess {
			t.Errorf("command 0x%02X of fabric 2: %v", id, err)
		}
	}
	_, err := d.MatterInvoke(peerOf(2), dsdef.CmdAddPendingNode, dsdef.AddPendingNodeRequest{NodeId: 9, FriendlyName: "theirs"})
	if statusOf(err) != contract.StatusUnsupportedAccess || len(d.NodeList()) != 0 {
		t.Fatalf("AddPendingNode of fabric 2: %v, nodes %v", err, d.NodeList())
	}
	if _, err := d.MatterInvoke(peerOf(1), dsdef.CmdAddPendingNode, dsdef.AddPendingNodeRequest{NodeId: 9, FriendlyName: "ours"}); err != nil {
		t.Fatalf("AddPendingNode of the anchor fabric: %v", err)
	}
	if _, err := d.MatterInvoke(ctx, dsdef.CmdAddPendingNode, dsdef.AddPendingNodeRequest{NodeId: 10, FriendlyName: "host"}); err != nil {
		t.Fatalf("AddPendingNode of the host: %v", err)
	}
	if n := len(d.NodeList()); n != 2 {
		t.Fatalf("%d nodes", n)
	}
}

// keySetSync reports key sets of the refreshed node.
type keySetSync struct {
	*refreshSync
	ids    []uint16
	keySet func(id uint16) dsdef.DatastoreGroupKeySetStruct
	onEPs  func()
}

func (p *keySetSync) FetchGroupKeySetList(context.Context, datatype.NodeID) ([]uint16, error) {
	return p.ids, nil
}

func (p *keySetSync) FetchGroupKeySet(_ context.Context, _ datatype.NodeID, id uint16) (dsdef.DatastoreGroupKeySetStruct, error) {
	return p.keySet(id), nil
}

func (p *keySetSync) FetchEndpointList(ctx context.Context, n datatype.NodeID) ([]dsdef.DatastoreEndpointEntryStruct, error) {
	if p.onEPs != nil {
		p.onEPs()
	}
	return p.refreshSync.FetchEndpointList(ctx, n)
}

// TestRefreshKeepsTheDatastoresKeys: a refresh replaces none of the
// datastore's keys — a KeySetRead's null keys erase nothing, a node's own
// key substitutes nothing — adopts no key set the datastore does not
// hold, and enrols the node as no recipient of a key set on its own
// say-so (NodeKeySetList unchanged).
func TestRefreshKeepsTheDatastoresKeys(t *testing.T) {
	ctx := t.Context()
	null := spec.Nullable[[]byte]{Null: true}
	p := &keySetSync{refreshSync: &refreshSync{trackingSync: newTrackingSync()}, ids: []uint16{5, 600}}
	p.keySet = func(id uint16) dsdef.DatastoreGroupKeySetStruct {
		if id == 5 {
			return dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: 5, EpochKey0: null, EpochKey1: null, EpochKey2: null}
		}
		return dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: id, EpochKey0: spec.Nullable[[]byte]{Value: []byte("node-chosen-key!")}, EpochKey1: null, EpochKey2: null}
	}
	d := newStore(t, p)
	key := make([]byte, 16)
	key[0] = 0xAA
	mustOK(t, d.AddGroupKeySetEntry(ctx, dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: 5, GroupKeySecurityPolicy: dsdef.DatastoreGroupKeySecurityPolicyTrustFirst, EpochKey0: spec.Nullable[[]byte]{Value: key}, EpochKey1: spec.Nullable[[]byte]{Null: true}, EpochKey2: spec.Nullable[[]byte]{Null: true}}))
	mustOK(t, d.AddPendingNode(ctx, 7, "n"))
	mustOK(t, d.RefreshNode(ctx, 7))
	list := d.GroupKeySetList()
	if len(list) != 1 || list[0].GroupKeySetId != 5 || list[0].EpochKey0.Null || list[0].EpochKey0.Value[0] != 0xAA {
		t.Fatalf("GroupKeySetList after the refresh: %+v", list)
	}
	if nks := d.NodeKeySetList(); len(nks) != 0 {
		t.Fatalf("NodeKeySetList after the refresh: %+v", nks)
	}
}

// TestRefreshAfterTheWipe: the anchor fabric's removal while a refresh
// runs ends the refresh; nothing it fetched lands in the wiped tables.
func TestRefreshAfterTheWipe(t *testing.T) {
	ctx := t.Context()
	p := &keySetSync{refreshSync: &refreshSync{trackingSync: newTrackingSync()}, ids: []uint16{7}}
	p.keySet = func(id uint16) dsdef.DatastoreGroupKeySetStruct {
		return dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: id, EpochKey0: spec.Nullable[[]byte]{Value: []byte("0123456789abcdef")}}
	}
	p.endpointsToFetch = []dsdef.DatastoreEndpointEntryStruct{{EndpointId: 1}}
	p.acls = []dsdef.DatastoreACLEntryStruct{{ListId: 40, AclEntry: viewCASE}}
	d := newStore(t, p)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 1))
	mustOK(t, d.AddPendingNode(ctx, 5, "n"))
	p.onEPs = func() { mustOK(t, d.MatterDropFabric(ctx, 1)) }
	if err := d.RefreshNode(ctx, 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RefreshNode across the wipe: %v", err)
	}
	if len(d.NodeList())+len(d.NodeEndpointList())+len(d.NodeACLList())+len(d.GroupKeySetList()) != 0 {
		t.Fatalf("after the wipe: nodes %d endpoints %d ACLs %d key sets %d",
			len(d.NodeList()), len(d.NodeEndpointList()), len(d.NodeACLList()), len(d.GroupKeySetList()))
	}
}

// TestDatastoreIsFabricScopedState: the datastore is the state of the
// anchor fabric alone — it names that fabric as held, and only the removal of
// that fabric wipes it.
func TestDatastoreIsFabricScopedState(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	var s contract.FabricScopedState = d
	if held := s.MatterHeldFabrics(); len(held) != 0 {
		t.Fatalf("held %v without an anchor", held)
	}
	mustOK(t, d.SetAnchorFabricIndex(ctx, 3))
	mustOK(t, d.AddPendingNode(ctx, 9, "n"))
	if held := s.MatterHeldFabrics(); len(held) != 1 || held[0] != 3 {
		t.Fatalf("held %v", held)
	}
	mustOK(t, s.MatterDropFabric(ctx, 4))
	if len(d.NodeList()) != 1 {
		t.Fatal("another fabric's removal wiped the datastore")
	}
	mustOK(t, s.MatterDropFabric(ctx, 3))
	if len(d.NodeList()) != 0 || len(s.MatterHeldFabrics()) != 0 {
		t.Fatal("the anchor fabric's removal left the datastore")
	}
}

// TestAdministratorFabricIndexAfterRemoval: the anchor fabric's removal
// sets AdministratorFabricIndex null, and the next anchor fabric is
// taken at its commissioning.
func TestAdministratorFabricIndexAfterRemoval(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
	anchor := newJFFabric(t, 4, adminCAT, anchorCAT)
	fx.a.AttachNode(&fakeFabrics{
		fabrics: []store.FabricRecord{fx.f.record(), anchor.record()},
		ids:     map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}, 4: {NOC: anchor.noc}},
	}, fx.window)
	fx.a.OnCommissioningComplete(ctx, 3)
	if got := fx.a.administratorFabricIndex(); got != 4 {
		t.Fatalf("AdministratorFabricIndex %d", got)
	}
	if err := fx.a.MatterDropFabric(ctx, 4); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	mustOK(t, d.MatterDropFabric(ctx, 4))
	if got := fx.a.administratorFabricIndex(); got != 0 {
		t.Fatalf("AdministratorFabricIndex %d after its fabric's removal", got)
	}
	next := newJFFabric(t, 5, adminCAT, anchorCAT)
	fx.a.AttachNode(&fakeFabrics{
		fabrics: []store.FabricRecord{fx.f.record(), next.record()},
		ids:     map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}, 5: {NOC: next.noc}},
	}, fx.window)
	fx.a.OnCommissioningComplete(ctx, 3)
	if got := fx.a.administratorFabricIndex(); got != 5 || d.AnchorFabricIndex() != 5 {
		t.Fatalf("after the next anchor: AdministratorFabricIndex %d, datastore anchor %d", got, d.AnchorFabricIndex())
	}
	// Another fabric's removal leaves the attribute.
	if err := fx.a.MatterDropFabric(ctx, 3); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if got := fx.a.administratorFabricIndex(); got != 5 {
		t.Fatalf("AdministratorFabricIndex %d after fabric 3's removal", got)
	}
}

// TestAdministratorFabricIndexAfterRestart: after a restart the attribute
// is the datastore's persisted anchor once the node is attached and its
// fabric table holds that fabric; null when it does not; without a
// datastore, the fabric of the two CATs.
func TestAdministratorFabricIndexAfterRestart(t *testing.T) {
	ctx := t.Context()
	st := &memStore{}
	d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
	anchor := newJFFabric(t, 4, adminCAT, anchorCAT)
	table := &fakeFabrics{
		fabrics: []store.FabricRecord{fx.f.record(), anchor.record()},
		ids:     map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}, 4: {NOC: anchor.noc}},
	}
	fx.a.AttachNode(table, fx.window)
	fx.a.OnCommissioningComplete(ctx, 3)
	if got := fx.a.administratorFabricIndex(); got != 4 {
		t.Fatalf("before the restart: %d", got)
	}
	d2, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	a2, err := NewAdministrator(AdministratorConfig{Version: versiontest.Profile(), Datastore: d2})
	mustOK(t, err)
	a2.AttachNode(table, fx.window)
	if got := a2.administratorFabricIndex(); got != 4 {
		t.Fatalf("after the restart: AdministratorFabricIndex %d, datastore anchor %d", got, d2.AnchorFabricIndex())
	}
	a3, err := NewAdministrator(AdministratorConfig{Version: versiontest.Profile(), Datastore: d2})
	mustOK(t, err)
	a3.AttachNode(&fakeFabrics{fabrics: []store.FabricRecord{fx.f.record()}, ids: map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}}}, fx.window)
	if got := a3.administratorFabricIndex(); got != 0 {
		t.Fatalf("the anchor fabric gone: AdministratorFabricIndex %d", got)
	}
	a4, err := NewAdministrator(AdministratorConfig{Version: versiontest.Profile()})
	mustOK(t, err)
	a4.AttachNode(table, fx.window)
	if got := a4.administratorFabricIndex(); got != 4 {
		t.Fatalf("without a datastore: AdministratorFabricIndex %d", got)
	}
}

// TestRemovalReachesTheDatastoreIdempotently: the administrator hands the
// removal on (a host outside the node reaches the datastore so), and the
// node's second call, as a FabricScopedState, changes nothing: no error,
// no data version.
func TestRemovalReachesTheDatastoreIdempotently(t *testing.T) {
	ctx := t.Context()
	st := &switchStore{}
	d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 4))
	mustOK(t, d.AddPendingNode(ctx, 9, "n"))
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
	if err := fx.a.MatterDropFabric(ctx, 4); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if len(d.NodeList()) != 0 || d.AnchorFabricIndex() != 0 {
		t.Fatal("the administrator's removal left the datastore")
	}
	dv := d.MatterDataVersion()
	st.fmu.Lock()
	st.fail = true // a second save would fail: there is none
	st.fmu.Unlock()
	mustOK(t, d.MatterDropFabric(ctx, 4))
	if d.MatterDataVersion() != dv {
		t.Fatal("the second removal changed the datastore")
	}
}

// switchStore refuses a save once fail is set.
type switchStore struct {
	memStore
	fmu  sync.Mutex
	fail bool
}

func (f *switchStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	f.fmu.Lock()
	fail := f.fail
	f.fmu.Unlock()
	if fail {
		return errors.New("disk full")
	}
	return f.memStore.SetSetting(ctx, key, value)
}

// TestRefreshEndsOnARefusedSave: a store that refuses a refresh step's
// save ends the refresh with ErrStore, not a silent success.
func TestRefreshEndsOnARefusedSave(t *testing.T) {
	ctx := t.Context()
	r := &refreshSync{trackingSync: newTrackingSync()}
	r.endpointsToFetch = []dsdef.DatastoreEndpointEntryStruct{{EndpointId: 1}}
	st := &switchStore{}
	d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Sync: r, Store: st, Key: "dev"})
	mustOK(t, err)
	mustOK(t, d.AddPendingNode(ctx, 5, "n"))
	st.fmu.Lock()
	st.fail = true
	st.fmu.Unlock()
	if err := d.runRefresh(ctx, &refresh{node: 5, turn: &turn{queue: &nodeQueue{}}}); !errors.Is(err, ErrStore) {
		t.Fatalf("refresh over a refusing store: %v", err)
	}
}

// TestAddGroupAndMergesAreBounded: AddGroup holds GroupList to MaxGroups; a
// refresh whose node lists more ACL entries than MaxACLs ends with
// ErrNoMemory before it writes a list to the node; with MaxACLs entries still
// to be sent to a node, its refresh ends with RESOURCE_EXHAUSTED before it
// writes the node a list without the entry it has
// (RefreshWithFullAclListDoesNotWriteNodeAcls,
// TestJointFabricDatastore.cpp:2367 at 043d5633, where other nodes' entries
// fill the list).
func TestAddGroupAndMergesAreBounded(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	for i := range MaxGroups {
		mustOK(t, d.AddGroup(ctx, addGroup(uint16(i+1), nullU16())))
	}
	if err := d.AddGroup(ctx, addGroup(MaxGroups+1, nullU16())); !errors.Is(err, ErrNoMemory) {
		t.Fatalf("AddGroup past MaxGroups: %v", err)
	}
	r := &refreshSync{trackingSync: newTrackingSync()}
	for i := range MaxACLs + 1 {
		r.acls = append(r.acls, dsdef.DatastoreACLEntryStruct{ListId: uint16(i), AclEntry: viewCASE})
	}
	d2 := newStore(t, r)
	mustOK(t, d2.AddPendingNode(ctx, 5, "n"))
	if err := d2.RefreshNode(ctx, 5); !errors.Is(err, ErrNoMemory) {
		t.Fatalf("refresh past MaxACLs: %v", err)
	}
	if len(d2.NodeACLList()) != 0 || r.syncedACLs != nil {
		t.Fatalf("ACLs %d, pushed %d", len(d2.NodeACLList()), len(r.syncedACLs))
	}
	r3 := &refreshSync{trackingSync: newTrackingSync()}
	r3.acls = []dsdef.DatastoreACLEntryStruct{{ListId: 1000, AclEntry: viewCASE}}
	d3 := newStore(t, r3)
	for i := range MaxACLs {
		d3.t.ACLs = append(d3.t.ACLs, aclEntry{NodeID: 5, ListID: uint16(i), aclValue: aclValue{Subjects: []uint64{uint64(i) + 1}}, StatusEntry: dsdef.DatastoreStatusEntryStruct{State: statePending}})
	}
	mustOK(t, d3.AddPendingNode(ctx, 5, "n"))
	if err := d3.RefreshNode(ctx, 5); statusOf(err) != contract.StatusResourceExhausted {
		t.Fatalf("refresh of a full node: %v", err)
	}
	if n := len(d3.NodeACLList()); n != MaxACLs || r3.syncedACLs != nil {
		t.Fatalf("%d ACL entries, wrote %+v", n, r3.syncedACLs)
	}
	if nodes := d3.NodeList(); len(nodes) != 1 || nodes[0].CommissioningStatusEntry.State != statePending {
		t.Fatalf("the full node: %+v", nodes)
	}
}

// TestNextListIDAtTheTop: with an entry at 0xFFFF the next list id is
// the lowest free one, never an id an entry holds.
func TestNextListIDAtTheTop(t *testing.T) {
	d := newStore(t, nil)
	d.t.Bindings = make([]bindingEntry, 2)
	d.t.Bindings[1].ListId = 0xFFFF
	if got, err := d.listIDsLocked().take(); got != 1 || err != nil {
		t.Fatalf("next list id %d", got)
	}
	d.t.ACLs = []aclEntry{{ListID: 1}}
	if got, err := d.listIDsLocked().take(); got != 2 || err != nil {
		t.Fatalf("next list id %d", got)
	}
	d.t.Bindings, d.t.ACLs = nil, nil
	if got, err := d.listIDsLocked().take(); got != 0 || err != nil {
		t.Fatalf("next list id of empty lists %d", got)
	}
}

// TestAccessingIsCASE: a group message has a fabric and is not PASE, and
// is not CASE either.
func TestAccessingIsCASE(t *testing.T) {
	base := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, FabricFiltered: true})
	for name, tc := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"CASE": {contract.WithSubject(base, func() contract.Subject { s := contract.SubjectOf(base); s.NodeID = 0x77; s.CATs = nil; return s }()), true},
		"PASE": {contract.WithSubject(base, func() contract.Subject {
			s := contract.SubjectOf(base)
			s.AuthMode = datatype.AuthModePASE
			s.NodeID = 0x77
			s.CATs = nil
			return s
		}()), false},
		"group": {contract.WithSubject(base, func() contract.Subject {
			s := contract.SubjectOf(base)
			s.AuthMode = datatype.AuthModeGroup
			s.Group = contract.GroupSubject{GroupID: 1}
			return s
		}()), false},
		"no subject": {base, false},
		"no fabric":  {contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, NodeID: 0x77}), false},
	} {
		if _, got := accessing(tc.ctx); got != tc.want {
			t.Errorf("%s: CASE %v", name, got)
		}
	}
}

// parkingReach parks the n-th ReadAdministratorFabricIndex until its
// release closes, whatever its context.
type parkingReach struct {
	*fakeReach
	mu       sync.Mutex
	calls    int
	entered  []chan struct{}
	released []chan struct{}
}

func (r *parkingReach) ReadAdministratorFabricIndex(ctx context.Context, p jfadef.Peer, ep datatype.EndpointNumber) (fabricIndex datatype.FabricIndex, null bool, err error) {
	r.mu.Lock()
	n := r.calls
	r.calls++
	r.mu.Unlock()
	if n < len(r.entered) {
		close(r.entered[n])
		<-r.released[n]
	}
	return r.fakeReach.ReadAdministratorFabricIndex(ctx, p, ep)
}

// TestAnnouncementClearsOnlyItsOwn: after the fail-safe's expiry ended
// a first announcement and a second began, the first one's end does not
// cancel the second.
func TestAnnouncementClearsOnlyItsOwn(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	r := &parkingReach{
		fakeReach: &fakeReach{f: fx.f, adminIndex: 3},
		entered:   []chan struct{}{make(chan struct{}), make(chan struct{})},
		released:  []chan struct{}{make(chan struct{}), make(chan struct{})},
	}
	fx.a.reach = r
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := fx.a.MatterInvoke(caseCtx(context.Background(), 3), AdministratorCmdAnnounce, announce(1))
		first <- err
	}()
	<-r.entered[0]
	fx.a.OnFailSafeExpired(context.Background(), 3)
	go func() {
		_, err := fx.a.MatterInvoke(caseCtx(context.Background(), 3), AdministratorCmdAnnounce, announce(1))
		second <- err
	}()
	<-r.entered[1]
	close(r.released[0])
	if err := <-first; statusOf(err) != contract.StatusFailure {
		t.Errorf("the announcement the expiry ended: %v", err)
	}
	close(r.released[1])
	if err := <-second; err != nil {
		t.Fatalf("the second announcement: %v", err)
	}
	if fx.a.VIDVerifiedFabric() != 3 {
		t.Fatalf("VID verified %d", fx.a.VIDVerifiedFabric())
	}
}

// TestDatastoreReadsAreTheAnchorFabrics: a request of another fabric, or of
// any fabric while no anchor is recorded, reads no epoch key — GroupKeySetList
// and AnchorRootCA empty, no attribute null; the anchor fabric and the host
// read the tables.
func TestDatastoreReadsAreTheAnchorFabrics(t *testing.T) {
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	d := newStore(t, nil)
	key := make([]byte, 16)
	key[0] = 0xAA
	mustOK(t, d.AddGroupKeySetEntry(ctx, dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: 5, GroupKeySecurityPolicy: dsdef.DatastoreGroupKeySecurityPolicyTrustFirst, EpochKey0: spec.Nullable[[]byte]{Value: key}, EpochKey1: spec.Nullable[[]byte]{Null: true}, EpochKey2: spec.Nullable[[]byte]{Null: true}}))
	mustOK(t, d.SetAnchorRootCA(ctx, []byte{1, 2, 3}))
	keySets := func(ctx context.Context) int {
		v, ok := d.MatterRead(ctx, dsdef.AttrGroupKeySetList)
		if !ok {
			t.Fatal("GroupKeySetList not read")
		}
		return len(v.(spec.List[dsdef.DatastoreGroupKeySetStruct]))
	}
	if n := keySets(peerOf(2)); n != 0 {
		t.Fatalf("without an anchor fabric 2 read %d key sets", n)
	}
	anchorAt(t, d, 1)
	if n := keySets(peerOf(2)); n != 0 {
		t.Fatalf("fabric 2 read %d key sets", n)
	}
	for id := range attrIDs() {
		v, ok := d.MatterRead(peerOf(2), id)
		if !ok || v == nil {
			t.Errorf("attribute 0x%04X of fabric 2: %v %v", id, v, ok)
		}
	}
	if v, _ := d.MatterRead(peerOf(2), dsdef.AttrAnchorRootCa); len(v.([]byte)) != 0 {
		t.Fatalf("fabric 2 read AnchorRootCA %X", v)
	}
	if n := keySets(peerOf(1)); n != 1 {
		t.Fatalf("the anchor fabric read %d key sets", n)
	}
	if n := keySets(ctx); n != 1 {
		t.Fatalf("the host read %d key sets", n)
	}
}

// attrIDs are the cluster's 14 attributes.
func attrIDs() map[datatype.AttributeID]bool {
	return map[datatype.AttributeID]bool{
		dsdef.AttrAnchorRootCa: true, dsdef.AttrAnchorNodeId: true, dsdef.AttrAnchorVendorId: true, dsdef.AttrFriendlyName: true,
		dsdef.AttrGroupKeySetList: true, dsdef.AttrGroupList: true, dsdef.AttrNodeList: true, dsdef.AttrAdminList: true,
		dsdef.AttrStatus: true, dsdef.AttrEndpointGroupIdList: true, dsdef.AttrEndpointBindingList: true,
		dsdef.AttrNodeKeySetList: true, dsdef.AttrNodeAclList: true, dsdef.AttrNodeEndpointList: true,
	}
}

// TestAnchorIsRecordedBeforeTheAttribute (administrator): with a datastore
// that records no anchor, the fabric of the two CATs is recorded in the
// datastore and then set as AdministratorFabricIndex — at AttachNode too;
// a refused save leaves both unset, and the next AttachNode records it.
func TestAnchorIsRecordedBeforeTheAttribute(t *testing.T) {
	ctx := t.Context()
	st := &switchStore{}
	d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
	anchor := newJFFabric(t, 4, adminCAT, anchorCAT)
	table := &fakeFabrics{
		fabrics: []store.FabricRecord{fx.f.record(), anchor.record()},
		ids:     map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}, 4: {NOC: anchor.noc}},
	}
	st.fmu.Lock()
	st.fail = true
	st.fmu.Unlock()
	fx.a.AttachNode(table, fx.window)
	fx.a.OnCommissioningComplete(ctx, 3)
	if got := fx.a.administratorFabricIndex(); got != 0 || d.AnchorFabricIndex() != 0 {
		t.Fatalf("a refused save: AdministratorFabricIndex %d, datastore anchor %d", got, d.AnchorFabricIndex())
	}
	st.fmu.Lock()
	st.fail = false
	st.fmu.Unlock()
	fx.a.AttachNode(table, fx.window)
	if got := fx.a.administratorFabricIndex(); got != 4 || d.AnchorFabricIndex() != 4 || d.AnchorNodeID() != anchor.nodeID {
		t.Fatalf("at AttachNode: AdministratorFabricIndex %d, datastore anchor %d", got, d.AnchorFabricIndex())
	}
}

// TestAnchoredDatastoreIsNeverRepointed (administrator): a datastore that
// records an anchor keeps it: AdministratorFabricIndex follows it while
// the fabric table holds it, and stays null when it does not — another
// fabric whose NOC carries the two CATs takes nothing.
func TestAnchoredDatastoreIsNeverRepointed(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 4))
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
	old := newJFFabric(t, 4, adminCAT, anchorCAT)
	other := newJFFabric(t, 5, adminCAT, anchorCAT)
	fx.a.AttachNode(&fakeFabrics{
		fabrics: []store.FabricRecord{fx.f.record(), other.record(), old.record()},
		ids:     map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}, 4: {NOC: old.noc}, 5: {NOC: other.noc}},
	}, fx.window)
	fx.a.OnCommissioningComplete(ctx, 3)
	if got := fx.a.administratorFabricIndex(); got != 4 || d.AnchorFabricIndex() != 4 {
		t.Fatalf("anchor held: AdministratorFabricIndex %d, datastore anchor %d", got, d.AnchorFabricIndex())
	}
	a2, err := NewAdministrator(AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
	mustOK(t, err)
	a2.AttachNode(&fakeFabrics{
		fabrics: []store.FabricRecord{fx.f.record(), other.record()},
		ids:     map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}, 5: {NOC: other.noc}},
	}, fx.window)
	a2.OnCommissioningComplete(ctx, 3)
	if got := a2.administratorFabricIndex(); got != 0 || d.AnchorFabricIndex() != 4 {
		t.Fatalf("anchor gone: AdministratorFabricIndex %d, datastore anchor %d", got, d.AnchorFabricIndex())
	}
}

// TestFailedWipeStaysWiped: a wipe whose save fails keeps the tables
// wiped in memory; the next change saves the empty record.
func TestFailedWipeStaysWiped(t *testing.T) {
	ctx := t.Context()
	st := &switchStore{}
	d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 4))
	mustOK(t, d.AddPendingNode(ctx, 9, "n"))
	st.fmu.Lock()
	st.fail = true
	st.fmu.Unlock()
	if err := d.MatterDropFabric(ctx, 4); !errors.Is(err, ErrStore) {
		t.Fatalf("wipe over a refusing store: %v", err)
	}
	if len(d.NodeList()) != 0 || d.AnchorFabricIndex() != 0 {
		t.Fatal("the refused save restored the wiped tables")
	}
	st.fmu.Lock()
	st.fail = false
	st.fmu.Unlock()
	mustOK(t, d.SetFriendlyName(ctx, "x"))
	d2, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	if len(d2.NodeList()) != 0 || d2.AnchorFabricIndex() != 0 {
		t.Fatal("the next change did not save the wipe")
	}
}

// wipingSync wipes the datastore in its first SyncEndpointGroupID and counts
// the calls.
type wipingSync struct {
	*trackingSync
	d     *Datastore
	calls int
}

func (w *wipingSync) SyncEndpointGroupID(ctx context.Context, _ datatype.NodeID, _ dsdef.DatastoreEndpointGroupIDEntryStruct) error {
	w.calls++
	if w.calls == 1 {
		_ = w.d.MatterDropFabric(ctx, 1)
	}
	return nil
}

// TestPushAfterTheWipeCallsNoPort: a sync planned before a wipe carries the
// removed fabric's entry to no node.
func TestPushAfterTheWipeCallsNoPort(t *testing.T) {
	ctx := t.Context()
	w := &wipingSync{trackingSync: newTrackingSync()}
	d := newStore(t, w)
	w.d = d
	mustOK(t, d.SetAnchorFabricIndex(ctx, 1))
	mustOK(t, d.AddGroup(ctx, addGroup(5, nullU16())))
	d.mu.Lock()
	d.t.EndpointGroupIDs = make([]groupEntry, 2)
	for i := range d.t.EndpointGroupIDs {
		e := &d.t.EndpointGroupIDs[i]
		e.NodeId, e.EndpointId, e.GroupId, e.StatusEntry.State = 7, datatype.EndpointNumber(i), 5, stateCommitted
	}
	d.mu.Unlock()
	req := catUpdate(nullU16(), nullU16(), nil)
	req.GroupId, req.FriendlyName = 5, spec.Nullable[string]{Value: "renamed"}
	if err := d.UpdateGroup(ctx, req); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateGroup across the wipe = %v", err)
	}
	if w.calls != 1 {
		t.Fatalf("%d SyncEndpointGroupID calls; the sync after the wipe reached the port", w.calls)
	}
}

// refusingWipe is an anchored datastore with a node whose store refuses
// every save from now on, wiped once (refused).
func refusingWipe(t *testing.T) (*Datastore, *switchStore) {
	t.Helper()
	ctx := t.Context()
	st := &switchStore{}
	d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 4))
	mustOK(t, d.AddPendingNode(ctx, 9, "n"))
	st.fmu.Lock()
	st.fail = true
	st.fmu.Unlock()
	if err := d.MatterDropFabric(ctx, 4); !errors.Is(err, ErrStore) {
		t.Fatalf("wipe over a refusing store: %v", err)
	}
	return d, st
}

// TestRefusedWipeSurvivesLaterRefusedSaves: after a wipe whose save was
// refused, a later change whose save is refused too — the administrator's
// forward of the same removal, the host's SetFriendlyName — restores the
// wiped tables, not the stale record.
func TestRefusedWipeSurvivesLaterRefusedSaves(t *testing.T) {
	ctx := t.Context()
	wiped := func(t *testing.T, d *Datastore, after string) {
		t.Helper()
		if len(d.NodeList()) != 0 || d.AnchorFabricIndex() != 0 {
			t.Fatalf("after %s: nodes %d, anchor %d", after, len(d.NodeList()), d.AnchorFabricIndex())
		}
	}
	t.Run("the forward", func(t *testing.T) {
		d, _ := refusingWipe(t)
		if err := d.MatterDropFabric(ctx, 4); !errors.Is(err, ErrStore) {
			t.Fatalf("MatterDropFabric over a refusing store: %v", err)
		}
		wiped(t, d, "MatterDropFabric(4)")
	})
	t.Run("the administrator's forward", func(t *testing.T) {
		d, _ := refusingWipe(t)
		fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
		if err := fx.a.MatterDropFabric(ctx, 4); !errors.Is(err, ErrStore) {
			t.Fatalf("MatterDropFabric over a refusing store: %v", err)
		}
		wiped(t, d, "Administrator.MatterDropFabric(4)")
	})
	t.Run("another change", func(t *testing.T) {
		d, st := refusingWipe(t)
		if err := d.SetFriendlyName(ctx, "x"); !errors.Is(err, ErrStore) {
			t.Fatalf("SetFriendlyName over a refusing store: %v", err)
		}
		wiped(t, d, "SetFriendlyName")
		st.fmu.Lock()
		st.fail = false
		st.fmu.Unlock()
		mustOK(t, d.SetFriendlyName(ctx, "y"))
		d2, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
		mustOK(t, err)
		wiped(t, d2, "the store took a save")
	})
}

// TestEveryAttributeIsWithheld: a request the datastore does not admit
// reads no attribute of the generated definition as the server holds it —
// deny by default, an attribute a later schema adds included — while the
// universal globals pass.
func TestEveryAttributeIsWithheld(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 1))
	if len(dsdef.Definition(versiontest.Profile()).Attributes) != len(d.allAttrs()) || len(d.allAttrs()) == 0 {
		t.Fatalf("definition %d attributes, allAttrs %d", len(dsdef.Definition(versiontest.Profile()).Attributes), len(d.allAttrs()))
	}
	for _, a := range dsdef.Definition(versiontest.Profile()).Attributes {
		got, ok := d.MatterRead(peerOf(2), a.ID)
		want, known := withheld(a.ID)
		if !ok || !known || !reflect.DeepEqual(got, want) {
			t.Errorf("%s (0x%04X) of fabric 2: %#v %v", a.Name, a.ID, got, ok)
		}
	}
	if v, ok := withheld(0x00FE); !ok || v != nil {
		t.Errorf("an attribute the switch does not know: %v %v, want withheld (null)", v, ok)
	}
	for id := uint32(0xFFF8); id <= 0xFFFD; id++ {
		if _, ok := withheld(datatype.AttributeID(id)); ok {
			t.Errorf("global 0x%04X withheld", id)
		}
	}
}

// TestAnchorChangeReportsEveryAttribute: recording the anchor changes
// who may read every attribute, so it advances the data version;
// recording the same anchor again changes nothing.
func TestAnchorChangeReportsEveryAttribute(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	dv := d.MatterDataVersion()
	mustOK(t, d.SetAnchorFabricIndex(ctx, 1))
	if d.MatterDataVersion() == dv {
		t.Fatal("the anchor's recording reported nothing")
	}
	dv = d.MatterDataVersion()
	mustOK(t, d.SetAnchorFabricIndex(ctx, 1))
	if d.MatterDataVersion() != dv {
		t.Fatal("the same anchor again reported a change")
	}
}

// TestAReusedIndexIsNotTheAnchor: the anchor is its fabric index and that
// fabric's identity. A datastore that never heard of the anchor fabric's
// removal — its endpoint absent at the removal and at the index's reuse —
// finds the index held by a fabric of another root when the node attaches
// it: the stale registry is wiped and the new fabric is no anchor. A table
// that changes under an attached datastore is held against the recorded
// identity at the next request.
func TestAReusedIndexIsNotTheAnchor(t *testing.T) {
	ctx := t.Context()
	st := &memStore{}
	d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	d.AttachNode(tableOf(4, 0xA), nil)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 4))
	mustOK(t, d.AddPendingNode(ctx, 9, "n"))
	if _, err := d.MatterInvoke(peerOf(4), dsdef.CmdAddPendingNode, dsdef.AddPendingNodeRequest{NodeId: 10, FriendlyName: "m"}); err != nil {
		t.Fatalf("the anchor fabric: %v", err)
	}

	// Restart: index 4 now holds a fabric of another root.
	d2, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	d2.AttachNode(tableOf(4, 0xB), nil)
	if len(d2.NodeList()) != 0 || d2.AnchorFabricIndex() != 0 {
		t.Fatalf("the reused index kept the registry: nodes %d, anchor %d", len(d2.NodeList()), d2.AnchorFabricIndex())
	}
	if _, err := d2.MatterInvoke(peerOf(4), dsdef.CmdAddPendingNode, dsdef.AddPendingNodeRequest{NodeId: 11}); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Fatalf("the reused index's command: %v", err)
	}

	// An attached table whose index changes owner: the request is held
	// against the identity.
	d3 := newStore(t, nil)
	table := tableOf(4, 0xA)
	d3.AttachNode(table, nil)
	mustOK(t, d3.SetAnchorFabricIndex(ctx, 4))
	if !d3.admits(peerOf(4), 4) {
		t.Fatal("the anchor fabric not admitted")
	}
	table.fabrics[0].RootPublicKey = []byte{4, 0xB}
	mustOK(t, d3.SetFriendlyName(ctx, "x"))
	if v, _ := d3.MatterRead(peerOf(4), dsdef.AttrFriendlyName); v != "" {
		t.Fatalf("a fabric of another root read FriendlyName %q", v)
	}
}

// TestAnAnchorWithoutIdentityAdoptsTheTables: a record of an earlier
// build carries the anchor's index alone; at AttachNode it takes the
// identity of the fabric the table holds at that index (re-derived, not
// treated as unanchored, so the registry keeps its anchor), and the
// anchor fabric is admitted. Without a table no peer is.
func TestAnAnchorWithoutIdentityAdoptsTheTables(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 4))
	mustOK(t, d.AddPendingNode(ctx, 9, "n"))
	if d.admits(peerOf(4), 4) {
		t.Fatal("admitted without a fabric table")
	}
	d.AttachNode(tableOf(4, 0xA), nil)
	if !d.admits(peerOf(4), 4) || len(d.NodeList()) != 1 {
		t.Fatalf("after AttachNode: admitted %v, nodes %d", d.admits(peerOf(4), 4), len(d.NodeList()))
	}
	d.mu.Lock()
	rpk := slices.Clone(d.t.AnchorRootPublicKey)
	d.mu.Unlock()
	if !bytes.Equal(rpk, []byte{4, 0xA}) {
		t.Fatalf("adopted root %X", rpk)
	}
}

// sliceTable is a fabric table of an uncomparable type, as a host may
// write one.
type sliceTable []store.FabricRecord

func (s sliceTable) GetFabric(ctx context.Context, idx datatype.FabricIndex) (store.FabricRecord, error) {
	return (&fakeFabrics{fabrics: s}).GetFabric(ctx, idx)
}

func (s sliceTable) ListFabrics(context.Context) ([]store.FabricRecord, error) { return s, nil }

func (sliceTable) GetIdentity(context.Context, datatype.FabricIndex) (store.IdentityRecord, error) {
	return store.IdentityRecord{}, store.ErrIdentityNotFound
}

// TestAnUncomparableTableIsAdmitted: the admission cache does not
// compare the table (comparing an uncomparable host type panics).
func TestAnUncomparableTableIsAdmitted(t *testing.T) {
	d := newStore(t, nil)
	d.AttachNode(sliceTable(tableOf(4, 0xA).fabrics), nil)
	mustOK(t, d.SetAnchorFabricIndex(t.Context(), 4))
	for range 2 { // the comparison, then the cache
		if !d.admits(peerOf(4), 4) {
			t.Fatal("the anchor fabric not admitted")
		}
	}
}

// flakyTable answers its next fails GetFabric calls with an error.
type flakyTable struct {
	*fakeFabrics
	mu    sync.Mutex
	fails int
}

func (f *flakyTable) GetFabric(ctx context.Context, idx datatype.FabricIndex) (store.FabricRecord, error) {
	f.mu.Lock()
	fail := f.fails > 0
	if fail {
		f.fails--
	}
	f.mu.Unlock()
	if fail {
		return store.FabricRecord{}, errors.New("store busy")
	}
	return f.fakeFabrics.GetFabric(ctx, idx)
}

// TestATableErrorDoesNotLockTheAnchorOut: one GetFabric error refuses
// that request only; the next request of the anchor fabric is admitted,
// with no update between.
func TestATableErrorDoesNotLockTheAnchorOut(t *testing.T) {
	d := newStore(t, nil)
	table := &flakyTable{fakeFabrics: tableOf(4, 0xA)}
	d.AttachNode(table, nil)
	mustOK(t, d.SetAnchorFabricIndex(t.Context(), 4))
	table.mu.Lock()
	table.fails = 1
	table.mu.Unlock()
	if d.admits(peerOf(4), 4) {
		t.Fatal("admitted on a table error")
	}
	if _, err := d.MatterInvoke(peerOf(4), dsdef.CmdAddPendingNode, dsdef.AddPendingNodeRequest{NodeId: 9, FriendlyName: "n"}); err != nil {
		t.Fatalf("the anchor after a table error: %v", err)
	}
}

// TestIdentityAdoptionReports: adopting the anchor's identity changes
// who may read every attribute, so the data version moves; with a
// refusing store the adoption is rolled back and the anchor is not
// confirmed.
func TestIdentityAdoptionReports(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	mustOK(t, d.SetAnchorFabricIndex(ctx, 4))
	mustOK(t, d.SetFriendlyName(ctx, "x"))
	dv := d.MatterDataVersion()
	d.AttachNode(tableOf(4, 0xA), nil)
	if d.MatterDataVersion() == dv {
		t.Fatal("the adoption reported nothing")
	}
	if v, _ := d.MatterRead(peerOf(4), dsdef.AttrFriendlyName); v != "x" {
		t.Fatalf("the anchor reads FriendlyName %q", v)
	}

	st := &switchStore{}
	d2, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "dev"})
	mustOK(t, err)
	mustOK(t, d2.SetAnchorFabricIndex(ctx, 4))
	st.fmu.Lock()
	st.fail = true
	st.fmu.Unlock()
	if got := d2.checkAnchor(ctx, tableOf(4, 0xA)); got != 0 {
		t.Fatalf("checkAnchor confirmed %d over a refused adoption", got)
	}
}
