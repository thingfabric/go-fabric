// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

const resetPending = store.Setting("node.factory_reset_pending")

// pairedFile is the store file of a stopped node with a paired controller, three
// bridged devices and a label.
func pairedFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "paired.db")
	n := liveNode(t, "reset", func(cfg *node.Config) { cfg.Store = node.StorePath{Path: path} })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for _, k := range resetDevices {
		if err := n.Aggregator().Add(ctx, newPlug(t, k)); err != nil {
			t.Fatal(err)
		}
	}
	ctl := newCCFabric(t, 0xFAB0, 0x10, "controller")
	if _, err := ctl.commission(ctx, udpAddrOf(t, n), 0x20, "reset", otaLivePasscode, 0); err != nil {
		t.Fatal(err)
	}
	if err := n.Root().BasicInformation.SetNodeLabel(ctx, "my house"); err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	return path
}

var resetDevices = []string{"door", "light", "heater"}

// nodeState is what a reset takes from a node, as its store holds it.
type nodeState struct {
	fabrics   int
	label     string
	unique    string
	endpoints string
}

func stateOf(t *testing.T, path string) nodeState {
	t.Helper()
	ctx := t.Context()
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	st := store.New(db)
	fabrics, err := st.ListFabrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := nodeState{fabrics: len(fabrics)}
	s.label, _, _ = st.GetSetting(ctx, store.Setting("basic_information.node_label"))
	s.unique, _, _ = st.GetSetting(ctx, store.SettingUniqueID)
	if _, ok, err := st.GetSetting(ctx, resetPending); err != nil || ok {
		t.Errorf("the mark of the reset: %v %v, want none once a node started", ok, err)
	}
	rows, err := db.QueryContext(ctx, "SELECT source_key, endpoint_id FROM matter_endpoints ORDER BY endpoint_id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key string
		var id int
		if err := rows.Scan(&key, &id); err != nil {
			t.Fatal(err)
		}
		s.endpoints += fmt.Sprintf("%s=%d ", key, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return s
}

// dieAfter has path's file take the next writes row writes and none after them, as
// if the process ended there, until the returned revive.
func dieAfter(t *testing.T, path string, writes int) (revive func()) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	exec := func(stmts string) {
		db, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.ExecContext(ctx, stmts); err != nil {
			t.Fatal(err)
		}
	}
	var on, off strings.Builder
	fmt.Fprintf(&on, "CREATE TABLE writes_left (n INTEGER NOT NULL); INSERT INTO writes_left VALUES (%d);", writes)
	for _, table := range tablesOf(t, path) {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			fmt.Fprintf(&on, "CREATE TRIGGER die_%[1]s_%[2]s BEFORE %[2]s ON %[1]s BEGIN "+
				"SELECT RAISE(ABORT, 'the process ended') WHERE (SELECT n FROM writes_left) <= 0; UPDATE writes_left SET n = n - 1; END;", table, op)
			fmt.Fprintf(&off, "DROP TRIGGER die_%s_%s;", table, op)
		}
	}
	off.WriteString("DROP TABLE writes_left;")
	exec(on.String())
	return func() { exec(off.String()) }
}

func tablesOf(t *testing.T, path string) []string {
	t.Helper()
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	return userTables(t, db)
}

func userTables(t *testing.T, db *sql.DB) (tables []string) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
}

// TestAFactoryResetCutShortIsFinished: wherever the process ends within a reset, of
// a running node as of a stopped one, the next start serves the node as it was,
// when the reset had written nothing, or a new one. Never a node that is not paired
// and keeps the former's locks and labels, nor a paired one whose devices changed
// their numbers.
func TestAFactoryResetCutShortIsFinished(t *testing.T) {
	t.Parallel()
	paired := pairedFile(t)
	image, err := os.ReadFile(paired) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	before := stateOf(t, paired)
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "running", true: "stopped"}[stopped], func(t *testing.T) {
			t.Parallel()
			for writes := 0; ; writes++ {
				if writes > 2000 {
					t.Fatal("the reset never ends")
				}
				if resetCutShort(t, image, before, writes, stopped) {
					return
				}
			}
		})
	}
}

// resetCutShort resets a node on image whose process ends after writes row writes,
// checks the node the next start makes, and reports whether the reset was through.
func resetCutShort(t *testing.T, image []byte, before nodeState, writes int, stopped bool) (through bool) {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "node.db")
	if err := os.WriteFile(path, image, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: path}
	n := newNode(t, cfg)
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if stopped {
		if err := n.Stop(ctx); err != nil {
			t.Fatal(err)
		}
	}
	revive := dieAfter(t, path, writes)
	through = n.FactoryReset(ctx) == nil
	_ = n.Stop(ctx)
	revive()

	m := newNode(t, cfg)
	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, path)
	switch {
	case after == before && !through:
	case after.fabrics == 0 && after.label == "" && after.endpoints == "" && after.unique != "" && after.unique != before.unique:
	default:
		t.Errorf("after %d row writes the node is neither the former (%+v) nor a new one: %+v", writes, before, after)
	}
	return through
}

// keptKeys is a host's keystore, by the fabrics it holds a key for.
type keptKeys struct {
	contract.OperationalKeystore
	held map[datatype.FabricIndex]bool
}

func (*keptKeys) RevertPending(context.Context)   {}
func (*keptKeys) HasPending(context.Context) bool { return false }

func (k *keptKeys) Has(_ context.Context, idx datatype.FabricIndex) bool { return k.held[idx] }

func (k *keptKeys) Remove(_ context.Context, idx datatype.FabricIndex) error {
	if !k.held[idx] {
		return contract.ErrKeystoreFabric
	}
	delete(k.held, idx)
	return nil
}

// TestFactoryResetOfAStoppedNodeTakesTheHostsKeys: the keys a host's keystore holds
// go with the fabrics, also when the node was stopped before its reset.
func TestFactoryResetOfAStoppedNodeTakesTheHostsKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: pairedFile(t)}
	keys := &keptKeys{held: map[datatype.FabricIndex]bool{1: true}}
	cfg.OperationalKeystore = keys
	n := newNode(t, cfg)
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.FactoryReset(ctx); err != nil {
		t.Fatal(err)
	}
	if left := slices.Collect(maps.Keys(keys.held)); len(left) != 0 {
		t.Errorf("the keystore still holds the keys of fabrics %v", left)
	}
}
