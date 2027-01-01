// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package groups

import (
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// A group whose last endpoint leaves goes with its Groupcast properties or
// stays whole: a removal the database refuses half-way is one the next
// RemoveGroup finds again, and after that nothing of the group is left.
func TestRemovingAGroupIsOneWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const group = datatype.GroupID(0x0101)
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	key := make([]byte, 65)
	key[0] = 4
	fabric, err := st.AddFabric(ctx, store.FabricRecord{FabricID: 1, NodeID: 2, RootPublicKey: key, RootCert: []byte{0x15, 0x18}, VendorID: 0xFFF1, CompressedID: [8]byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddEndpointForGroup(ctx, fabric, group, 3, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateGroupProperties(ctx, fabric, group, func(p *GroupProperties) { p.McastAddrPolicy = defaultMcastAddrPolicy ^ 1 }); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER refuse BEFORE DELETE ON matter_groupcast_groups BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveEndpoint(ctx, fabric, 3, group, false); err == nil {
		t.Fatal("the refused removal succeeded")
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER refuse`); err != nil {
		t.Fatal(err)
	}
	if existing, err := m.RemoveEndpoint(ctx, fabric, 3, group, false); err != nil || !existing {
		t.Errorf("the removal tried again = %v, %v; want the member found", existing, err)
	}
	if table, err := st.ListGroupTable(ctx, fabric); err != nil || len(table) != 0 {
		t.Errorf("group table %+v, %v; want none", table, err)
	}
	if props, err := st.ListGroupcastGroups(ctx, fabric); err != nil || len(props) != 0 {
		t.Errorf("groupcast groups %+v, %v; want none", props, err)
	}
}
