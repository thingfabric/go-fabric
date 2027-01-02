// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// newStoreStart builds a node on s, starts and stops it, and returns what it
// logged at Warn and its start report's store.
func newStoreStart(t *testing.T, s node.Store) (warned string, rep *diagreport.StartStore, err error) {
	t.Helper()
	var log bytes.Buffer
	cfg := minimalConfig(nil)
	cfg.Store = s
	cfg.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))
	n, err := node.New(t.Context(), cfg)
	if err != nil {
		if r, ok := diagreport.ReportOf(err); ok {
			rep = r.Startup.Store
		}
		return log.String(), rep, err
	}
	defer func() {
		if err := n.Stop(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	// The report is kept once the start's probes have run.
	kept := make(chan string, 1)
	defer n.OnDiagnosticReport(func(_ context.Context, s node.DiagnosticReportSummary) { kept <- s.ID })()
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, ok := n.DiagnosticReport(<-kept)
	if !ok {
		t.Fatal("the start report is not kept")
	}
	return log.String(), r.Startup.Store, nil
}

// A node whose database holds no store starts new and says so, in the log
// and in its start report: at a first start, and when the file it ran on is
// gone or empty. A start on its store says nothing.
func TestANewStoreIsSaid(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "node.db")
	check := func(when string, want bool) {
		t.Helper()
		warned, rep, err := newStoreStart(t, node.StorePath{Path: path})
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got := strings.Contains(warned, "matter.node.store.new") && strings.Contains(warned, path); got != want {
			t.Errorf("%s: warned = %v, want %v:\n%s", when, got, want, warned)
		}
		if rep == nil || rep.New != want {
			t.Errorf("%s: the report's store is %+v, want New %v", when, rep, want)
		}
	}
	check("the first start", true)
	check("the second start", false)
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	check("an emptied file", true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("a missing file", true)
}

// With MustExist a database without a store fails New with the typed error
// and its code, and nothing is made in its place; one with a store starts,
// also after a factory reset.
func TestStoreMustExist(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "node.db")
	refused := func(when string, s node.Store) {
		t.Helper()
		warned, rep, err := newStoreStart(t, s)
		if !errors.Is(err, store.ErrNoStore) {
			t.Fatalf("%s: New = %v, want ErrNoStore", when, err)
		}
		if r, _ := diagreport.ReportOf(err); r == nil || r.Diagnosis.Code != diagreport.CodeStoreMissing {
			t.Errorf("%s: diagnosis %+v, want %s", when, r, diagreport.CodeStoreMissing)
		}
		if warned != "" || rep == nil || rep.New {
			t.Errorf("%s: a refused start claims a new store: %q, %+v", when, warned, rep)
		}
	}
	refused("a missing file", node.StorePath{Path: path, MustExist: true})
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused start created the file (%v)", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refused("an empty file", node.StorePath{Path: path, MustExist: true})
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Errorf("the refused start wrote the file: %v, %v", info, err)
	}
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "host.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	refused("a host's empty database", node.StoreDB{DB: db, MustExist: true})

	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: path}
	n, err := node.New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.FactoryReset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if warned, rep, err := newStoreStart(t, node.StorePath{Path: path, MustExist: true}); err != nil || rep.New || strings.Contains(warned, "store.new") {
		t.Errorf("after a factory reset: %v, %+v, %q; want a start on the store", err, rep, warned)
	}

	// A restore that was decided is a store, though the file is not there yet.
	if err := os.Rename(path, path+".restore-pending"); err != nil {
		t.Fatal(err)
	}
	if _, rep, err := newStoreStart(t, node.StorePath{Path: path, MustExist: true}); err != nil || rep.New {
		t.Errorf("on a decided restore: %v, %+v; want a start on the store", err, rep)
	}
}
