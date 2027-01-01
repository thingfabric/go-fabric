// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// TestANodeStartsOnAStoreThatRefusesEveryWrite: a full or read-only disk does not
// keep a node down. It starts and serves, says what it could not write, and once
// its store takes writes again it writes that, and a label is stored, without a
// restart.
func TestANodeStartsOnAStoreThatRefusesEveryWrite(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{false, true} {
		name := "stored node"
		if first {
			name = "first start"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "node.db"))
			if err != nil {
				t.Fatal(err)
			}
			clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			cfg := minimalConfig(nil)
			cfg.Clock = clk
			cfg.Store = node.StoreDB{DB: db}
			n, err := node.New(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := n.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err := n.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			st := store.New(db)
			if first {
				if err := st.DeleteSettings(ctx, store.SettingUniqueID, store.Setting("gendiag.reboot_count")); err != nil {
					t.Fatal(err)
				}
			}
			accept := refuseWrites(t, db)
			if n, err = node.New(ctx, cfg); err != nil {
				t.Fatalf("New on a store that refuses every write: %v", err)
			}
			t.Cleanup(func() { _ = n.Stop(context.WithoutCancel(ctx)) })
			if err := n.Start(ctx); err != nil {
				t.Fatalf("Start on a store that refuses every write: %v", err)
			}
			if n.LocalAddr() == "" {
				t.Error("the node serves nothing")
			}
			basic := n.Root().BasicInformation
			if err := basic.SetNodeLabel(ctx, "refused"); err == nil {
				t.Error("a label the store refused was confirmed")
			}

			accept()
			want := map[store.SettingKey]string{store.Setting("gendiag.reboot_count"): "1"}
			if first {
				want = map[store.SettingKey]string{store.Setting("gendiag.reboot_count"): "0", store.SettingUniqueID: uniqueIDOf(t, basic)}
			}
			if !advanceUntil(clk, 10*time.Minute, func() bool {
				for key, v := range want {
					if got, _, err := st.GetSetting(ctx, key); err != nil || got != v {
						return false
					}
				}
				return true
			}) {
				t.Errorf("not every refused write was made up for, want %v", want)
			}
			// The start's own events have numbers a controller may have seen.
			startUps := n.Bridge().EventLog().Query(0, 0x28, 0, 0)
			if len(startUps) == 0 {
				t.Fatal("no StartUp event")
			}
			if !advanceUntil(clk, 10*time.Minute, func() bool {
				ceiling, _, err := st.GetMetadataCounter(ctx, store.MetadataKeyEventNumber)
				return err == nil && ceiling > uint64(startUps[len(startUps)-1].Number)
			}) {
				t.Error("the numbers of the events so far are not covered by the stored ceiling")
			}
			if err := basic.SetNodeLabel(ctx, "kept"); err != nil {
				t.Errorf("a label once the store takes writes again: %v", err)
			}
		})
	}
}

// refuseWrites has every table of db refuse every write, over each connection, until
// accept.
func refuseWrites(t *testing.T, db *sql.DB) (accept func()) {
	t.Helper()
	ctx := t.Context()
	var on, off strings.Builder
	for _, table := range userTables(t, db) {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			fmt.Fprintf(&on, "CREATE TRIGGER refuse_%[1]s_%[2]s BEFORE %[2]s ON %[1]s BEGIN SELECT RAISE(ABORT, 'the disk is full'); END;", table, op)
			fmt.Fprintf(&off, "DROP TRIGGER refuse_%s_%s;", table, op)
		}
	}
	if _, err := db.ExecContext(ctx, on.String()); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := db.ExecContext(ctx, off.String()); err != nil {
			t.Fatal(err)
		}
	}
}

func uniqueIDOf(t *testing.T, b *mattercore.BasicInformation) string {
	t.Helper()
	v, _ := b.MatterRead(t.Context(), 0x12)
	id, ok := v.(string)
	if !ok || id == "" {
		t.Fatalf("UniqueID %v", v)
	}
	return id
}
