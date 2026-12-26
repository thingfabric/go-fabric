// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"database/sql"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// TestGroupsRequestDuringSet: a request made while Set changes the group waits
// for it and leaves with the new key to the new address, never with the old
// key to the new one, which no member could read.
func TestGroupsRequestDuringSet(t *testing.T) {
	t.Parallel()
	const group = 0x0101
	sends := &groupSends{}
	_, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.GroupTransport = sends })
	ctx, g := t.Context(), c.Groups()
	invoke := func() error { return g.Invoke(ctx, group, onoff.OnRequest{}, controller.GroupRequestOptions{}) }
	if err := g.Set(ctx, controller.Group{ID: group, KeySet: groupKeySet(5, 1)}); err != nil {
		t.Fatal(err)
	}
	if err := invoke(); err != nil {
		t.Fatal(err)
	}
	_, oldSession := sends.last(t)

	// The policy is in force and the key is not yet when the manager tells of
	// the group's properties.
	began, done := false, make(chan error, 1)
	controller.OnGroupPolicyChanged(c, func() {
		if began {
			return
		}
		began = true
		go func() { done <- invoke() }()
		select {
		case err := <-done:
			done <- err
		case <-time.After(200 * time.Millisecond):
		}
	})
	if err := g.Set(ctx, controller.Group{ID: group, KeySet: groupKeySet(6, 2), AddressPolicy: controller.GroupAddressIANA}); err != nil {
		t.Fatal(err)
	}
	if !began {
		t.Fatal("no request was made during Set")
	}
	if err := <-done; err != nil {
		t.Fatalf("the request made during Set: %v", err)
	}
	to, session := sends.last(t)
	if !to.Equal(net.ParseIP("ff05::fa")) {
		t.Errorf("the request went to %s, want ff05::fa", to)
	}
	if err := invoke(); err != nil {
		t.Fatal(err)
	}
	_, newSession := sends.last(t)
	if session != newSession || session == oldSession {
		t.Errorf("the request left under session %x, want the new key's %x (the old one's is %x)", session, newSession, oldSession)
	}
}

// refuseMapping makes the store refuse to map a group to a key set until the
// returned function lifts it.
func refuseMapping(t *testing.T, db *sql.DB) (lift func()) {
	t.Helper()
	exec := func(stmt string) {
		if _, err := db.ExecContext(context.WithoutCancel(t.Context()), stmt); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER refuse_mapping BEFORE INSERT ON matter_group_key_map BEGIN SELECT RAISE(ABORT, 'mapping refused'); END`)
	return func() { exec(`DROP TRIGGER refuse_mapping`) }
}

// TestGroupsKeepNoUnmappedKeySet: the key set of a Set that failed before the
// group was mapped to it does not stay in the store, and Remove takes one that
// was left there; key set 0 and a mapped one stay.
func TestGroupsKeepNoUnmappedKeySet(t *testing.T) {
	t.Parallel()
	var (
		sqlDB *sql.DB
		db    *store.Store
	)
	_, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { sqlDB, db = cfg.DB, store.New(cfg.DB) })
	ctx, g, idx := t.Context(), c.Groups(), c.Fabric().FabricIndex
	want := func(when string, ids ...uint16) {
		t.Helper()
		sets, err := db.ListGroupKeySets(ctx, idx)
		if err != nil {
			t.Fatal(err)
		}
		ok := len(sets) == len(ids)
		for i := range ids {
			ok = ok && sets[i].GroupKeySetID == ids[i]
		}
		if !ok {
			t.Errorf("%s: %d key sets, want %v", when, len(sets), ids)
		}
	}
	put := func(id uint16) {
		t.Helper()
		ks := groupKeySet(id, 9)
		ks.FabricIndex = datatype.FabricIndex(idx)
		if err := db.UpsertGroupKeySet(ctx, ks); err != nil {
			t.Fatal(err)
		}
	}
	put(0)
	if err := g.Set(ctx, controller.Group{ID: 1, KeySet: groupKeySet(5, 1)}); err != nil {
		t.Fatal(err)
	}

	lift := refuseMapping(t, sqlDB)
	if err := g.Set(ctx, controller.Group{ID: 2, KeySet: groupKeySet(6, 2)}); err == nil {
		t.Fatal("Set succeeded without the mapping")
	}
	want("after the failed Set", 0, 5)
	lift()

	put(7)
	if err := g.Remove(ctx, 2); err != nil {
		t.Fatal(err)
	}
	want("after Remove of a group the controller does not hold", 0, 5)
	put(7)
	if err := g.Remove(ctx, 1); err != nil {
		t.Fatal(err)
	}
	want("after Remove", 0)
}
