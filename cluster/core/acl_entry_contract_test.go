// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// TestACLEntryContractAuthModeByName (#713): the stored auth mode is the
// wire value (store/acl.go: PASE 1, CASE 2, Group 3) and the contract's
// has other ordinals (contract/subject.go: PASE 2, CASE 3, Group 4), so the
// edge maps by name. A value that names no entry's auth mode maps to the
// zero of the other side.
func TestACLEntryContractAuthModeByName(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		stored store.AuthMode
		port   contract.AuthMode
	}{
		{store.AuthModePASE, contract.AuthModePASE},
		{store.AuthModeCASE, contract.AuthModeCASE},
		{store.AuthModeGroup, contract.AuthModeGroup},
	} {
		if got := contractAuthMode(c.stored); got != c.port {
			t.Errorf("contractAuthMode(%d) = %v, want %v", c.stored, got, c.port)
		}
		if got := storeAuthMode(c.port); got != c.stored {
			t.Errorf("storeAuthMode(%v) = %d, want %d", c.port, got, c.stored)
		}
	}
	if got := contractAuthMode(0); got != contract.AuthModeNone {
		t.Errorf("contractAuthMode(0) = %v, want none", got)
	}
	if got := contractAuthMode(4); got != contract.AuthModeNone {
		t.Errorf("contractAuthMode(4) = %v, want none", got)
	}
	for _, m := range []contract.AuthMode{contract.AuthModeNone, contract.AuthModeInternal, contract.AuthMode(9)} {
		if got := storeAuthMode(m); got != 0 {
			t.Errorf("storeAuthMode(%v) = %d, want 0", m, got)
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
		ID: 7, Position: 3, FabricIndex: 4, Privilege: store.PrivilegeOperate, AuthMode: store.AuthModeGroup,
		Subjects: []uint64{0x0101}, Targets: []store.ACLTarget{{Cluster: &cl}, {Endpoint: &ep, DeviceType: &dt}},
	}
	port := contractACLEntry(stored)
	want := contract.ACLEntry{
		FabricIndex: 4, Privilege: contract.PrivilegeOperate, AuthMode: contract.AuthModeGroup,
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
