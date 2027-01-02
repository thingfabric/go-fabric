// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package storetest is the contract test of the persistence port
// [store.Port]. [Run] drives one table of cases against any implementation:
// store runs it against SQLite's [store.Store], store/memstore against
// itself, and a host with a backend of its own runs it against that one —
// a backend that passes behaves, for every consumer in this module, as the
// shipped two do.
//
//	func TestMyBackend(t *testing.T) {
//		storetest.Run(t, func(t *testing.T) store.Port { return mybackend.Open(t.TempDir()) })
//	}
//
// The cases check what the port's documentation promises (store/port.go):
// round trips, the not-found sentinels, the ordering of every list, the
// fabric cascade, the forward-only fabric-index counter, the refusal of rows
// for an unknown fabric, copies on read and write, and safety under
// concurrent use. They do not check SQLite's encodings or timestamps.
//
//nolint:thelper // each case is a test body that Run runs as a subtest, not a helper: its failures belong to its own lines
package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// Open returns a fresh, empty store for one case. It may register cleanups
// on t.
type Open func(t *testing.T) store.Port

// Run runs every case against stores from open, each case on a store of
// its own.
func Run(t *testing.T, open Open) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.run(context.Background(), t, open(t))
		})
	}
}

type testCase struct {
	name string
	run  func(ctx context.Context, t *testing.T, p store.Port)
}

var cases = []testCase{
	{"fabrics/round-trip", fabricsRoundTrip},
	{"fabrics/not-found", fabricsNotFound},
	{"fabrics/counter-does-not-reuse", fabricsCounterDoesNotReuse},
	{"fabrics/explicit-index", fabricsExplicitIndex},
	{"fabrics/exhausted-and-wrap", fabricsExhaustedAndWrap},
	{"fabrics/held-index", fabricsHeldIndex},
	{"fabrics/duplicate-root-and-id", fabricsDuplicate},
	{"fabrics/pending-add", fabricsPendingAdd},
	{"fabrics/vid-verification", fabricsVIDVerification},
	{"fabrics/vendor-verification", fabricsVendorVerificationCase},
	{"fabrics/rollback-owes-event", fabricsRollbackOwesEventCase},
	{"fabrics/commit", fabricsCommit},
	{"fabrics/rollback-pending-add", fabricsRollbackPendingAdd},
	{"fabrics/update-rollback", fabricsUpdateRollback},
	{"fabrics/update-rollback-empty-key", fabricsUpdateRollbackEmptyKey},
	{"fabrics/update-commit", fabricsUpdateCommit},
	{"fabrics/update-writes-what-it-changes", fabricsUpdateWritesWhatItChanges},
	{"fabrics/update-twice", fabricsUpdateTwice},
	{"fabrics/update-resumption", fabricsUpdateResumption},
	{"fabrics/update-pending-add", fabricsUpdatePendingAdd},
	{"fabrics/update-refused", fabricsUpdateRefused},
	{"fabrics/pending-not-found", fabricsPendingNotFound},
	{"fabrics/concurrent-updates", fabricsConcurrentUpdates},
	{"fabrics/add-beside-writer", fabricsAddBesideWriter},
	{"identity", identityCase},
	{"acl", aclCase},
	{"group-keys", groupKeysCase},
	{"group-keys/ordering", groupKeysOrdering},
	{"group-keys/replace-mappings", groupKeysReplaceMappingsCase},
	{"group-keys/map-order", groupKeyMapOrder},
	{"key-lengths", keyLengthsCase},
	{"groups", groupsCase},
	{"resumption", resumptionCase},
	{"resumption/session-parameters", resumptionSessionParametersCase},
	{"resumption/cap-per-fabric", resumptionCapPerFabric},
	{"resumption/cap-counts-responders-only", resumptionCapRespondersOnly},
	{"resumption/cap-per-role", resumptionCapPerRole},
	{"server-subscriptions", serverSubscriptionsCase},
	{"server-subscriptions/save-order", serverSubscriptionsSaveOrder},
	{"settings", settingsCase},
	{"settings/set-settings", setSettingsCase},
	{"settings/create", settingsCreateCase},
	{"settings/kinds", settingsKindsCase},
	{"settings/delete", settingsDeleteCase},
	{"settings/delete-prefix", settingsDeletePrefixCase},
	{"ota", otaCase},
	{"thermostat-presets", presetsCase},
	{"door-locks", doorLocksCase},
	{"door-locks/concurrent", doorLocksConcurrent},
	{"endpoint-records/delete", endpointRecordsCase},
	{"icd", icdCase},
	{"unknown-fabric-refused", unknownFabricRefused},
	{"constraints", constraintsCase},
	{"fabric-cascade", fabricCascade},
	{"copies", copiesCase},
	{"copies/vid", copiesVIDCase},
	{"copies/credentials", copiesCredentials},
	{"concurrent", concurrentCase},
	{"erase", eraseCase},
	{"erase/owed-event-ids", eraseOwedEventIDsCase},
}

// eraseCase: Erase leaves the store as a fresh one (store.Eraser, the
// factory reset). One row goes in through every family of the port — the
// fabric, its identity and ACL, the group key sets, key map, group table and
// groupcast groups, a resumption record, the default OTA providers and the
// requestor state, an ICD registration and the counter, a subscription,
// thermostat presets, door-lock auth, a setting and a metadata counter —
// and after Erase none of them is read back. The fabric-owned rows are read
// again under a fabric added after the Erase, which takes index 1 again: a
// store that dropped the fabric rows but kept what hangs off them would
// hand the old fabric's keys to the new one.
func eraseCase(ctx context.Context, t *testing.T, p store.Port) {
	idx := addFabric(ctx, t, p, 1)
	addFabric(ctx, t, p, 2)
	key := bytes.Repeat([]byte{5}, 16)
	must(t, p.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: idx, NOC: []byte{1, 2}, PrivateKey: bytes.Repeat([]byte{3}, 32), IPK: bytes.Repeat([]byte{4}, 16)}))
	must(t, p.ReplaceACL(ctx, idx, []store.ACLEntry{{FabricIndex: idx, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE}}))
	must(t, p.UpsertGroupKeySet(ctx, keySet(idx, 1)))
	must(t, p.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: idx, GroupID: 0x20, GroupKeySetID: 1}))
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: idx, GroupID: 0x20, GroupName: ptr("g"), Endpoints: []datatype.EndpointNumber{1}}))
	must(t, p.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: idx, GroupID: 0x20}))
	rec := resumptionRec(idx, 5, 1)
	must(t, p.UpsertResumption(ctx, rec))
	must(t, p.ReplaceDefaultOTAProviders(ctx, idx, []store.OTAProviderLocation{{ProviderNodeID: 0x11, Endpoint: 1}}))
	must(t, p.SaveOTARequestorState(ctx, []byte{1, 2, 3}))
	must(t, p.ReplaceICDRegistrations(ctx, idx, []store.ICDRegistration{{CheckInNodeID: 0x11, MonitoredSubject: 0x11, Key: key}}))
	must(t, p.SaveICDCounter(ctx, 7))
	must(t, p.SaveServerSubscription(ctx, 9, idx, 1, []byte{1}))
	must(t, p.SaveThermostatPresets(ctx, "erase.t", []byte{0x15, 0x18}, []byte{0xAA}))
	must(t, p.SaveDoorLockAuth(ctx, "erase.lock", store.DoorLockAuth{Users: []store.DoorLockUser{{UserIndex: 1, UserName: "a", UserStatus: 1}}}))
	must(t, p.SetSetting(ctx, store.Setting("erase.key"), "v"))
	must(t, p.SetMetadataCounter(ctx, "erase.counter", 7))

	must(t, p.Erase(ctx, map[store.SettingKey]string{store.Setting("erase.first"): "new"}))
	wantNodeTablesErased(ctx, t, p, rec.ResumptionID)
	first, ok, err := p.GetSetting(ctx, store.Setting("erase.first"))
	must(t, err)
	if !ok || first != "new" {
		t.Errorf("the setting stored with the erase: %q, %v; want %q", first, ok, "new")
	}

	again := addFabric(ctx, t, p, 3)
	wantEqual(t, "first fabric index after erase", again, datatype.FabricIndex(1))
	wantEqual(t, "the new fabric reuses the erased one's index", again, idx)
	wantFabricTablesErased(ctx, t, p, again)
}

// wantNodeTablesErased: after Erase no fabric, setting, counter,
// subscription, resumption record, OTA provider or state, ICD registration
// or counter, thermostat presets or door-lock auth is read back.
func wantNodeTablesErased(ctx context.Context, t *testing.T, p store.Port, resumptionID []byte) {
	t.Helper()
	fabrics, err := p.ListFabrics(ctx)
	must(t, err)
	wantEqual(t, "fabrics after erase", len(fabrics), 0)
	if _, ok, err := p.GetSetting(ctx, store.Setting("erase.key")); err != nil || ok {
		t.Fatalf("setting after erase: ok=%v err=%v", ok, err)
	}
	if _, ok, err := p.GetMetadataCounter(ctx, "erase.counter"); err != nil || ok {
		t.Fatalf("counter after erase: ok=%v err=%v", ok, err)
	}
	subs, err := p.LoadServerSubscriptions(ctx)
	must(t, err)
	wantEqual(t, "subscriptions after erase", len(subs), 0)
	if _, err := p.GetResumptionByID(ctx, resumptionID); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("GetResumptionByID after erase = %v, want ErrResumptionNotFound", err)
	}
	if got, err := p.ListDefaultOTAProviders(ctx); err != nil || len(got) != 0 {
		t.Fatalf("ListDefaultOTAProviders after erase = %v, %v", got, err)
	}
	if state, ok, err := p.LoadOTARequestorState(ctx); err != nil || ok || state != nil {
		t.Fatalf("LoadOTARequestorState after erase = %v, %v, %v", state, ok, err)
	}
	if got, err := p.ListICDRegistrations(ctx); err != nil || len(got) != 0 {
		t.Fatalf("ListICDRegistrations after erase = %v, %v", got, err)
	}
	if c, ok, err := p.LoadICDCounter(ctx); err != nil || ok || c != 0 {
		t.Fatalf("LoadICDCounter after erase = %d, %v, %v", c, ok, err)
	}
	if pr, act, ok, err := p.LoadThermostatPresets(ctx, "erase.t"); err != nil || ok || pr != nil || act != nil {
		t.Fatalf("LoadThermostatPresets after erase = %v, %v, %v, %v", pr, act, ok, err)
	}
	if auth, saved, err := p.LoadDoorLockAuth(ctx, "erase.lock"); err != nil || saved || !reflect.DeepEqual(auth, store.DoorLockAuth{}) {
		t.Fatalf("LoadDoorLockAuth after erase = %+v, %v, %v", auth, saved, err)
	}
}

