// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ca_test

import (
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/store"
)

// TestNoSerialRepeatsAfterARestore: a CA that came back with a snapshot issues no
// certificate under a serial number it has used since, after a second restore of the
// same snapshot either, and goes on counting from there.
func TestNoSerialRepeatsAfterARestore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	path, snapshot := filepath.Join(dir, "controller.db"), filepath.Join(dir, "snapshot.db")
	seen := map[string]bool{}
	// run issues n certificates as one run of the controller, and then snapshots.
	run := func(n int, snap bool) {
		t.Helper()
		db, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if err := store.Apply(ctx, db, nil); err != nil {
			t.Fatal(err)
		}
		c, err := ca.New(ctx, ca.Config{Store: ca.SettingStore{Settings: store.New(db)}})
		if err != nil {
			t.Fatal(err)
		}
		pub, err := fixedKey(t, 1).PublicKey.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		for range n {
			noc, err := c.GenerateNOC(ctx, pub, 1, 2, nil)
			if err != nil {
				t.Fatal(err)
			}
			cert, err := mattercert.Decode(noc)
			if err != nil {
				t.Fatal(err)
			}
			if seen[string(cert.SerialNumber)] {
				t.Fatalf("serial number %x a second time", cert.SerialNumber)
			}
			seen[string(cert.SerialNumber)] = true
		}
		if snap {
			if err := store.Snapshot(ctx, db, snapshot); err != nil {
				t.Fatal(err)
			}
		}
	}
	run(2, true)
	run(3, false)
	for range 2 {
		if err := store.Restore(ctx, snapshot, path); err != nil {
			t.Fatal(err)
		}
		run(3, false)
		run(3, false)
	}
}
