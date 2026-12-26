// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// TestGroupsAfterClose: the groups a host took before Close answer ErrClosed
// after it, and Set writes nothing.
func TestGroupsAfterClose(t *testing.T) {
	t.Parallel()
	var db *store.Store
	site, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { db = store.New(cfg.DB) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	g := c.Groups()
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	_, listErr := g.List(ctx)
	for name, err := range map[string]error{
		"Set":    g.Set(ctx, controller.Group{ID: 0x0101, KeySet: groupKeySet(0x01A1, 0)}),
		"Remove": g.Remove(ctx, 0x0101),
		"List":   listErr,
		"Invoke": g.Invoke(ctx, 0x0101, onoff.OnRequest{}, controller.GroupRequestOptions{}),
		"Write":  g.Write(ctx, 0x0101, client.AttributePath{}, nil, controller.GroupRequestOptions{}),
	} {
		if !errors.Is(err, controller.ErrClosed) {
			t.Errorf("%s after Close = %v, want ErrClosed", name, err)
		}
	}
	if sets, err := db.ListGroupKeySets(ctx, c.Fabric().FabricIndex); err != nil || len(sets) != 0 {
		t.Fatalf("key sets after the refused Set: %v (%v), want none", sets, err)
	}
}