// wantFabricTablesErased: a fabric added after Erase, under the erased
// fabric's index, holds no identity, ACL, key set, key map, group table,
// groupcast group or resumption record.
func wantFabricTablesErased(ctx context.Context, t *testing.T, p store.Port, again datatype.FabricIndex) {
	t.Helper()
	if _, err := p.GetIdentity(ctx, again); !errors.Is(err, store.ErrIdentityNotFound) {
		t.Fatalf("GetIdentity after erase = %v, want ErrIdentityNotFound", err)
	}
	if got, err := p.ListACL(ctx, again); err != nil || len(got) != 0 {
		t.Fatalf("ListACL after erase = %+v, %v", got, err)
	}
	if _, err := p.GetGroupKeySet(ctx, again, 1); !errors.Is(err, store.ErrGroupKeySetNotFound) {
		t.Fatalf("GetGroupKeySet after erase = %v, want ErrGroupKeySetNotFound", err)
	}
	if got, err := p.ListGroupKeyMappings(ctx, again); err != nil || len(got) != 0 {
		t.Fatalf("ListGroupKeyMappings after erase = %+v, %v", got, err)
	}
	if got, err := p.ListGroupTable(ctx, again); err != nil || len(got) != 0 {
		t.Fatalf("ListGroupTable after erase = %+v, %v", got, err)
	}
	if got, err := p.ListGroupcastGroups(ctx, again); err != nil || len(got) != 0 {
		t.Fatalf("ListGroupcastGroups after erase = %+v, %v", got, err)
	}
	if _, err := p.GetResumptionByPeer(ctx, again, 5); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("GetResumptionByPeer after erase = %v, want ErrResumptionNotFound", err)
	}
}

// fabric returns a distinct fabric record; the index is left to the store.
func fabric(n byte) store.FabricRecord {
	key := make([]byte, 65)
	key[0] = 0x04
	for i := 1; i < len(key); i++ {
		key[i] = n + byte(i)
	}
	return store.FabricRecord{
		FabricID:      datatype.FabricID(0x1000 + uint64(n)),
		NodeID:        datatype.NodeID(0x2000 + uint64(n)),
		RootPublicKey: key,
		RootCert:      []byte{0x15, n, 0x18},
		VendorID:      0xFFF1,
		Label:         fmt.Sprintf("fabric %d", n),
		CompressedID:  [8]byte{1, 2, 3, 4, 5, 6, 7, n},
	}
}

func addFabric(ctx context.Context, t *testing.T, p store.Port, n byte) datatype.FabricIndex {
	t.Helper()
	idx, err := p.AddFabric(ctx, fabric(n))
	if err != nil {
		t.Fatalf("AddFabric(%d): %v", n, err)
	}
	return idx
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantEqual[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %#v\nwant %#v", what, got, want)
	}
}

func fabricsRoundTrip(ctx context.Context, t *testing.T, p store.Port) {
	if got, err := p.ListFabrics(ctx); err != nil || len(got) != 0 {
		t.Fatalf("ListFabrics on an empty store = %v, %v", got, err)
	}
	if idx := addFabric(ctx, t, p, 1); idx != 1 {
		t.Fatalf("first fabric index = %d, want 1", idx)
	}
	if idx := addFabric(ctx, t, p, 2); idx != 2 {
		t.Fatalf("second fabric index = %d, want 2", idx)
	}
	want := fabric(1)
	want.FabricIndex = 1
	got, err := p.GetFabric(ctx, 1)
	must(t, err)
	wantEqual(t, "GetFabric(1)", got, want)

	must(t, p.UpdateFabricLabel(ctx, 1, "renamed"))
	must(t, p.UpdateFabricVendorVerification(ctx, 1, vendorUpdate(0x1234)))
	must(t, p.UpdateFabricNodeID(ctx, 1, 0xABCD))
	want.Label, want.VendorID, want.NodeID = "renamed", 0x1234, 0xABCD
	got, err = p.GetFabric(ctx, 1)
	must(t, err)
	wantEqual(t, "GetFabric(1) after the updates", got, want)

	list, err := p.ListFabrics(ctx)
	must(t, err)
	if len(list) != 2 || list[0].FabricIndex != 1 || list[1].FabricIndex != 2 {
		t.Fatalf("ListFabrics = %+v, want indexes 1, 2", list)
	}
	wantEqual(t, "ListFabrics()[0]", list[0], want)

	must(t, p.RemoveFabric(ctx, 1))
	list, err = p.ListFabrics(ctx)
	must(t, err)
	if len(list) != 1 || list[0].FabricIndex != 2 {
		t.Fatalf("ListFabrics after RemoveFabric(1) = %+v", list)
	}
}

func fabricsNotFound(ctx context.Context, t *testing.T, p store.Port) {
	for name, err := range map[string]error{
		"GetFabric":                      func() error { _, err := p.GetFabric(ctx, 7); return err }(),
		"UpdateFabricLabel":              p.UpdateFabricLabel(ctx, 7, "x"),
		"UpdateFabricNodeID":             p.UpdateFabricNodeID(ctx, 7, 1),
		"UpdateFabricVendorVerification": p.UpdateFabricVendorVerification(ctx, 7, vidUpdate([]byte{1}, nil)),
		"RemoveFabric":                   p.RemoveFabric(ctx, 7),
	} {
		if !errors.Is(err, store.ErrFabricNotFound) {
			t.Errorf("%s on a missing fabric = %v, want ErrFabricNotFound", name, err)
		}
	}
}

// fabricsCounterDoesNotReuse is matter.js FabricManager #nextFabricIndex
// (FabricManager.ts:207-208): a removed index is not handed out again until
// the counter wraps.
func fabricsCounterDoesNotReuse(ctx context.Context, t *testing.T, p store.Port) {
	addFabric(ctx, t, p, 1)
	second := addFabric(ctx, t, p, 2)
	must(t, p.RemoveFabric(ctx, second))
	if idx := addFabric(ctx, t, p, 3); idx != 3 {
		t.Fatalf("index after removing %d = %d, want 3", second, idx)
	}
}

func fabricsExplicitIndex(ctx context.Context, t *testing.T, p store.Port) {
	rec := fabric(1)
	rec.FabricIndex = 9
	idx, err := p.AddFabric(ctx, rec)
	if err != nil || idx != 9 {
		t.Fatalf("AddFabric(index 9) = %d, %v", idx, err)
	}
	rec = fabric(2)
	rec.FabricIndex = 9
	if _, err := p.AddFabric(ctx, rec); err == nil {
		t.Fatal("AddFabric on a taken index succeeded")
	}
	rec.FabricIndex = 255
	if _, err := p.AddFabric(ctx, rec); err == nil {
		t.Fatal("AddFabric(index 255) succeeded")
	}
	// An explicit index does not move the counter.
	if idx := addFabric(ctx, t, p, 3); idx != 1 {
		t.Fatalf("auto index after an explicit 9 = %d, want 1", idx)
	}
}

// fabricsHeldIndex: the allocation passes over a held index as over a taken
// one, whatever the counter says; the index is free again without the hold,
// and with every other index taken there is none.
func fabricsHeldIndex(ctx context.Context, t *testing.T, p store.Port) {
	must(t, p.SetMetadataCounter(ctx, "next_fabric_index", 254))
	if idx, err := p.AddFabric(ctx, fabric(1), 254, 1); err != nil || idx != 2 {
		t.Fatalf("index with 254 and 1 held = %d, %v, want 2", idx, err)
	}
	must(t, p.SetMetadataCounter(ctx, "next_fabric_index", 254))
	if idx, err := p.AddFabric(ctx, fabric(2)); err != nil || idx != 254 {
		t.Fatalf("index with none held = %d, %v, want 254", idx, err)
	}
	for i := 3; i <= 253; i++ { // index 253 is left
		addFabric(ctx, t, p, byte(i))
	}
	if _, err := p.AddFabric(ctx, fabric(0), 253); !errors.Is(err, store.ErrFabricExhausted) {
		t.Fatalf("AddFabric with the one free index held = %v, want ErrFabricExhausted", err)
	}
	if fabrics, err := p.ListFabrics(ctx); err != nil || len(fabrics) != 253 {
		t.Fatalf("%d fabrics after the refusal, %v, want 253", len(fabrics), err)
	}
	if idx, err := p.AddFabric(ctx, fabric(0)); err != nil || idx != 253 {
		t.Fatalf("the index held before = %d, %v, want 253", idx, err)
	}
}

func fabricsExhaustedAndWrap(ctx context.Context, t *testing.T, p store.Port) {
	for i := 1; i <= 254; i++ {
		if idx := addFabric(ctx, t, p, byte(i)); int(idx) != i {
			t.Fatalf("fabric %d took index %d", i, idx)
		}
	}
	if _, err := p.AddFabric(ctx, fabric(0)); !errors.Is(err, store.ErrFabricExhausted) {
		t.Fatalf("AddFabric on a full table = %v, want ErrFabricExhausted", err)
	}
	must(t, p.RemoveFabric(ctx, 5))
	if idx := addFabric(ctx, t, p, 0); idx != 5 {
		t.Fatalf("index after the wrap = %d, want the free 5", idx)
	}
}

func fabricsDuplicate(ctx context.Context, t *testing.T, p store.Port) {
	addFabric(ctx, t, p, 1)
	if _, err := p.AddFabric(ctx, fabric(1)); err == nil {
		t.Fatal("AddFabric of the same FabricID under the same root succeeded")
	}
}

// fabricsPendingAdd: a row AddFabric inserts as FabricPendingAdd is read
// and listed like any other, with its mark and its VID data; a
// FabricPendingUpdate (or an unknown state) is refused on insert and adds
// nothing.
func fabricsPendingAdd(ctx context.Context, t *testing.T, p store.Port) {
	committed := addFabric(ctx, t, p, 1)
	rec := fabric(2)
	rec.Pending = store.FabricPendingAdd
	rec.VIDVerificationStatement = bytes.Repeat([]byte{0x85}, 85)
	rec.VVSC = []byte{0x15, 0x18}
	pending, err := p.AddFabric(ctx, rec)
	must(t, err)
	rec.FabricIndex = pending
	got, err := p.GetFabric(ctx, pending)
	must(t, err)
	wantEqual(t, "GetFabric of the pending add", got, rec)
	list, err := p.ListFabrics(ctx)
	must(t, err)
	if len(list) != 2 || list[0].FabricIndex != committed || list[0].Pending != store.FabricCommitted || list[1].Pending != store.FabricPendingAdd {
		t.Fatalf("ListFabrics = %+v, want the committed fabric and the pending add", list)
	}
	wantEqual(t, "ListFabrics()[1]", list[1], rec)
	for _, state := range []store.FabricPending{store.FabricPendingUpdate, store.FabricPending(3)} {
		bad := fabric(3)
		bad.Pending = state
		if _, err := p.AddFabric(ctx, bad); err == nil {
			t.Errorf("AddFabric with %v succeeded", state)
		}
	}
	if list, _ := p.ListFabrics(ctx); len(list) != 2 {
		t.Fatalf("a refused AddFabric left %d fabrics, want 2", len(list))
	}
}

