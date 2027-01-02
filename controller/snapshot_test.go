// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// TestControllerSnapshotStore (#763): the snapshot of a running
// controller's database holds its paired node and its CA, a controller
// built on it has the same root of trust, and a closed controller refuses
// with ErrClosed.
func TestControllerSnapshotStore(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dev := site.AddDevice(fabrictest.Topology{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	run(func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	ctx := t.Context()
	root := bytes.Clone(c.Fabric().CA.RootCert())
	path := filepath.Join(t.TempDir(), "controller.db")
	if err := c.SnapshotStore(ctx, path); err != nil {
		t.Fatalf("SnapshotStore: %v", err)
	}
	run(func(ctx context.Context) error { return c.Close(ctx) })
	if err := c.SnapshotStore(ctx, filepath.Join(t.TempDir(), "late.db")); !errors.Is(err, controller.ErrClosed) {
		t.Errorf("SnapshotStore after Close = %v, want ErrClosed", err)
	}

	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := errors.Join(store.Apply(ctx, db, nil), sqlstore.Apply(ctx, db, nil)); err != nil {
		t.Fatal(err)
	}
	if ids, err := sqlstore.New(db).NodeIDs(ctx); err != nil || len(ids) != 1 {
		t.Errorf("nodes in the snapshot = %v, %v; want the paired one", ids, err)
	}
	cfg.DB = db
	var again *controller.Controller
	run(func(ctx context.Context) (err error) { again, err = controller.New(ctx, cfg); return err })
	defer run(func(ctx context.Context) error { return again.Close(ctx) })
	if !bytes.Equal(again.Fabric().CA.RootCert(), root) {
		t.Error("a controller on the snapshot has another root of trust")
	}
}
