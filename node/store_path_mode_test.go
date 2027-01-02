// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/internal/smalldisk"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// modeOf is the journal mode the file at path has.
func modeOf(t *testing.T, path string) string {
	t.Helper()
	db := openSQLite(t, path)
	defer func() { _ = db.Close() }()
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	return mode
}

// killedInAWrite is a copy of the store at path as a process leaves it that is
// killed while a transaction is under way: its rollback journal beside it, and the
// pages it holds the former content of already written.
func killedInAWrite(t *testing.T, path string) string {
	t.Helper()
	// A cache of few pages writes an open transaction into the file.
	db, err := store.OpenSQLite(path, "cache_size(5)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`DELETE FROM matter_endpoints`,
		`DELETE FROM matter_acl_entries`,
		`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 500)
			INSERT INTO matter_settings (key, value) SELECT 'unconfirmed.' || x, hex(randomblob(200)) FROM c`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	left := filepath.Join(t.TempDir(), "node.db")
	for _, suffix := range []string{"", "-journal"} {
		b, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(left+suffix, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return left
}

// A node keeps its file in the write-ahead log: a new one, one an earlier release
// kept in the rollback journal, and one whose process was killed in a write, whose
// journal is played back first. What the release stored is there as before.
func TestStorePathIsInTheWriteAheadLog(t *testing.T) {
	t.Parallel()
	t.Run("a new store", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "node.db")
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePath{Path: path}
		newNode(t, cfg)
		if got := modeOf(t, path); got != "wal" {
			t.Errorf("the mode is %s", got)
		}
	})
	for _, killed := range []bool{false, true} {
		name := "of an earlier release"
		if killed {
			name = "of an earlier release, killed in a write"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := upgradeFixtureNamed(t, "v0.51.0-clear")
			path := fx.copyTo(t)
			if got := modeOf(t, path); got != "delete" {
				t.Fatalf("the fixture is in mode %s", got)
			}
			if killed {
				path = killedInAWrite(t, path)
			}
			resumption := &handshake.MemoryResumptionStore{}
			for _, r := range fx.keys.Resumptions {
				if err := resumption.SaveResumptionRecord(t.Context(), handshake.ResumptionRecord{
					Peer: fx.peer(r.Fabric), SharedSecret: r.SharedSecret, ResumptionID: r.ResumptionID,
				}); err != nil {
					t.Fatal(err)
				}
			}
			fx.holdsInNode(t, path, nil, resumption, 1)
			if got := modeOf(t, path); got != "wal" {
				t.Errorf("the mode is %s", got)
			}
		})
	}
}

// A node that ran on a disk starts on it when no block is free, serves what is
// stored and refuses a change; with room it takes one, without a restart. The store
// of an earlier release starts there too.
func TestANodeStartsOnAFullDisk(t *testing.T) {
	t.Parallel()
	disk := smalldisk.New(t)
	for _, earlier := range []bool{false, true} {
		path := filepath.Join(disk.Dir, "node.db")
		cfg := minimalConfig(nil)
		if earlier {
			path = filepath.Join(disk.Dir, "earlier.db")
		}
		run := func() *node.Node {
			t.Helper()
			n, err := node.New(t.Context(), cfg)
			if err != nil {
				t.Fatalf("earlier %v: New: %v", earlier, err)
			}
			if err := n.Start(t.Context()); err != nil {
				t.Fatalf("earlier %v: Start: %v", earlier, err)
			}
			return n
		}
		if earlier { // which kept its file in the rollback journal
			cfg.Store = node.StoreDB{DB: openSQLite(t, path)}
		} else {
			cfg.Store = node.StorePath{Path: path}
		}
		if err := run().Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if db, ok := cfg.Store.(node.StoreDB); ok {
			if err := db.DB.Close(); err != nil {
				t.Fatal(err)
			}
		}
		cfg.Store = node.StorePath{Path: path}
		disk.Fill()
		n := run()
		if n.LocalAddr() == "" {
			t.Errorf("earlier %v: the node serves nothing", earlier)
		}
		if err := n.Root().BasicInformation.SetNodeLabel(t.Context(), "refused"); err == nil {
			t.Errorf("earlier %v: a label the disk has no room for was confirmed", earlier)
		}
		disk.Free()
		if err := n.Root().BasicInformation.SetNodeLabel(t.Context(), "kept"); err != nil {
			t.Errorf("earlier %v: a label once there is room: %v", earlier, err)
		}
		if err := n.Stop(t.Context()); err != nil {
			t.Error(err)
		}
	}
}

// After Stop the file alone is the whole store, also where a write was cut short
// before it.
func TestAStoppedStorePathIsWholeInItsFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "node.db")
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: path}
	n := newNode(t, cfg)
	label := n.Root().BasicInformation
	if err := label.SetNodeLabel(t.Context(), "confirmed"); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			for {
				if err := n.Store().SetSetting(ctx, store.Setting("host.cut"), "x"); err != nil {
					done <- err
					return
				}
			}
		}()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("the cut write = %v", err)
		}
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() != 0 {
		t.Errorf("the log after Stop: %v, %v; want it empty", info, err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	alone := filepath.Join(t.TempDir(), "node.db")
	if err := os.WriteFile(alone, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Store = node.StorePath{Path: alone, MustExist: true}
	if got, _, err := newNode(t, cfg).Store().GetSetting(t.Context(), store.SettingNodeLabel); err != nil || got != "confirmed" {
		t.Errorf("the node on the file alone has the label %q, %v", got, err)
	}
}