// fabricsVIDVerification: the VID data is part of the row; it is set and
// cleared in one write, an empty slice reads back as none, and the write
// leaves the commit state alone.
func fabricsVIDVerification(ctx context.Context, t *testing.T, p store.Port) {
	idx := addFabric(ctx, t, p, 1)
	rec := fabric(2)
	rec.Pending = store.FabricPendingAdd
	pending, err := p.AddFabric(ctx, rec)
	must(t, err)
	statement, vvsc := bytes.Repeat([]byte{7}, 85), []byte{1, 2, 3}
	for _, f := range []datatype.FabricIndex{idx, pending} {
		must(t, p.UpdateFabricVendorVerification(ctx, f, vidUpdate(statement, vvsc)))
	}
	got, err := p.GetFabric(ctx, idx)
	must(t, err)
	wantEqual(t, "statement", got.VIDVerificationStatement, statement)
	wantEqual(t, "VVSC", got.VVSC, vvsc)
	wantEqual(t, "state of the committed fabric", got.Pending, store.FabricCommitted)
	if got, _ := p.GetFabric(ctx, pending); got.Pending != store.FabricPendingAdd || !bytes.Equal(got.VVSC, vvsc) {
		t.Fatalf("the pending add after the VID write = %+v", got)
	}
	must(t, p.UpdateFabricVendorVerification(ctx, idx, vidUpdate([]byte{}, nil)))
	got, err = p.GetFabric(ctx, idx)
	must(t, err)
	if got.VIDVerificationStatement != nil || got.VVSC != nil {
		t.Fatalf("cleared VID data reads back as %#v, %#v; want nil, nil", got.VIDVerificationStatement, got.VVSC)
	}
}

func identityCase(ctx context.Context, t *testing.T, p store.Port) {
	idx := addFabric(ctx, t, p, 1)
	if _, err := p.GetIdentity(ctx, idx); !errors.Is(err, store.ErrIdentityNotFound) {
		t.Fatalf("GetIdentity before an upsert = %v, want ErrIdentityNotFound", err)
	}
	rec := store.IdentityRecord{FabricIndex: idx, NOC: []byte{1, 2}, PrivateKey: bytes.Repeat([]byte{3}, 32), IPK: bytes.Repeat([]byte{4}, 16)}
	must(t, p.UpsertIdentity(ctx, rec))
	got, err := p.GetIdentity(ctx, idx)
	must(t, err)
	wantEqual(t, "GetIdentity (no ICAC)", got, rec)
	if got.ICAC != nil {
		t.Fatalf("ICAC = %#v, want nil", got.ICAC)
	}
	rec.ICAC = []byte{9, 9}
	rec.NOC = []byte{5}
	must(t, p.UpsertIdentity(ctx, rec))
	got, err = p.GetIdentity(ctx, idx)
	must(t, err)
	wantEqual(t, "GetIdentity after the second upsert", got, rec)
}

func u32(v uint32) *uint32 { return &v }
func ptr[T any](v T) *T    { return &v }

func aclCase(ctx context.Context, t *testing.T, p store.Port) {
	one := addFabric(ctx, t, p, 1)
	two := addFabric(ctx, t, p, 2)
	entries := []store.ACLEntry{
		{Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0x1122}, Position: 40},
		{
			Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup, Subjects: []uint64{1, 2},
			Targets: []store.ACLTarget{{Cluster: ptr(datatype.ClusterID(6))}, {Endpoint: ptr(datatype.EndpointNumber(3)), DeviceType: ptr(datatype.DeviceTypeID(0x100))}},
		},
	}
	must(t, p.ReplaceACL(ctx, one, entries))
	must(t, p.ReplaceACL(ctx, two, entries[:1]))
	got, err := p.ListACL(ctx, one)
	must(t, err)
	if len(got) != 2 {
		t.Fatalf("ListACL = %+v, want two entries", got)
	}
	if got[0].ID == got[1].ID {
		t.Fatalf("two entries share ID %d", got[0].ID)
	}
	for i := range got {
		want := entries[i]
		want.ID, want.FabricIndex, want.Position = got[i].ID, one, uint16(i) //nolint:gosec // i < 2
		wantEqual(t, fmt.Sprintf("ListACL()[%d]", i), got[i], want)
	}
	must(t, p.ReplaceACL(ctx, one, entries[1:]))
	got, err = p.ListACL(ctx, one)
	must(t, err)
	if len(got) != 1 || got[0].Privilege != datatype.PrivilegeOperate || got[0].Position != 0 {
		t.Fatalf("ListACL after the second replace = %+v", got)
	}
	must(t, p.ReplaceACL(ctx, one, nil))
	if got, err = p.ListACL(ctx, one); err != nil || len(got) != 0 {
		t.Fatalf("ListACL after an empty replace = %+v, %v", got, err)
	}
	if got, err = p.ListACL(ctx, two); err != nil || len(got) != 1 {
		t.Fatalf("the other fabric's ACL = %+v, %v", got, err)
	}
	if got, err = p.ListACL(ctx, 99); err != nil || len(got) != 0 {
		t.Fatalf("ListACL of an unknown fabric = %+v, %v", got, err)
	}
}

func keySet(fabric datatype.FabricIndex, id uint16) store.GroupKeySet {
	return store.GroupKeySet{
		FabricIndex: fabric, GroupKeySetID: id, SecurityPolicy: store.SecurityPolicyTrustFirst,
		EpochKey0: bytes.Repeat([]byte{byte(id)}, 16), EpochStart0: 100 + uint64(id), //nolint:gosec // the key bytes only need to differ per id
	}
}

func groupKeysCase(ctx context.Context, t *testing.T, p store.Port) {
	f := addFabric(ctx, t, p, 1)
	if _, err := p.GetGroupKeySet(ctx, f, 1); !errors.Is(err, store.ErrGroupKeySetNotFound) {
		t.Fatalf("GetGroupKeySet on a missing set = %v, want ErrGroupKeySetNotFound", err)
	}
	full := keySet(f, 1)
	full.SecurityPolicy = store.SecurityPolicyCacheAndSync
	full.EpochKey1, full.EpochStart1 = bytes.Repeat([]byte{7}, 16), 200
	full.EpochKey2, full.EpochStart2 = bytes.Repeat([]byte{8}, 16), 300
	must(t, p.UpsertGroupKeySet(ctx, full))
	got, err := p.GetGroupKeySet(ctx, f, 1)
	must(t, err)
	wantEqual(t, "GetGroupKeySet(1)", got, full)

	// An epoch start without its key is not kept.
	partial := keySet(f, 2)
	partial.EpochStart1 = 999
	must(t, p.UpsertGroupKeySet(ctx, partial))
	got, err = p.GetGroupKeySet(ctx, f, 2)
	must(t, err)
	partial.EpochStart1 = 0
	wantEqual(t, "GetGroupKeySet(2)", got, partial)

	// Upsert replaces.
	full.EpochKey2, full.EpochStart2 = nil, 0
	must(t, p.UpsertGroupKeySet(ctx, full))
	got, err = p.GetGroupKeySet(ctx, f, 1)
	must(t, err)
	wantEqual(t, "GetGroupKeySet(1) after the second upsert", got, full)

	// The key map; a map entry may name a set that does not exist yet.
	for _, m := range []store.GroupKeyMapping{
		{FabricIndex: f, GroupID: 0x30, GroupKeySetID: 2},
		{FabricIndex: f, GroupID: 0x10, GroupKeySetID: 1},
		{FabricIndex: f, GroupID: 0x20, GroupKeySetID: 77},
	} {
		must(t, p.SetGroupKeyMapping(ctx, m))
	}
	must(t, p.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: f, GroupID: 0x20, GroupKeySetID: 1}))
	maps, err := p.ListGroupKeyMappings(ctx, f)
	must(t, err)
	wantEqual(t, "ListGroupKeyMappings", maps, []store.GroupKeyMapping{
		{FabricIndex: f, GroupID: 0x30, GroupKeySetID: 2},
		{FabricIndex: f, GroupID: 0x10, GroupKeySetID: 1},
		{FabricIndex: f, GroupID: 0x20, GroupKeySetID: 1},
	})

	// Removing a set takes the map entries naming it along, and only those.
	must(t, p.RemoveGroupKeySet(ctx, f, 1))
	if _, err := p.GetGroupKeySet(ctx, f, 1); !errors.Is(err, store.ErrGroupKeySetNotFound) {
		t.Fatalf("GetGroupKeySet after RemoveGroupKeySet = %v", err)
	}
	maps, err = p.ListGroupKeyMappings(ctx, f)
	must(t, err)
	wantEqual(t, "ListGroupKeyMappings after RemoveGroupKeySet(1)", maps, []store.GroupKeyMapping{{FabricIndex: f, GroupID: 0x30, GroupKeySetID: 2}})
	must(t, p.RemoveGroupKeySet(ctx, f, 55)) // a missing set is no error

	must(t, p.RemoveGroupKeyMapping(ctx, f, 0x30))
	must(t, p.RemoveGroupKeyMapping(ctx, f, 0x30))
	if maps, err = p.ListGroupKeyMappings(ctx, f); err != nil || len(maps) != 0 {
		t.Fatalf("ListGroupKeyMappings after RemoveGroupKeyMapping = %+v, %v", maps, err)
	}
}

// groupKeysOrdering is the order ListGroupKeySets promises: by
// GroupKeySetID ascending, whatever the order of the writes.
func groupKeysOrdering(ctx context.Context, t *testing.T, p store.Port) {
	f := addFabric(ctx, t, p, 1)
	other := addFabric(ctx, t, p, 2)
	for _, id := range []uint16{3, 0, 0xFFFF, 1} {
		must(t, p.UpsertGroupKeySet(ctx, keySet(f, id)))
	}
	must(t, p.UpsertGroupKeySet(ctx, keySet(other, 2)))
	sets, err := p.ListGroupKeySets(ctx, f)
	must(t, err)
	ids := make([]uint16, 0, len(sets))
	for _, s := range sets {
		if s.FabricIndex != f {
			t.Fatalf("ListGroupKeySets(%d) returned fabric %d's set", f, s.FabricIndex)
		}
		ids = append(ids, s.GroupKeySetID)
	}
	wantEqual(t, "ListGroupKeySets order", ids, []uint16{0, 1, 3, 0xFFFF})
}

