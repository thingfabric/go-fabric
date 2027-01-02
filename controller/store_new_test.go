// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// A controller that makes a fabric because its database holds none says so,
// in the log and in its start report: at a first start, and when the file it
// ran on is empty. On its store it says nothing, and with DBMustExist it does
// not start on an empty one.
func TestANewFabricIsSaid(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "c.db")
	// start builds a controller on the file, runs fn and closes it.
	start := func(mustExist bool, fn func(ctx context.Context, c *controller.Controller) error) (warned string, err error) {
		t.Helper()
		db, oerr := controller.OpenDB(path)
		if oerr != nil {
			t.Fatal(oerr)
		}
		defer func() { _ = db.Close() }()
		var log bytes.Buffer
		cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
		cfg.DB, cfg.DBMustExist = db, mustExist
		cfg.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))
		if rerr := site.Run(t.Context(), func(ctx context.Context) error {
			var c *controller.Controller
			if c, err = controller.New(ctx, cfg); c == nil {
				return nil
			}
			return errors.Join(fn(ctx, c), c.Close(ctx))
		}); rerr != nil {
			t.Fatal(rerr)
		}
		return log.String(), err
	}
	check := func(when string, want bool) {
		t.Helper()
		warned, err := start(false, func(_ context.Context, c *controller.Controller) error {
			heads := c.DiagnosticReports(diagreport.KindStartup)
			if len(heads) == 0 {
				return errors.New("no start report")
			}
			r, ok := c.DiagnosticReport(heads[0].ID)
			if !ok || r.Startup.Store == nil || r.Startup.Store.New != want {
				t.Errorf("%s: the report's store is %+v, want New %v", when, r.Startup.Store, want)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got := strings.Contains(warned, "matter.controller.fabric.new") && strings.Contains(warned, path); got != want {
			t.Errorf("%s: warned = %v, want %v:\n%s", when, got, want, warned)
		}
	}
	check("the first start", true)
	check("the second start", false)
	nothing := func(context.Context, *controller.Controller) error { return nil }
	if _, err := start(true, nothing); err != nil {
		t.Errorf("DBMustExist on the controller's database: %v", err)
	}
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	warned, err := start(true, nothing)
	if !errors.Is(err, store.ErrNoStore) || strings.Contains(warned, "fabric.new") {
		t.Errorf("DBMustExist on an emptied database: %v, want ErrNoStore:\n%s", err, warned)
	}
	if r, _ := diagreport.ReportOf(err); r == nil || r.Diagnosis.Code != diagreport.CodeStoreMissing {
		t.Errorf("the refusal's report: %+v, want %s", r, diagreport.CodeStoreMissing)
	}
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := errors.Join(db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema`).Scan(&tables), db.Close()); err != nil || tables != 0 {
		t.Errorf("the refused start made %d tables, %v", tables, err)
	}
	check("an emptied file", true)
	// An erased database is one that exists.
	if _, err := start(false, func(ctx context.Context, c *controller.Controller) error { return c.Erase(ctx) }); err != nil {
		t.Fatal(err)
	}
	if _, err := start(true, nothing); err != nil {
		t.Errorf("DBMustExist on an erased database: %v", err)
	}
}
