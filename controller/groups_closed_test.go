// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// TestGroupsAfterClose: the groups answer ErrClosed after Close, whether the
// host took them before or asks for them then, and Set writes nothing.
func TestGroupsAfterClose(t *testing.T) {
	t.Parallel()
	var db *store.Store
	site, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { db = store.New(cfg.DB) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	before := c.Groups()
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	for when, groups := range map[string]func() *controller.Groups{
		"taken before":    func() *controller.Groups { return before },
		"asked for after": c.Groups,
	} {
		_, listErr := groups().List(ctx)
		for name, err := range map[string]error{
			"Set":    groups().Set(ctx, controller.Group{ID: 0x0101, KeySet: groupKeySet(0x01A1, 0)}),
			"Remove": groups().Remove(ctx, 0x0101),
			"List":   listErr,
			"Invoke": groups().Invoke(ctx, 0x0101, onoff.OnRequest{}, controller.GroupRequestOptions{}),
			"Write":  groups().Write(ctx, 0x0101, client.AttributePath{}, nil, controller.GroupRequestOptions{}),
		} {
			if !errors.Is(err, controller.ErrClosed) {
				t.Errorf("%s of the groups %s Close = %v, want ErrClosed", name, when, err)
			}
		}
	}
	if sets, err := db.ListGroupKeySets(ctx, c.Fabric().FabricIndex); err != nil || len(sets) != 0 {
		t.Fatalf("key sets after the refused Set: %v (%v), want none", sets, err)
	}
}

// TestGroupsListOvertakenByClose: a List that still reads when the controller
// closes, and the host the database behind it, answers ErrClosed and not the
// database's error.
func TestGroupsListOvertakenByClose(t *testing.T) {
	t.Parallel()
	var db *sql.DB
	site, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { db = cfg.DB })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	g := c.Groups()
	// The one connection the database may have is taken, so List waits for it.
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waiting := db.Stats().WaitCount
	listed := going(func() error { _, err := g.List(ctx); return err })
	if err := site.Eventually(ctx, "List to wait for the database", func() bool { return db.Stats().WaitCount > waiting }); err != nil {
		t.Fatal(err)
	}
	closed := going(func() error { return site.Run(ctx, c.Close) })
	if err := site.Eventually(ctx, "Close to begin", func() bool { return c.Peers() == nil }); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if err := within(t, listed); !errors.Is(err, controller.ErrClosed) {
		t.Errorf("List = %v, want ErrClosed", err)
	}
	_ = conn.Close()
	_ = within(t, closed) // the database went before the controller had closed
}