func groupsCase(ctx context.Context, t *testing.T, p store.Port) {
	f := addFabric(ctx, t, p, 1)
	if err := p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 1}); err == nil {
		t.Fatal("UpsertGroupTableEntry without endpoints succeeded")
	}
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 9, GroupName: ptr("nine"), Endpoints: []datatype.EndpointNumber{3, 2}}))
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 4, GroupName: ptr("four"), Endpoints: []datatype.EndpointNumber{1}}))
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 4, GroupName: ptr("vier"), Endpoints: []datatype.EndpointNumber{1, 5}}))
	// A GroupName of "" and no GroupName are two entries: the Groups
	// cluster names a group "" without GroupNames, Groupcast JoinGroup
	// creates one without a name (TC-SC-5.1 step 12b), and a rewrite moves
	// an entry from one to the other.
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 6, GroupName: ptr(""), Endpoints: []datatype.EndpointNumber{1}}))
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 7, Endpoints: []datatype.EndpointNumber{2}}))
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 8, GroupName: ptr("eight"), Endpoints: []datatype.EndpointNumber{2}}))
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 8, Endpoints: []datatype.EndpointNumber{2}}))
	table, err := p.ListGroupTable(ctx, f)
	must(t, err)
	wantEqual(t, "ListGroupTable", table, []store.GroupTableEntry{
		{FabricIndex: f, GroupID: 4, GroupName: ptr("vier"), Endpoints: []datatype.EndpointNumber{1, 5}},
		{FabricIndex: f, GroupID: 6, GroupName: ptr(""), Endpoints: []datatype.EndpointNumber{1}},
		{FabricIndex: f, GroupID: 7, Endpoints: []datatype.EndpointNumber{2}},
		{FabricIndex: f, GroupID: 8, Endpoints: []datatype.EndpointNumber{2}},
		{FabricIndex: f, GroupID: 9, GroupName: ptr("nine"), Endpoints: []datatype.EndpointNumber{3, 2}},
	})
	for _, id := range []datatype.GroupID{6, 7, 8, 9} {
		must(t, p.RemoveGroupTableEntry(ctx, f, id))
	}
	must(t, p.RemoveGroupTableEntry(ctx, f, 9))
	if table, err = p.ListGroupTable(ctx, f); err != nil || len(table) != 1 {
		t.Fatalf("ListGroupTable after the remove = %+v, %v", table, err)
	}

	must(t, p.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: f, GroupID: 7, McastAddrPolicy: 1, HasAuxiliaryACL: true}))
	must(t, p.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: f, GroupID: 2}))
	must(t, p.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: f, GroupID: 7, McastAddrPolicy: 0, HasAuxiliaryACL: false}))
	gc, err := p.ListGroupcastGroups(ctx, f)
	must(t, err)
	wantEqual(t, "ListGroupcastGroups", gc, []store.GroupcastGroup{{FabricIndex: f, GroupID: 2}, {FabricIndex: f, GroupID: 7}})
	must(t, p.RemoveGroupcastGroup(ctx, f, 2))
	if gc, err = p.ListGroupcastGroups(ctx, f); err != nil || len(gc) != 1 || gc[0].GroupID != 7 {
		t.Fatalf("ListGroupcastGroups after the remove = %+v, %v", gc, err)
	}

	// RemoveGroup takes the group out of both and leaves the others.
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 7, Endpoints: []datatype.EndpointNumber{1}}))
	must(t, p.RemoveGroup(ctx, f, 7))
	must(t, p.RemoveGroup(ctx, f, 7))
	if gc, err = p.ListGroupcastGroups(ctx, f); err != nil || len(gc) != 0 {
		t.Fatalf("ListGroupcastGroups after RemoveGroup = %+v, %v", gc, err)
	}
	if table, err = p.ListGroupTable(ctx, f); err != nil || len(table) != 1 || table[0].GroupID != 4 {
		t.Fatalf("ListGroupTable after RemoveGroup = %+v, %v", table, err)
	}
}

func resumptionRec(fabric datatype.FabricIndex, peer datatype.NodeID, id byte) store.ResumptionRecord {
	return store.ResumptionRecord{
		FabricIndex: fabric, PeerNodeID: peer,
		ResumptionID: bytes.Repeat([]byte{id}, 16), SharedSecret: bytes.Repeat([]byte{id + 1}, 32),
	}
}

func resumptionCase(ctx context.Context, t *testing.T, p store.Port) {
	f := addFabric(ctx, t, p, 1)
	if _, err := p.GetResumptionByPeer(ctx, f, 5); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("GetResumptionByPeer on a miss = %v, want ErrResumptionNotFound", err)
	}
	if _, err := p.GetResumptionByID(ctx, bytes.Repeat([]byte{1}, 16)); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("GetResumptionByID on a miss = %v, want ErrResumptionNotFound", err)
	}
	if _, err := p.GetResumptionByID(ctx, []byte{1}); err == nil || errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("GetResumptionByID(1 byte) = %v, want a length error", err)
	}
	bad := resumptionRec(f, 5, 1)
	bad.ResumptionID = bad.ResumptionID[:15]
	if err := p.UpsertResumption(ctx, bad); err == nil {
		t.Fatal("UpsertResumption with a 15-byte id succeeded")
	}
	bad = resumptionRec(f, 5, 1)
	bad.SharedSecret = bad.SharedSecret[:31]
	if err := p.UpsertResumption(ctx, bad); err == nil {
		t.Fatal("UpsertResumption with a 31-byte secret succeeded")
	}

	rec := resumptionRec(f, 5, 1)
	must(t, p.UpsertResumption(ctx, rec))
	got, err := p.GetResumptionByPeer(ctx, f, 5)
	must(t, err)
	if len(got.CASEAuthTags) != 0 {
		t.Fatalf("CASEAuthTags = %v, want none", got.CASEAuthTags)
	}
	got.CASEAuthTags = nil
	wantEqual(t, "GetResumptionByPeer", got, rec)

	rec2 := resumptionRec(f, 5, 3)
	rec2.CASEAuthTags = []uint32{0x00010001, 0x00020001}
	must(t, p.UpsertResumption(ctx, rec2))
	if _, err := p.GetResumptionByID(ctx, rec.ResumptionID); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("the replaced resumption id still resolves: %v", err)
	}
	got, err = p.GetResumptionByID(ctx, rec2.ResumptionID)
	must(t, err)
	wantEqual(t, "GetResumptionByID", got, rec2)

	must(t, p.UpsertResumption(ctx, resumptionRec(f, 6, 5)))
	for _, want := range []bool{true, false} {
		removed, err := p.RemoveResumption(ctx, f, 5)
		must(t, err)
		wantEqual(t, "RemoveResumption", removed, want)
	}
	if _, err := p.GetResumptionByPeer(ctx, f, 5); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("GetResumptionByPeer after RemoveResumption = %v", err)
	}
	must(t, p.RemoveResumptionsByFabric(ctx, f))
	if _, err := p.GetResumptionByPeer(ctx, f, 6); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Fatalf("GetResumptionByPeer after RemoveResumptionsByFabric = %v", err)
	}
}

// serverSubscriptionsCase checks the load order the bridge restores
// subscriptions in (ADR 0008): the least recently saved first.
func serverSubscriptionsCase(ctx context.Context, t *testing.T, p store.Port) {
	if got, err := p.LoadServerSubscriptions(ctx); err != nil || len(got) != 0 {
		t.Fatalf("LoadServerSubscriptions on an empty store = %v, %v", got, err)
	}
	must(t, p.SaveServerSubscription(ctx, 1, 1, 0x10, []byte("one")))
	must(t, p.SaveServerSubscription(ctx, 2, 2, 0x20, []byte("two")))
	must(t, p.SaveServerSubscription(ctx, 3, 1, 0x30, []byte("three")))
	must(t, p.SaveServerSubscription(ctx, 3, 1, 0x30, []byte("three'")))
	got, err := p.LoadServerSubscriptions(ctx)
	must(t, err)
	wantEqual(t, "LoadServerSubscriptions", got, [][]byte{[]byte("one"), []byte("two"), []byte("three'")})

	must(t, p.DeleteServerSubscription(ctx, 2))
	must(t, p.DeleteServerSubscription(ctx, 2))
	must(t, p.SaveServerSubscription(ctx, 4, 2, 0x40, []byte("four")))
	must(t, p.DeleteServerSubscriptionsByFabric(ctx, 1))
	got, err = p.LoadServerSubscriptions(ctx)
	must(t, err)
	wantEqual(t, "LoadServerSubscriptions after the deletes", got, [][]byte{[]byte("four")})
}

// serverSubscriptionsSaveOrder: the load order is the exact save order,
// not the subscription ids' — saves in one instant, ids descending — and a
// save of an existing row makes it the most recent. The bridge's
// re-establishment walks a peer's subscriptions newest first by this order
// and re-saves them to restore it.
func serverSubscriptionsSaveOrder(ctx context.Context, t *testing.T, p store.Port) {
	for _, id := range []byte{30, 20, 10} {
		must(t, p.SaveServerSubscription(ctx, uint32(id), 1, 0x10, []byte{id}))
	}
	got, err := p.LoadServerSubscriptions(ctx)
	must(t, err)
	wantEqual(t, "LoadServerSubscriptions after saving 30, 20, 10", got, [][]byte{{30}, {20}, {10}})
	must(t, p.SaveServerSubscription(ctx, 30, 1, 0x10, []byte{30}))
	must(t, p.SaveServerSubscription(ctx, 20, 1, 0x10, []byte{20}))
	got, err = p.LoadServerSubscriptions(ctx)
	must(t, err)
	wantEqual(t, "LoadServerSubscriptions after re-saving 30, 20", got, [][]byte{{10}, {30}, {20}})
}

func settingsCase(ctx context.Context, t *testing.T, p store.Port) {
	if v, ok, err := p.GetSetting(ctx, store.SettingNodeLabel); err != nil || ok || v != "" {
		t.Fatalf("GetSetting on a missing key = %q, %v, %v", v, ok, err)
	}
	must(t, p.SetSetting(ctx, store.SettingNodeLabel, "kitchen"))
	must(t, p.SetSetting(ctx, store.SettingLocation, ""))
	must(t, p.SetSetting(ctx, store.SettingNodeLabel, "hall"))
	if v, ok, err := p.GetSetting(ctx, store.SettingNodeLabel); err != nil || !ok || v != "hall" {
		t.Fatalf("GetSetting = %q, %v, %v; want hall", v, ok, err)
	}
	if v, ok, err := p.GetSetting(ctx, store.SettingLocation); err != nil || !ok || v != "" {
		t.Fatalf("GetSetting of an empty value = %q, %v, %v; want it present", v, ok, err)
	}

	if v, ok, err := p.GetMetadataCounter(ctx, store.MetadataKeyEventNumber); err != nil || ok || v != 0 {
		t.Fatalf("GetMetadataCounter on a missing key = %d, %v, %v", v, ok, err)
	}
	must(t, p.SetMetadataCounter(ctx, store.MetadataKeyEventNumber, 1<<40))
	if v, ok, err := p.GetMetadataCounter(ctx, store.MetadataKeyEventNumber); err != nil || !ok || v != 1<<40 {
		t.Fatalf("GetMetadataCounter = %d, %v, %v; want 1<<40", v, ok, err)
	}
	must(t, p.SetMetadataCounter(ctx, store.MetadataKeyEventNumber, 1<<62))
	if err := p.SetMetadataCounter(ctx, store.MetadataKeyEventNumber, 1<<62+1); err == nil {
		t.Fatal("SetMetadataCounter above 1<<62 succeeded")
	}
	if v, _, err := p.GetMetadataCounter(ctx, store.MetadataKeyEventNumber); err != nil || v != 1<<62 {
		t.Fatalf("a refused counter write changed the counter to %d (%v)", v, err)
	}
}

