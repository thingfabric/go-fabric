// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// TestACLEntryContractAuthModeEntryOnly (#713, #33): the store and the
// port share datatype.AuthMode, numbered as the wire enum. The edge carries
// an entry auth mode (PASE, CASE, Group) as is and reads every other value —
// none, the node itself, an unknown number — as datatype.AuthModeNone, so
// neither a stored row nor a host's entry can name the node itself.
func TestACLEntryContractAuthModeEntryOnly(t *testing.T) {
	t.Parallel()
	for _, m := range []datatype.AuthMode{datatype.AuthModePASE, datatype.AuthModeCASE, datatype.AuthModeGroup} {
		if got := entryAuthMode(m); got != m {
			t.Errorf("entryAuthMode(%v) = %v, want %v", m, got, m)
		}
	}
	for _, m := range []datatype.AuthMode{datatype.AuthModeNone, datatype.AuthModeInternal, datatype.AuthModeGroup + 1, datatype.AuthMode(9)} {
		if got := entryAuthMode(m); got != datatype.AuthModeNone {
			t.Errorf("entryAuthMode(%d) = %v, want none", m, got)
		}
		if got := contractACLEntry(store.ACLEntry{AuthMode: m}).AuthMode; got != datatype.AuthModeNone {
			t.Errorf("stored auth mode %d reaches the port as %v, want none", m, got)
		}
		if got := storeACLEntry(contract.ACLEntry{AuthMode: m}).AuthMode; got != datatype.AuthModeNone {
			t.Errorf("port auth mode %d reaches the store as %v, want none", m, got)
		}
	}
}

// TestACLEntryContractRoundTrip (#713): a stored entry converts to the
// port value and back whole, but for the row's ID and Position, and the
// port value shares no slice with the stored entry.
func TestACLEntryContractRoundTrip(t *testing.T) {
	t.Parallel()
	cl, ep, dt := datatype.ClusterID(6), datatype.EndpointNumber(2), datatype.DeviceTypeID(0x100)
	stored := store.ACLEntry{
		ID: 7, Position: 3, FabricIndex: 4, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup,
		Subjects: []uint64{0x0101}, Targets: []store.ACLTarget{{Cluster: &cl}, {Endpoint: &ep, DeviceType: &dt}},
	}
	port := contractACLEntry(stored)
	want := contract.ACLEntry{
		FabricIndex: 4, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup,
		Subjects: []uint64{0x0101}, Targets: []contract.ACLTarget{{Cluster: &cl}, {Endpoint: &ep, DeviceType: &dt}},
	}
	if !reflect.DeepEqual(port, want) {
		t.Fatalf("contractACLEntry = %+v, want %+v", port, want)
	}
	port.Subjects[0] = 0xFFFF
	if stored.Subjects[0] != 0x0101 {
		t.Fatal("the port value shares its Subjects with the stored entry")
	}
	port.Subjects[0] = 0x0101
	back := storeACLEntry(port)
	stored.ID, stored.Position = 0, 0
	if !reflect.DeepEqual(back, stored) {
		t.Fatalf("storeACLEntry = %+v, want %+v", back, stored)
	}
	if got := contractACLEntry(store.ACLEntry{FabricIndex: 1}); got.Targets != nil || got.Subjects != nil {
		t.Fatalf("an entry without targets converts to %+v, want nil Targets (every cluster)", got)
	}
}

// failingACLRows is an ACL store whose read fails.
type failingACLRows struct{ err error }

func (f failingACLRows) ListACL(context.Context, datatype.FabricIndex) ([]store.ACLEntry, error) {
	return nil, f.err
}

// rowsACL is an ACL store over fixed rows.
type rowsACL []store.ACLEntry

func (r rowsACL) ListACL(context.Context, datatype.FabricIndex) ([]store.ACLEntry, error) {
	return r, nil
}

// TestStoredACLFailsClosed (#713): the stored ACL the dispatcher reads
// through StoredACL is an error without a store and passes a store error
// on, so the access check denies (endpoint.TopologyDispatcher.CheckACL
// answers UnsupportedAccess on a lister error); rows convert by name,
// nil stays nil.
func TestStoredACLFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if _, err := (StoredACL{}).ListACL(ctx, 1); err == nil {
		t.Fatal("StoredACL without a store listed without an error")
	}
	boom := errors.New("boom")
	if _, err := (StoredACL{Store: failingACLRows{boom}}).ListACL(ctx, 1); !errors.Is(err, boom) {
		t.Fatalf("store error %v, want %v", err, boom)
	}
	if got, err := (StoredACL{Store: rowsACL(nil)}).ListACL(ctx, 1); err != nil || got != nil {
		t.Fatalf("an empty store listed %v, %v; want nil, nil", got, err)
	}
	got, err := (StoredACL{Store: rowsACL{{ID: 9, Position: 1, FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{5}}}}).ListACL(ctx, 1)
	want := []contract.ACLEntry{{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{5}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("StoredACL listed %+v, %v; want %+v", got, err, want)
	}
}
