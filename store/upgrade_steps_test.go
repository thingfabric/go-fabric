// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// The boot and operating-hours counters a release before v0.5.0 kept in
// matter_diagnostics go on in the settings the node reads them from. A
// setting that is there wins, a counter at zero makes none, and one beyond
// the attribute's range takes its maximum.
func TestUpgradeMovesTheDiagnosticsCounters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const boots, hours, millis = "gendiag.reboot_count", "gendiag.operational_hours", "gendiag.operational_ms"
	for _, tc := range []struct {
		name         string
		reboots, hrs int64
		have         map[string]string
		want         map[string]string
	}{
		{"both", 7, 100, nil, map[string]string{boots: "7", hours: "100"}},
		{"zero", 0, 0, nil, nil},
		{"out of range", 1 << 40, 1 << 40, nil, map[string]string{boots: "65535", hours: "4294967295"}},
		{"counted since", 7, 100, map[string]string{boots: "2", millis: "5"}, map[string]string{boots: "2", millis: "5"}},
		{"hours counted since", 7, 100, map[string]string{hours: "3"}, map[string]string{boots: "7", hours: "3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := openEmptyDB(t)
			applyUp(t, db, "v2")
			if _, err := db.Exec(`UPDATE matter_diagnostics SET reboot_count = ?, base_operational_hours = ?`, tc.reboots, tc.hrs); err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.have {
				if _, err := db.Exec(`INSERT INTO matter_settings (key, value) VALUES (?, ?)`, k, v); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := store.Apply(ctx, db, nil); err != nil {
					t.Fatal(err)
				}
				for _, k := range []string{boots, hours, millis} {
					var got string
					if err := db.QueryRow(`SELECT value FROM matter_settings WHERE key = ?`, k).Scan(&got); err != nil && !errors.Is(err, sql.ErrNoRows) {
						t.Fatal(err)
					}
					if got != tc.want[k] {
						t.Errorf("%s = %q, want %q", k, got, tc.want[k])
					}
				}
			}
		})
	}
}

// Upgrade adds columns, not tables. On a database whose migrations stopped
// early it names the tables that are missing and writes nothing, above all
// not the stamp of a schema the database does not have.
func TestUpgradeRefusesMissingTables(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openEmptyDB(t)
	applyUp(t, db, "v8")
	before := fingerprint(t, db)
	err := store.Upgrade(ctx, db, nil)
	if !errors.Is(err, store.ErrSchemaIncomplete) || !strings.Contains(err.Error(), "matter_owed_fabric_events") {
		t.Errorf("Upgrade = %v, want ErrSchemaIncomplete naming matter_owed_fabric_events", err)
	}
	if fingerprint(t, db) != before {
		t.Error("the refused Upgrade changed the schema")
	}
	if found, err := store.Inspect(ctx, db); err != nil || found.Initialized {
		t.Errorf("the refused Upgrade stamped the database: %+v, %v", found, err)
	}
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Errorf("Apply on it: %v", err)
	}
}