// settingsCreateCase is CreateSetting: a nil key is an error, not a
// panic; the first create writes and says so, a later one returns the stored value and writes nothing, and of
// creates that race on one key exactly one writes and every one returns
// its value.
func settingsCreateCase(ctx context.Context, t *testing.T, p store.Port) {
	if _, _, err := p.CreateSetting(ctx, nil, "v"); err == nil {
		t.Fatal("CreateSetting with a nil key: no error")
	}
	key := store.Setting("create.a")
	if v, created, err := p.CreateSetting(ctx, key, "first"); err != nil || !created || v != "first" {
		t.Fatalf("CreateSetting of an absent key = %q, %v, %v; want first, true", v, created, err)
	}
	if v, created, err := p.CreateSetting(ctx, key, "second"); err != nil || created || v != "first" {
		t.Fatalf("CreateSetting of a held key = %q, %v, %v; want first, false", v, created, err)
	}
	if v, ok, err := p.GetSetting(ctx, key); err != nil || !ok || v != "first" {
		t.Fatalf("GetSetting after two creates = %q, %v, %v; want first", v, ok, err)
	}
	race := store.Setting("create.race")
	const n = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created int
		seen    = map[string]bool{}
	)
	for i := range n {
		wg.Go(func() {
			v, c, err := p.CreateSetting(ctx, race, strconv.Itoa(i))
			if err != nil {
				t.Errorf("CreateSetting %d: %v", i, err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if c {
				created++
			}
			seen[v] = true
		})
	}
	wg.Wait()
	if created != 1 || len(seen) != 1 {
		t.Fatalf("%d racing creates: %d wrote, %d values returned; want one and one", n, created, len(seen))
	}
}

// settingsKindsCase: a key's kind is its declaration's — a store without
// a sealer keeps a SecretSetting's value as it is, under its name, so a
// Setting of the same name reads it — and one name given as both kinds in
// one SetSettings is ErrSettingKind with nothing written.
func settingsKindsCase(ctx context.Context, t *testing.T, p store.Port) {
	must(t, p.SetSetting(ctx, store.SecretSetting("kind.secret"), "s"))
	if v, ok, err := p.GetSetting(ctx, store.SecretSetting("kind.secret")); err != nil || !ok || v != "s" {
		t.Fatalf("GetSetting of a SecretSetting = %q, %v, %v; want s", v, ok, err)
	}
	err := p.SetSettings(ctx, map[store.SettingKey]string{store.Setting("kind.both"): "a", store.SecretSetting("kind.both"): "b", store.Setting("kind.other"): "c"})
	if !errors.Is(err, store.ErrSettingKind) {
		t.Fatalf("SetSettings with one name as both kinds = %v; want ErrSettingKind", err)
	}
	for _, k := range []string{"kind.both", "kind.other"} {
		if _, ok, err := p.GetSetting(ctx, store.Setting(k)); err != nil || ok {
			t.Fatalf("%s after the refused SetSettings: ok=%v err=%v; want absent", k, ok, err)
		}
	}
}

// setSettingsCase is the atomic multi-key write: every key lands, an
// existing key is overwritten, an empty value is a value, an empty or nil
// map writes nothing, and the map stays the caller's. That a failing write
// leaves none of the keys behind needs a provoked failure, which only an
// implementation's own test can arrange (store: TestSetSettingsAllOrNothing).
func setSettingsCase(ctx context.Context, t *testing.T, p store.Port) {
	must(t, p.SetSettings(ctx, nil))
	must(t, p.SetSettings(ctx, map[store.SettingKey]string{}))
	for _, k := range []string{"multi.a", "multi.b", "multi.c"} {
		if _, ok, err := p.GetSetting(ctx, store.Setting(k)); err != nil || ok {
			t.Fatalf("an empty SetSettings wrote %q: ok=%v err=%v", k, ok, err)
		}
	}
	must(t, p.SetSetting(ctx, store.Setting("multi.a"), "old"))
	values := map[store.SettingKey]string{store.Setting("multi.a"): "1", store.Setting("multi.b"): "", store.Setting("multi.c"): "3"}
	must(t, p.SetSettings(ctx, values))
	values[store.Setting("multi.a")] = "mutated"
	delete(values, store.Setting("multi.c"))
	for k, want := range map[string]string{"multi.a": "1", "multi.b": "", "multi.c": "3"} {
		if v, ok, err := p.GetSetting(ctx, store.Setting(k)); err != nil || !ok || v != want {
			t.Errorf("GetSetting(%q) after SetSettings = %q, %v, %v; want %q", k, v, ok, err, want)
		}
	}
}

func otaCase(ctx context.Context, t *testing.T, p store.Port) {
	one := addFabric(ctx, t, p, 1)
	two := addFabric(ctx, t, p, 2)
	if got, err := p.ListDefaultOTAProviders(ctx); err != nil || len(got) != 0 {
		t.Fatalf("ListDefaultOTAProviders on an empty store = %v, %v", got, err)
	}
	must(t, p.ReplaceDefaultOTAProviders(ctx, two, []store.OTAProviderLocation{{ProviderNodeID: 0x22, Endpoint: 0}}))
	must(t, p.ReplaceDefaultOTAProviders(ctx, one, []store.OTAProviderLocation{
		{FabricIndex: 77, ProviderNodeID: 0x12, Endpoint: 2},
		{ProviderNodeID: 0x11, Endpoint: 1},
	}))
	got, err := p.ListDefaultOTAProviders(ctx)
	must(t, err)
	wantEqual(t, "ListDefaultOTAProviders", got, []store.OTAProviderLocation{
		{FabricIndex: one, ProviderNodeID: 0x12, Endpoint: 2},
		{FabricIndex: one, ProviderNodeID: 0x11, Endpoint: 1},
		{FabricIndex: two, ProviderNodeID: 0x22, Endpoint: 0},
	})
	must(t, p.ReplaceDefaultOTAProviders(ctx, one, nil))
	got, err = p.ListDefaultOTAProviders(ctx)
	must(t, err)
	wantEqual(t, "ListDefaultOTAProviders after clearing fabric 1", got, []store.OTAProviderLocation{{FabricIndex: two, ProviderNodeID: 0x22}})

	if state, ok, err := p.LoadOTARequestorState(ctx); err != nil || ok || state != nil {
		t.Fatalf("LoadOTARequestorState before a save = %v, %v, %v", state, ok, err)
	}
	must(t, p.SaveOTARequestorState(ctx, []byte{1, 2, 3}))
	state, ok, err := p.LoadOTARequestorState(ctx)
	if err != nil || !ok || !bytes.Equal(state, []byte{1, 2, 3}) {
		t.Fatalf("LoadOTARequestorState = %v, %v, %v", state, ok, err)
	}
}

// icdCase: registrations per fabric in registration order, a replace that
// leaves the other fabric's, the key and the subject round-tripped, and the
// counter before and after its first save.
func icdCase(ctx context.Context, t *testing.T, p store.Port) {
	one := addFabric(ctx, t, p, 1)
	two := addFabric(ctx, t, p, 2)
	if got, err := p.ListICDRegistrations(ctx); err != nil || len(got) != 0 {
		t.Fatalf("ListICDRegistrations on an empty store = %v, %v", got, err)
	}
	key := func(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }
	must(t, p.ReplaceICDRegistrations(ctx, two, []store.ICDRegistration{{CheckInNodeID: 0x22, MonitoredSubject: 0x22, Key: key(2)}}))
	must(t, p.ReplaceICDRegistrations(ctx, one, []store.ICDRegistration{
		{FabricIndex: 9, CheckInNodeID: 0x12, MonitoredSubject: 0xFFFF_FFFD_0001_0002, Key: key(1), ClientType: 1},
		{CheckInNodeID: 0x11, MonitoredSubject: 0x11, Key: key(3)},
	}))
	got, err := p.ListICDRegistrations(ctx)
	must(t, err)
	wantEqual(t, "ListICDRegistrations", got, []store.ICDRegistration{
		{FabricIndex: one, CheckInNodeID: 0x12, MonitoredSubject: 0xFFFF_FFFD_0001_0002, Key: key(1), ClientType: 1},
		{FabricIndex: one, CheckInNodeID: 0x11, MonitoredSubject: 0x11, Key: key(3)},
		{FabricIndex: two, CheckInNodeID: 0x22, MonitoredSubject: 0x22, Key: key(2)},
	})
	must(t, p.ReplaceICDRegistrations(ctx, one, nil))
	got, err = p.ListICDRegistrations(ctx)
	must(t, err)
	wantEqual(t, "ListICDRegistrations after clearing fabric 1", got, []store.ICDRegistration{{FabricIndex: two, CheckInNodeID: 0x22, MonitoredSubject: 0x22, Key: key(2)}})

	if c, ok, err := p.LoadICDCounter(ctx); err != nil || ok || c != 0 {
		t.Fatalf("LoadICDCounter before a save = %d, %v, %v", c, ok, err)
	}
	must(t, p.SaveICDCounter(ctx, 0xffffffff))
	if c, ok, err := p.LoadICDCounter(ctx); err != nil || !ok || c != 0xffffffff {
		t.Fatalf("LoadICDCounter = %#x, %v, %v", c, ok, err)
	}
}

func presetsCase(ctx context.Context, t *testing.T, p store.Port) {
	if pr, act, ok, err := p.LoadThermostatPresets(ctx, "t1"); err != nil || ok || pr != nil || act != nil {
		t.Fatalf("LoadThermostatPresets before a save = %v, %v, %v, %v", pr, act, ok, err)
	}
	must(t, p.SaveThermostatPresets(ctx, "t1", []byte{0x15, 0x18}, []byte{0xAA}))
	must(t, p.SaveThermostatPresets(ctx, "t2", nil, nil))
	pr, act, ok, err := p.LoadThermostatPresets(ctx, "t1")
	if err != nil || !ok || !bytes.Equal(pr, []byte{0x15, 0x18}) || !bytes.Equal(act, []byte{0xAA}) {
		t.Fatalf("LoadThermostatPresets(t1) = %v, %v, %v, %v", pr, act, ok, err)
	}
	pr, act, ok, err = p.LoadThermostatPresets(ctx, "t2")
	if err != nil || !ok || pr == nil || len(pr) != 0 || act != nil {
		t.Fatalf("LoadThermostatPresets(t2) = %#v, %#v, %v, %v; want empty presets and no handle", pr, act, ok, err)
	}
	must(t, p.SaveThermostatPresets(ctx, "t1", []byte{0x17}, nil))
	pr, act, _, err = p.LoadThermostatPresets(ctx, "t1")
	if err != nil || !bytes.Equal(pr, []byte{0x17}) || act != nil {
		t.Fatalf("LoadThermostatPresets(t1) after the second save = %v, %v, %v", pr, act, err)
	}
	ps := store.NewThermostatPresetStore(p, "t1")
	must(t, ps.SavePresets(ctx, []byte{0x18}, []byte{1}))
	if pr, act, ok, err = ps.LoadPresets(ctx); err != nil || !ok || !bytes.Equal(pr, []byte{0x18}) || !bytes.Equal(act, []byte{1}) {
		t.Fatalf("ThermostatPresetStore.LoadPresets = %v, %v, %v, %v", pr, act, ok, err)
	}
}

func doorLocksCase(ctx context.Context, t *testing.T, p store.Port) {
	if auth, saved, err := p.LoadDoorLockAuth(ctx, "lock"); err != nil || saved || !reflect.DeepEqual(auth, store.DoorLockAuth{}) {
		t.Fatalf("LoadDoorLockAuth before a save = %+v, %v, %v", auth, saved, err)
	}
	expires := int64(1_700_000_000_000)
	auth := store.DoorLockAuth{
		Users: []store.DoorLockUser{
			{
				UserIndex: 2, UserName: "b", UserStatus: 1, UserType: 0, Credentials: []store.DoorLockCredentialRef{{Type: 1, Index: 1}},
				CreatorFabricIndex: 1, LastModifiedFabricIndex: 2, ExpiringUserExpiresAt: &expires,
				CreatedThroughMatter: true, ModifiedThroughMatter: true,
			},
			{UserIndex: 1, UserName: "a", UserUniqueID: u32(42), UserStatus: 1},
		},
		Credentials: []store.DoorLockCredential{
			{Type: 2, Index: 1, Data: []byte{9}},
			{Type: 1, Index: 3, Data: []byte{8}},
			{Type: 1, Index: 1, Data: []byte{7}, CreatorFabricIndex: 1, LastModifiedFabricIndex: 1, ModifiedThroughMatter: true},
			{Type: 1, Index: 2, Data: []byte{6}, CreatorFabricIndex: 2, LastModifiedFabricIndex: 2, CreatedThroughMatter: true, ModifiedThroughMatter: true},
		},
		WeekDaySchedules: []store.DoorLockWeekDaySchedule{
			{WeekDayIndex: 2, UserIndex: 1, DaysMask: 3, StartHour: 8, EndHour: 17},
			{WeekDayIndex: 1, UserIndex: 2, DaysMask: 1},
			{WeekDayIndex: 1, UserIndex: 1, DaysMask: 2, StartMinute: 30, EndMinute: 45},
		},
		YearDaySchedules: []store.DoorLockYearDaySchedule{
			{YearDayIndex: 2, UserIndex: 1, LocalStartTime: 10, LocalEndTime: 20},
			{YearDayIndex: 1, UserIndex: 1, LocalStartTime: 1, LocalEndTime: 2},
		},
		HolidaySchedules: []store.DoorLockHolidaySchedule{
			{HolidayIndex: 3, LocalStartTime: 5, LocalEndTime: 6, OperatingMode: 1},
			{HolidayIndex: 1, LocalStartTime: 3, LocalEndTime: 4},
		},
	}
	must(t, p.SaveDoorLockAuth(ctx, "lock", auth))
	got, saved, err := p.LoadDoorLockAuth(ctx, "lock")
	if err != nil || !saved {
		t.Fatalf("LoadDoorLockAuth = %v, %v", saved, err)
	}
	want := store.DoorLockAuth{
		Users: []store.DoorLockUser{
			{UserIndex: 1, UserName: "a", UserUniqueID: u32(42), UserStatus: 1, Credentials: []store.DoorLockCredentialRef{}},
			auth.Users[0],
		},
		Credentials:      []store.DoorLockCredential{auth.Credentials[2], auth.Credentials[3], auth.Credentials[1], auth.Credentials[0]},
		WeekDaySchedules: []store.DoorLockWeekDaySchedule{auth.WeekDaySchedules[2], auth.WeekDaySchedules[0], auth.WeekDaySchedules[1]},
		YearDaySchedules: []store.DoorLockYearDaySchedule{auth.YearDaySchedules[1], auth.YearDaySchedules[0]},
		HolidaySchedules: []store.DoorLockHolidaySchedule{auth.HolidaySchedules[1], auth.HolidaySchedules[0]},
	}
	wantEqual(t, "LoadDoorLockAuth", got, want)

	if _, saved, _ := p.LoadDoorLockAuth(ctx, "other"); saved {
		t.Fatal("another endpoint reads as saved")
	}
	dup := store.DoorLockAuth{Users: []store.DoorLockUser{{UserIndex: 1}, {UserIndex: 1}}}
	if err := p.SaveDoorLockAuth(ctx, "lock", dup); err == nil {
		t.Fatal("SaveDoorLockAuth with a user index twice succeeded")
	}
	if got, _, err = p.LoadDoorLockAuth(ctx, "lock"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("a refused save changed the records: %+v, %v", got, err)
	}
	must(t, p.SaveDoorLockAuth(ctx, "lock", store.DoorLockAuth{}))
	got, saved, err = p.LoadDoorLockAuth(ctx, "lock")
	if err != nil || !saved || !reflect.DeepEqual(got, store.DoorLockAuth{}) {
		t.Fatalf("LoadDoorLockAuth after an empty save = %+v, %v, %v; want saved and empty", got, saved, err)
	}
}

// endpointRecordsCase: DeleteEndpointRecords leaves nothing kept under the
// keys it names — each load answers as before the first save — and every
// other key's records as they are, a key that begins with a deleted one
// included.
func endpointRecordsCase(ctx context.Context, t *testing.T, p store.Port) {
	t.Helper()
	auth := store.DoorLockAuth{
		Users:            []store.DoorLockUser{{UserIndex: 1, UserName: "a", Credentials: []store.DoorLockCredentialRef{{Type: 1, Index: 1}}}},
		Credentials:      []store.DoorLockCredential{{Type: 1, Index: 1, Data: []byte{7}}},
		WeekDaySchedules: []store.DoorLockWeekDaySchedule{{WeekDayIndex: 1, UserIndex: 1, DaysMask: 1}},
		YearDaySchedules: []store.DoorLockYearDaySchedule{{YearDayIndex: 1, UserIndex: 1, LocalEndTime: 2}},
		HolidaySchedules: []store.DoorLockHolidaySchedule{{HolidayIndex: 1, LocalEndTime: 4}},
	}
	keys := []string{"a", "b", "a.c", "ab"}
	for _, k := range keys {
		must(t, p.SaveDoorLockAuth(ctx, k, auth))
		must(t, p.SaveThermostatPresets(ctx, k, []byte{0x15, 0x18}, []byte{1}))
		must(t, store.NewThermostatSuggestionStore(p, k).SaveSuggestions(ctx, []byte{0x16, 0x18}, ptr(uint8(3))))
	}
	var records store.EndpointRecords = p
	must(t, records.DeleteEndpointRecords(ctx))
	must(t, records.DeleteEndpointRecords(ctx, "a", "b", "never saved"))
	for i, k := range keys {
		kept := i >= 2
		got, saved, err := p.LoadDoorLockAuth(ctx, k)
		if err != nil || saved != kept || kept != (len(got.Users) == 1 && len(got.Credentials) == 1 && len(got.WeekDaySchedules) == 1 && len(got.YearDaySchedules) == 1 && len(got.HolidaySchedules) == 1) {
			t.Errorf("LoadDoorLockAuth(%q) = %+v, %v, %v; want kept %v", k, got, saved, err, kept)
		}
		if _, _, ok, err := p.LoadThermostatPresets(ctx, k); err != nil || ok != kept {
			t.Errorf("LoadThermostatPresets(%q): %v, %v; want kept %v", k, ok, err, kept)
		}
		if _, overridden, ok, err := store.NewThermostatSuggestionStore(p, k).LoadSuggestions(ctx); err != nil || ok != kept || kept != (overridden != nil) {
			t.Errorf("LoadSuggestions(%q): %v, %v, %v; want kept %v", k, overridden, ok, err, kept)
		}
	}
	// The mark that records were saved is gone too: a save of the other
	// tables does not bring the deleted ones back.
	must(t, p.SaveDoorLockAuth(ctx, "a", store.DoorLockAuth{}))
	if got, saved, err := p.LoadDoorLockAuth(ctx, "a"); err != nil || !saved || !reflect.DeepEqual(got, store.DoorLockAuth{}) {
		t.Errorf("LoadDoorLockAuth after a delete and an empty save = %+v, %v, %v; want saved and empty", got, saved, err)
	}
}

// unknownFabricRefused is the foreign key of every fabric-owned row.
func unknownFabricRefused(ctx context.Context, t *testing.T, p store.Port) {
	const missing = 42
	for name, err := range map[string]error{
		"UpsertIdentity":             p.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: missing, NOC: []byte{1}, PrivateKey: []byte{2}, IPK: []byte{3}}),
		"ReplaceACL":                 p.ReplaceACL(ctx, missing, []store.ACLEntry{{Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{1}}}),
		"UpsertGroupKeySet":          p.UpsertGroupKeySet(ctx, keySet(missing, 1)),
		"SetGroupKeyMapping":         p.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: missing, GroupID: 1, GroupKeySetID: 1}),
		"UpsertGroupTableEntry":      p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: missing, GroupID: 1, Endpoints: []datatype.EndpointNumber{1}}),
		"UpsertGroupcastGroup":       p.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: missing, GroupID: 1}),
		"UpsertResumption":           p.UpsertResumption(ctx, resumptionRec(missing, 1, 1)),
		"ReplaceDefaultOTAProviders": p.ReplaceDefaultOTAProviders(ctx, missing, []store.OTAProviderLocation{{ProviderNodeID: 1}}),
		"ReplaceICDRegistrations":    p.ReplaceICDRegistrations(ctx, missing, []store.ICDRegistration{{CheckInNodeID: 1, Key: make([]byte, 16)}}),
	} {
		if err == nil {
			t.Errorf("%s for an unknown fabric succeeded", name)
		}
	}
	// Writes that add no row need no fabric.
	must(t, p.ReplaceACL(ctx, missing, nil))
	must(t, p.ReplaceDefaultOTAProviders(ctx, missing, nil))
	must(t, p.ReplaceICDRegistrations(ctx, missing, nil))
}

