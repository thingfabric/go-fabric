// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/store"
)

// The controller's startup report (diagreport_startup.go): one per New,
// kept, and carried by a failed New's error.

func TestControllerStartupReport(t *testing.T) {
	t.Parallel()
	db := openSealerDB(t, filepath.Join(t.TempDir(), "controller.db"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c, err := New(ctx, sealerConfig(db, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	kept := c.DiagnosticReports(diagreport.KindStartup)
	if len(kept) != 1 || kept[0].Outcome != diagreport.OutcomeSucceeded {
		t.Fatalf("kept %+v", kept)
	}
	r, ok := c.DiagnosticReport(kept[0].ID)
	if !ok || r.Role != diagreport.RoleController {
		t.Fatalf("report %+v", r)
	}
	self, err := c.DiagnoseStartup(ctx)
	if err != nil || self.Startup.Trigger != diagreport.TriggerSelfTest || self.Startup.Listen == nil || self.Startup.Listen.Bound == "" {
		t.Fatalf("DiagnoseStartup: %v %+v", err, self)
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DiagnoseStartup(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}

func TestControllerStartupReportFailures(t *testing.T) {
	t.Parallel()
	t.Run("port in use", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		taken, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = taken.Close() }()
		cfg := sealerConfig(openSealerDB(t, filepath.Join(t.TempDir(), "controller.db")), nil)
		cfg.Listen = taken.LocalAddr().String()
		_, err = New(ctx, cfg)
		r, ok := diagreport.ReportOf(err)
		if !ok || r.Diagnosis.Code != diagreport.CodePortInUse || r.Startup.Listen == nil || r.Startup.Listen.Configured != cfg.Listen {
			t.Fatalf("New: %v; report %+v", err, r)
		}
	})
	t.Run("schema newer", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		db := openSealerDB(t, filepath.Join(t.TempDir(), "controller.db"))
		if err := store.Apply(ctx, db, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE matter_metadata SET value = ? WHERE key = 'store.schema_version'`, strconv.Itoa(store.SchemaVersion+1)); err != nil {
			t.Fatal(err)
		}
		_, err := New(ctx, sealerConfig(db, nil))
		r, ok := diagreport.ReportOf(err)
		if !errors.Is(err, store.ErrSchemaNewer) || !ok || r.Diagnosis.Code != diagreport.CodeStoreSchemaNewer {
			t.Fatalf("New: %v; report %+v", err, r)
		}
	})
}
