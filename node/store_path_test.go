// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"

	"thingfabric.dev/go-fabric/node"
)

// Store.Path: the node opens the file, Stop closes it, and the next node on
// the same file reads what the first one stored.
func TestStorePathOpensAndCloses(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "path.db")
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: path}
	n, err := node.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Store().SetSetting(ctx, store.Setting("bs.path"), "kept"); err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := n.Store().GetSetting(ctx, store.Setting("bs.path")); err == nil {
		t.Fatal("the store answers after Stop: the node did not close its handle")
	}

	again := newNode(t, cfg)
	v, found, err := again.Store().GetSetting(ctx, store.Setting("bs.path"))
	if err != nil || !found || v != "kept" {
		t.Fatalf("second node reads %q %v %v, want the first node's value", v, found, err)
	}
}

// The Store variants exclude each other by type (#126); Validate checks
// what the types do not: a variant at all, its required field, a sealer
// beside a credential override, and a variant of the three, not a pointer.
func TestStoreVariantsValidate(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "db.db"))
	sealer, err := node.NewAESGCMSealer(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		store node.Store
		ok    bool
	}{
		{"path", node.StorePath{Path: filepath.Join(t.TempDir(), "path.db")}, true},
		{"db", node.StoreDB{DB: db}, true},
		{"ports", node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}, true},
		{"none", nil, false},
		{"path empty", node.StorePath{}, false},
		{"db nil", node.StoreDB{}, false},
		{"ports without endpoints", node.StorePorts{Credentials: memstore.New()}, false},
		{"sealer beside credentials", node.StoreDB{DB: db, Sealer: sealer, Credentials: memstore.New()}, false},
		{"pointer", &node.StorePath{Path: filepath.Join(t.TempDir(), "p.db")}, false},
	} {
		cfg := minimalConfig(db)
		cfg.Store = tc.store
		if err := cfg.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: Validate = %v, want ok %v", tc.name, err, tc.ok)
		} else if err != nil && !errors.Is(err, node.ErrInvalidConfig) {
			t.Errorf("%s: %v, want ErrInvalidConfig", tc.name, err)
		}
	}
}