// seedFabricRows writes one row of every fabric-owned kind the cascade
// removes (store/port.go): identity, ACL, key set, key map, group table,
// groupcast, resumption, default OTA provider, ICD registration.
func seedFabricRows(ctx context.Context, t *testing.T, p store.Port, f datatype.FabricIndex) {
	t.Helper()
	must(t, p.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: f, NOC: []byte{byte(f)}, PrivateKey: []byte{2}, IPK: bytes.Repeat([]byte{3}, 16)}))
	must(t, p.ReplaceACL(ctx, f, []store.ACLEntry{{Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(f)}}}))
	must(t, p.UpsertGroupKeySet(ctx, keySet(f, 1)))
	must(t, p.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: f, GroupID: 1, GroupKeySetID: 1}))
	must(t, p.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: 1, Endpoints: []datatype.EndpointNumber{1}}))
	must(t, p.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: f, GroupID: 1}))
	must(t, p.UpsertResumption(ctx, resumptionRec(f, 7, byte(f))))
	must(t, p.ReplaceDefaultOTAProviders(ctx, f, []store.OTAProviderLocation{{ProviderNodeID: datatype.NodeID(f)}}))
	must(t, p.ReplaceICDRegistrations(ctx, f, []store.ICDRegistration{{CheckInNodeID: datatype.NodeID(f), Key: make([]byte, 16)}}))
}

// allFabricRows and noFabricRows are what [fabricRows] counts for a fabric
// [seedFabricRows] seeded, and for one whose rows are gone.
var (
	allFabricRows = map[string]int{"identity": 1, "acl": 1, "key sets": 1, "key map": 1, "group table": 1, "groupcast": 1, "resumption": 1, "ota": 1, "icd": 1}
	noFabricRows  = map[string]int{"identity": 0, "acl": 0, "key sets": 0, "key map": 0, "group table": 0, "groupcast": 0, "resumption": 0, "ota": 0, "icd": 0}
)

// fabricRows counts the fabric's rows of each kind seedFabricRows writes.
func fabricRows(ctx context.Context, p store.Port, f datatype.FabricIndex) map[string]int {
	n := map[string]int{"identity": 0, "resumption": 0, "ota": 0, "icd": 0}
	if _, err := p.GetIdentity(ctx, f); err == nil {
		n["identity"]++
	}
	acl, _ := p.ListACL(ctx, f)
	n["acl"] = len(acl)
	sets, _ := p.ListGroupKeySets(ctx, f)
	n["key sets"] = len(sets)
	maps, _ := p.ListGroupKeyMappings(ctx, f)
	n["key map"] = len(maps)
	table, _ := p.ListGroupTable(ctx, f)
	n["group table"] = len(table)
	gc, _ := p.ListGroupcastGroups(ctx, f)
	n["groupcast"] = len(gc)
	if _, err := p.GetResumptionByPeer(ctx, f, 7); err == nil {
		n["resumption"]++
	}
	ota, _ := p.ListDefaultOTAProviders(ctx)
	for _, o := range ota {
		if o.FabricIndex == f {
			n["ota"]++
		}
	}
	regs, _ := p.ListICDRegistrations(ctx)
	for _, r := range regs {
		if r.FabricIndex == f {
			n["icd"]++
		}
	}
	return n
}

// fabricCascade is the removal of a fabric: everything it owns goes, the
// other fabric's rows and the rows no fabric owns stay. matter.js runs the
// fabric storage's clearAll (FabricManager.ts:291-300).
func fabricCascade(ctx context.Context, t *testing.T, p store.Port) {
	one := addFabric(ctx, t, p, 1)
	two := addFabric(ctx, t, p, 2)
	for _, f := range []datatype.FabricIndex{one, two} {
		seedFabricRows(ctx, t, p, f)
		must(t, p.SaveServerSubscription(ctx, uint32(f), f, 7, []byte{byte(f)}))
	}
	must(t, p.SaveThermostatPresets(ctx, "t", []byte{1}, nil))
	must(t, p.SaveDoorLockAuth(ctx, "lock", store.DoorLockAuth{Users: []store.DoorLockUser{{UserIndex: 1, CreatorFabricIndex: one}}}))
	must(t, p.SetSetting(ctx, store.Setting("k"), "v"))

	must(t, p.RemoveFabric(ctx, one))

	wantEqual(t, "the removed fabric's rows", fabricRows(ctx, p, one), noFabricRows)
	wantEqual(t, "the other fabric's rows", fabricRows(ctx, p, two), allFabricRows)
	if _, err := p.GetResumptionByID(ctx, resumptionRec(one, 7, byte(one)).ResumptionID); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Errorf("the removed fabric's resumption id still resolves: %v", err)
	}

	subs, err := p.LoadServerSubscriptions(ctx)
	must(t, err)
	wantEqual(t, "server subscriptions after RemoveFabric", subs, [][]byte{{byte(two)}})
	if _, _, ok, _ := p.LoadThermostatPresets(ctx, "t"); !ok {
		t.Error("RemoveFabric removed the thermostat presets")
	}
	if auth, saved, _ := p.LoadDoorLockAuth(ctx, "lock"); !saved || len(auth.Users) != 1 {
		t.Error("RemoveFabric removed the door-lock records")
	}
	if _, ok, _ := p.GetSetting(ctx, store.Setting("k")); !ok {
		t.Error("RemoveFabric removed a setting")
	}
}

// copiesCase: a caller that mutates what it wrote or what it read does not
// change the store.
func copiesCase(ctx context.Context, t *testing.T, p store.Port) {
	rec := fabric(1)
	idx, err := p.AddFabric(ctx, rec)
	must(t, err)
	rec.RootPublicKey[1] ^= 0xFF
	rec.RootCert[0] ^= 0xFF
	got, err := p.GetFabric(ctx, idx)
	must(t, err)
	if !bytes.Equal(got.RootPublicKey, fabric(1).RootPublicKey) || !bytes.Equal(got.RootCert, fabric(1).RootCert) {
		t.Fatal("mutating the written FabricRecord changed the store")
	}
	got.RootPublicKey[1] ^= 0xFF
	if again, _ := p.GetFabric(ctx, idx); !bytes.Equal(again.RootPublicKey, fabric(1).RootPublicKey) {
		t.Fatal("mutating a read FabricRecord changed the store")
	}

	entries := []store.ACLEntry{{Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{1}, Targets: []store.ACLTarget{{Cluster: ptr(datatype.ClusterID(6))}}}}
	must(t, p.ReplaceACL(ctx, idx, entries))
	entries[0].Subjects[0] = 99
	*entries[0].Targets[0].Cluster = 99
	acl, err := p.ListACL(ctx, idx)
	must(t, err)
	if acl[0].Subjects[0] != 1 || *acl[0].Targets[0].Cluster != 6 {
		t.Fatal("mutating the written ACL changed the store")
	}
	acl[0].Subjects[0] = 98
	*acl[0].Targets[0].Cluster = 98
	if again, _ := p.ListACL(ctx, idx); again[0].Subjects[0] != 1 || *again[0].Targets[0].Cluster != 6 {
		t.Fatal("mutating a read ACL changed the store")
	}

	e := store.GroupTableEntry{FabricIndex: idx, GroupID: 1, Endpoints: []datatype.EndpointNumber{1}}
	must(t, p.UpsertGroupTableEntry(ctx, e))
	e.Endpoints[0] = 9
	if table, _ := p.ListGroupTable(ctx, idx); table[0].Endpoints[0] != 1 {
		t.Fatal("mutating a written GroupTableEntry changed the store")
	}

	payload := []byte("sub")
	must(t, p.SaveServerSubscription(ctx, 1, idx, 1, payload))
	payload[0] = 'X'
	subs, err := p.LoadServerSubscriptions(ctx)
	must(t, err)
	if string(subs[0]) != "sub" {
		t.Fatal("mutating a written subscription payload changed the store")
	}
	subs[0][0] = 'Y'
	if again, _ := p.LoadServerSubscriptions(ctx); string(again[0]) != "sub" {
		t.Fatal("mutating a read subscription payload changed the store")
	}

	copiesResumption(ctx, t, p, idx)

	presets := []byte{1}
	must(t, p.SaveThermostatPresets(ctx, "t", presets, nil))
	presets[0] = 2
	if pr, _, _, _ := p.LoadThermostatPresets(ctx, "t"); pr[0] != 1 {
		t.Fatal("mutating written presets changed the store")
	}

	auth := store.DoorLockAuth{
		Users:       []store.DoorLockUser{{UserIndex: 1, UserUniqueID: u32(5), Credentials: []store.DoorLockCredentialRef{{Type: 1, Index: 1}}}},
		Credentials: []store.DoorLockCredential{{Type: 1, Index: 1, Data: []byte{7}}},
	}
	must(t, p.SaveDoorLockAuth(ctx, "lock", auth))
	*auth.Users[0].UserUniqueID = 6
	auth.Users[0].Credentials[0].Index = 2
	auth.Credentials[0].Data[0] = 8
	got2, _, err := p.LoadDoorLockAuth(ctx, "lock")
	must(t, err)
	if *got2.Users[0].UserUniqueID != 5 || got2.Users[0].Credentials[0].Index != 1 || got2.Credentials[0].Data[0] != 7 {
		t.Fatal("mutating written door-lock records changed the store")
	}
}

// copiesResumption: a resumption record written and read is copied both
// ways — its id, its secret and its CATs.
func copiesResumption(ctx context.Context, t *testing.T, p store.Port, idx datatype.FabricIndex) {
	res := resumptionRec(idx, 7, 1)
	res.CASEAuthTags = []uint32{0x00010001}
	must(t, p.UpsertResumption(ctx, res))
	res.ResumptionID[0] ^= 0xFF
	res.SharedSecret[0] ^= 0xFF
	res.CASEAuthTags[0] = 9
	gotRes, err := p.GetResumptionByPeer(ctx, idx, 7)
	must(t, err)
	if want := resumptionRec(idx, 7, 1); !bytes.Equal(gotRes.ResumptionID, want.ResumptionID) || !bytes.Equal(gotRes.SharedSecret, want.SharedSecret) || gotRes.CASEAuthTags[0] != 0x00010001 {
		t.Fatal("mutating a written ResumptionRecord changed the store")
	}
	gotRes.ResumptionID[0] ^= 0xFF
	gotRes.SharedSecret[0] ^= 0xFF
	gotRes.CASEAuthTags[0] = 9
	if again, _ := p.GetResumptionByPeer(ctx, idx, 7); !bytes.Equal(again.ResumptionID, resumptionRec(idx, 7, 1).ResumptionID) ||
		!bytes.Equal(again.SharedSecret, resumptionRec(idx, 7, 1).SharedSecret) || again.CASEAuthTags[0] != 0x00010001 {
		t.Fatal("mutating a read ResumptionRecord changed the store")
	}
}

// copiesVIDCase: the VID data of a fabric, written by AddFabric or
// UpdateFabricVendorVerification and read back, is copied both ways.
func copiesVIDCase(ctx context.Context, t *testing.T, p store.Port) {
	idx := addFabric(ctx, t, p, 1)
	statement, vvsc := []byte{1, 2}, []byte{3, 4}
	must(t, p.UpdateFabricVendorVerification(ctx, idx, vidUpdate(statement, vvsc)))
	statement[0], vvsc[0] = 0xEE, 0xEE
	got, err := p.GetFabric(ctx, idx)
	must(t, err)
	if !bytes.Equal(got.VIDVerificationStatement, []byte{1, 2}) || !bytes.Equal(got.VVSC, []byte{3, 4}) {
		t.Fatal("mutating the written VID data changed the store")
	}
	got.VIDVerificationStatement[0], got.VVSC[0] = 0xDD, 0xDD
	if list, _ := p.ListFabrics(ctx); !bytes.Equal(list[0].VIDVerificationStatement, []byte{1, 2}) || !bytes.Equal(list[0].VVSC, []byte{3, 4}) {
		t.Fatal("mutating read VID data changed the store")
	}
	withVID := fabric(9)
	withVID.VIDVerificationStatement, withVID.VVSC = []byte{5}, []byte{6}
	vidIdx, err := p.AddFabric(ctx, withVID)
	must(t, err)
	withVID.VIDVerificationStatement[0], withVID.VVSC[0] = 0xCC, 0xCC
	if again, _ := p.GetFabric(ctx, vidIdx); !bytes.Equal(again.VIDVerificationStatement, []byte{5}) || !bytes.Equal(again.VVSC, []byte{6}) {
		t.Fatal("mutating the VID data of a written FabricRecord changed the store")
	}
}

// concurrentCase runs writers and readers of several areas at once; under
// the race detector it is the check that the implementation synchronises.
func concurrentCase(ctx context.Context, t *testing.T, p store.Port) {
	fabrics := []datatype.FabricIndex{addFabric(ctx, t, p, 1), addFabric(ctx, t, p, 2), addFabric(ctx, t, p, 3), addFabric(ctx, t, p, 4)}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i, f := range fabrics {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 10 {
				key := fmt.Sprintf("k%d", i)
				if err := p.SetSetting(ctx, store.Setting(key), strconv.Itoa(j)); err != nil {
					errs <- err
					return
				}
				if _, _, err := p.GetSetting(ctx, store.Setting(key)); err != nil {
					errs <- err
					return
				}
				if err := p.ReplaceACL(ctx, f, []store.ACLEntry{{Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(j)}}}); err != nil {
					errs <- err
					return
				}
				if _, err := p.ListACL(ctx, f); err != nil {
					errs <- err
					return
				}
				if err := p.SaveServerSubscription(ctx, uint32(i*100+j), f, 1, []byte{byte(j)}); err != nil { //nolint:gosec // small
					errs <- err
					return
				}
				if _, err := p.ListFabrics(ctx); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	subs, err := p.LoadServerSubscriptions(ctx)
	must(t, err)
	if len(subs) != 40 {
		t.Fatalf("LoadServerSubscriptions after the writers = %d rows, want 40", len(subs))
	}
	for _, f := range fabrics {
		acl, err := p.ListACL(ctx, f)
		must(t, err)
		if len(acl) != 1 || acl[0].Subjects[0] != 9 {
			t.Fatalf("fabric %d ACL after the writers = %+v", f, acl)
		}
	}
}

// constraintsCase is the rest of what the SQLite schema refuses: an ACL
// entry's privilege and auth mode outside their enums, one resumption id
// for two peers, and every door-lock record index used twice. A refused
// write changes nothing.
func constraintsCase(ctx context.Context, t *testing.T, p store.Port) {
	f := addFabric(ctx, t, p, 1)
	for _, e := range []store.ACLEntry{
		{Privilege: 0, AuthMode: datatype.AuthModeCASE},
		{Privilege: 6, AuthMode: datatype.AuthModeCASE},
		{Privilege: datatype.PrivilegeView, AuthMode: 0},
		{Privilege: datatype.PrivilegeView, AuthMode: 4},
		{Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeInternal},
	} {
		if err := p.ReplaceACL(ctx, f, []store.ACLEntry{e}); err == nil {
			t.Errorf("ReplaceACL with privilege %d, auth mode %d succeeded", e.Privilege, e.AuthMode)
		}
	}

	must(t, p.UpsertResumption(ctx, resumptionRec(f, 1, 1)))
	if err := p.UpsertResumption(ctx, resumptionRec(f, 2, 1)); err == nil {
		t.Error("UpsertResumption of another peer under the same resumption id succeeded")
	}
	if _, err := p.GetResumptionByPeer(ctx, f, 2); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Errorf("the refused resumption was stored: %v", err)
	}

	for name, auth := range map[string]store.DoorLockAuth{
		"credential": {Credentials: []store.DoorLockCredential{{Type: 1, Index: 1}, {Type: 1, Index: 1}}},
		"week day":   {WeekDaySchedules: []store.DoorLockWeekDaySchedule{{WeekDayIndex: 1, UserIndex: 1}, {WeekDayIndex: 1, UserIndex: 1}}},
		"year day":   {YearDaySchedules: []store.DoorLockYearDaySchedule{{YearDayIndex: 1, UserIndex: 1}, {YearDayIndex: 1, UserIndex: 1}}},
		"holiday":    {HolidaySchedules: []store.DoorLockHolidaySchedule{{HolidayIndex: 1}, {HolidayIndex: 1}}},
	} {
		if err := p.SaveDoorLockAuth(ctx, "lock", auth); err == nil {
			t.Errorf("SaveDoorLockAuth with a %s index twice succeeded", name)
		}
	}
	if _, saved, err := p.LoadDoorLockAuth(ctx, "lock"); err != nil || saved {
		t.Errorf("a refused SaveDoorLockAuth marked the lock saved (%v)", err)
	}
	// The same index for two users is two week-day schedules.
	must(t, p.SaveDoorLockAuth(ctx, "lock", store.DoorLockAuth{WeekDaySchedules: []store.DoorLockWeekDaySchedule{{WeekDayIndex: 1, UserIndex: 1}, {WeekDayIndex: 1, UserIndex: 2}}}))
}

// keyLengthsCase: both backends refuse on write a key a read would refuse —
// an IPK that is not 16 bytes, an epoch key that is not 16 bytes, a
// resumption secret that is not 32 bytes — and store an empty EpochKey1 /
// EpochKey2 as absent (nil, its start 0). An empty private key is stored
// and read back empty: a host's operational keystore keeps the key.
func keyLengthsCase(ctx context.Context, t *testing.T, p store.Port) {
	f := addFabric(ctx, t, p, 1)
	ipk, key := bytes.Repeat([]byte{4}, 16), bytes.Repeat([]byte{3}, 32)
	for name, rec := range map[string]store.IdentityRecord{
		"a 15-byte IPK": {FabricIndex: f, NOC: []byte{1}, PrivateKey: key, IPK: ipk[:15]},
		"a 17-byte IPK": {FabricIndex: f, NOC: []byte{1}, PrivateKey: key, IPK: append(bytes.Clone(ipk), 0)},
	} {
		if err := p.UpsertIdentity(ctx, rec); err == nil {
			t.Errorf("UpsertIdentity with %s succeeded", name)
		}
	}
	if _, err := p.GetIdentity(ctx, f); !errors.Is(err, store.ErrIdentityNotFound) {
		t.Errorf("a refused identity was stored: %v", err)
	}
	for name, k := range map[string][]byte{"an empty key": {}, "no private key": nil} {
		if err := p.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: f, NOC: []byte{1}, PrivateKey: k, IPK: ipk}); err != nil {
			t.Fatalf("UpsertIdentity with %s: %v", name, err)
		}
		if got, err := p.GetIdentity(ctx, f); err != nil || len(got.PrivateKey) != 0 {
			t.Errorf("GetIdentity after %s = %x, %v; want an empty key", name, got.PrivateKey, err)
		}
	}
	must(t, p.RemoveFabric(ctx, f))
	f = addFabric(ctx, t, p, 1)
	good := keySet(f, 1)
	for name, ks := range map[string]store.GroupKeySet{
		"a 15-byte EpochKey0": func() store.GroupKeySet { k := good; k.EpochKey0 = k.EpochKey0[:15]; return k }(),
		"no EpochKey0":        func() store.GroupKeySet { k := good; k.EpochKey0 = nil; return k }(),
		"a 2-byte EpochKey1":  func() store.GroupKeySet { k := good; k.EpochKey1, k.EpochStart1 = []byte{1, 2}, 5; return k }(),
		"a 17-byte EpochKey2": func() store.GroupKeySet {
			k := good
			k.EpochKey2, k.EpochStart2 = bytes.Repeat([]byte{2}, 17), 6
			return k
		}(),
	} {
		if err := p.UpsertGroupKeySet(ctx, ks); err == nil {
			t.Errorf("UpsertGroupKeySet with %s succeeded", name)
		}
	}
	if _, err := p.GetGroupKeySet(ctx, f, 1); !errors.Is(err, store.ErrGroupKeySetNotFound) {
		t.Errorf("a refused key set was stored: %v", err)
	}
	empty := good
	empty.EpochKey1, empty.EpochStart1 = []byte{}, 7
	must(t, p.UpsertGroupKeySet(ctx, empty))
	got, err := p.GetGroupKeySet(ctx, f, 1)
	if err != nil || got.EpochKey1 != nil || got.EpochStart1 != 0 || !bytes.Equal(got.EpochKey0, good.EpochKey0) {
		t.Errorf("an empty EpochKey1 reads back %x (start %d), %v; want absent", got.EpochKey1, got.EpochStart1, err)
	}
	if err := p.UpsertResumption(ctx, store.ResumptionRecord{
		FabricIndex: f, PeerNodeID: 5, ResumptionID: bytes.Repeat([]byte{1}, 16), SharedSecret: bytes.Repeat([]byte{1}, 31),
	}); err == nil {
		t.Error("UpsertResumption with a 31-byte secret succeeded")
	}
}

// vendorUpdate is the [store.FabricVendorUpdate] that writes the vendor id
// alone.
func vendorUpdate(v datatype.VendorID) store.FabricVendorUpdate {
	return store.FabricVendorUpdate{VendorID: &v}
}

// vidUpdate is the [store.FabricVendorUpdate] that writes the VID
// verification data alone.
func vidUpdate(statement, vvsc []byte) store.FabricVendorUpdate {
	return store.FabricVendorUpdate{SetVIDData: true, Statement: statement, VVSC: vvsc}
}
