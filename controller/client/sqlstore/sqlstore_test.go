// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// openEmptyDB opens a fresh database without the schema, with the module's
// opener: foreign keys and the busy timeout on every pooled connection
// (store/testhelper_test.go), in WAL mode.
func openEmptyDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "client.db"), "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openEmptyDB(t)
	if err := sqlstore.Apply(context.Background(), db, nil); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestStoreRoundTrip: values and versions survive, a nil value deletes its
// key, a nil version clears the stored one, Load sorts and copies — the
// contract client.MemoryStore keeps.
func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()
	st := sqlstore.New(openTestDB(t))
	mem := &client.MemoryStore{}
	ops := []func(s client.Store) error{
		func(s client.Store) error {
			return s.Save(context.Background(), "n", 2, 6, map[datatype.AttributeID][]byte{0: {1}, 1: {2}}, new(datatype.DataVersion(7)))
		},
		func(s client.Store) error {
			return s.Save(context.Background(), "n", 0, 0x1D, map[datatype.AttributeID][]byte{3: {3}}, nil)
		},
		func(s client.Store) error {
			return s.Save(context.Background(), "n", 0, 0xFFFF_FFFF, map[datatype.AttributeID][]byte{0: {9}}, nil)
		},
		func(s client.Store) error {
			return s.Save(context.Background(), "n", 2, 6, map[datatype.AttributeID][]byte{0: nil, 5: {5}}, new(datatype.DataVersion(0xFFFF_FFFF)))
		},
		func(s client.Store) error {
			return s.Save(context.Background(), "n", 1, 8, map[datatype.AttributeID][]byte{0: nil}, new(datatype.DataVersion(1)))
		},
		func(s client.Store) error { return s.Save(context.Background(), "n", 1, 8, nil, nil) },
		func(s client.Store) error {
			return s.Save(context.Background(), "m", 3, 3, map[datatype.AttributeID][]byte{0: {1}}, nil)
		},
	}
	for i, op := range ops {
		if err := op(st); err != nil {
			t.Fatalf("op %d: %v", i, err)
		}
		_ = op(mem)
	}
	for _, id := range []string{"n", "m", "unknown"} {
		got, err := st.Load(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := mem.Load(context.Background(), id)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: sqlstore %+v\nmemory %+v", id, got, want)
		}
	}
	got, _ := st.Load(context.Background(), "n")
	got[0].Clusters[0].Values[3][0] = 0xEE
	if again, _ := st.Load(context.Background(), "n"); again[0].Clusters[0].Values[3][0] == 0xEE {
		t.Fatal("Load does not copy")
	}
	if ids, err := st.NodeIDs(context.Background()); err != nil || !slices.Equal(ids, []string{"m", "n"}) {
		t.Fatalf("NodeIDs %v %v", ids, err)
	}
}

// TestStoreErase: the three erase levels, and NodeIDs after them.
func TestStoreErase(t *testing.T) {
	t.Parallel()
	st := sqlstore.New(openTestDB(t))
	for _, ep := range []uint16{0, 1} {
		for _, c := range []uint32{6, 8} {
			if err := st.Save(context.Background(), "n", datatype.EndpointNumber(ep), datatype.ClusterID(c), map[datatype.AttributeID][]byte{0: {1}}, new(datatype.DataVersion(1))); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = st.Save(context.Background(), "o", 0, 6, map[datatype.AttributeID][]byte{0: {1}}, nil)
	if err := st.EraseCluster(context.Background(), "n", 1, 6); err != nil {
		t.Fatal(err)
	}
	if err := st.EraseEndpoint(context.Background(), "n", 0); err != nil {
		t.Fatal(err)
	}
	eps, _ := st.Load(context.Background(), "n")
	if len(eps) != 1 || eps[0].Number != 1 || len(eps[0].Clusters) != 1 || eps[0].Clusters[0].ID != 8 {
		t.Fatalf("after the erases %+v", eps)
	}
	if err := st.EraseNode(context.Background(), "n"); err != nil {
		t.Fatal(err)
	}
	if eps, _ := st.Load(context.Background(), "n"); len(eps) != 0 {
		t.Fatal("EraseNode left endpoints")
	}
	if ids, _ := st.NodeIDs(context.Background()); !slices.Equal(ids, []string{"o"}) {
		t.Fatalf("NodeIDs %v", ids)
	}
	_ = st.EraseNode(context.Background(), "o")
	if ids, _ := st.NodeIDs(context.Background()); len(ids) != 0 {
		t.Fatalf("NodeIDs of an empty store %v", ids)
	}
}

// TestStoreConcurrent saves, loads and erases from many goroutines (run it
// under -race).
func TestStoreConcurrent(t *testing.T) {
	t.Parallel()
	st := sqlstore.New(openTestDB(t))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprint("n", i%2)
			for j := range 20 {
				if err := st.Save(context.Background(), id, datatype.EndpointNumber(j%3), 6, map[datatype.AttributeID][]byte{datatype.AttributeID(j): {byte(j)}}, nil); err != nil { //nolint:gosec // a test index
					t.Error(err)
					return
				}
				if _, err := st.Load(context.Background(), id); err != nil {
					t.Error(err)
					return
				}
				if j%10 == 0 {
					_ = st.EraseEndpoint(context.Background(), id, 1)
				}
			}
		}()
	}
	wg.Wait()
	if ids, _ := st.NodeIDs(context.Background()); !slices.Equal(ids, []string{"n0", "n1"}) {
		t.Fatalf("NodeIDs %v", ids)
	}
}

// TestStoreErrors: a database without the schema fails every call.
func TestStoreErrors(t *testing.T) {
	t.Parallel()
	st := sqlstore.New(openEmptyDB(t))
	if _, err := st.Load(context.Background(), "n"); err == nil {
		t.Error("Load")
	}
	if err := st.Save(context.Background(), "n", 0, 6, map[datatype.AttributeID][]byte{0: {1}}, nil); err == nil {
		t.Error("Save")
	}
	if err := st.Save(context.Background(), "n", 0, 6, nil, nil); err == nil {
		t.Error("Save of a version")
	}
	if err := st.EraseNode(context.Background(), "n"); err == nil {
		t.Error("EraseNode")
	}
	if _, err := st.NodeIDs(context.Background()); err == nil {
		t.Error("NodeIDs")
	}
	closed := openTestDB(t)
	_ = closed.Close()
	cs := sqlstore.New(closed)
	if err := cs.Save(context.Background(), "n", 0, 6, nil, nil); err == nil {
		t.Error("Save on a closed database")
	}
	if err := cs.EraseCluster(context.Background(), "n", 0, 6); err == nil {
		t.Error("EraseCluster on a closed database")
	}
	if _, err := sqlstore.SchemaFingerprint(context.Background(), closed); err == nil {
		t.Error("SchemaFingerprint on a closed database")
	}
	if err := sqlstore.Apply(context.Background(), closed, nil); err == nil {
		t.Error("Apply on a closed database")
	}
}

// TestMigrationsMatchApply mirrors store's guard: the list applied to an
// empty database and Apply on another leave the same schema; Apply after
// the list changes nothing; each Down reverts its Up.
func TestMigrationsMatchApply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	byList := openEmptyDB(t)
	for _, m := range sqlstore.Migrations() {
		if _, err := byList.ExecContext(ctx, m.Up); err != nil {
			t.Fatalf("%s up: %v", m.Version, err)
		}
	}
	byApply := openTestDB(t)
	a, err := sqlstore.SchemaFingerprint(ctx, byList)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := sqlstore.SchemaFingerprint(ctx, byApply)
	if a != b {
		t.Fatalf("SchemaFingerprint: migrations %s, Apply %s", a, b)
	}
	if err := sqlstore.Apply(ctx, byList, nil); err != nil {
		t.Fatal(err)
	}
	if after, _ := sqlstore.SchemaFingerprint(ctx, byList); after != a {
		t.Fatal("Apply after the list moved the fingerprint")
	}
	empty, _ := sqlstore.SchemaFingerprint(ctx, openEmptyDB(t))
	if empty == a {
		t.Fatal("the fingerprint ignores the tables")
	}
	ms := sqlstore.Migrations()
	for i := len(ms) - 1; i >= 0; i-- {
		if _, err := byList.ExecContext(ctx, ms[i].Down); err != nil {
			t.Fatalf("%s down: %v", ms[i].Version, err)
		}
	}
	if down, _ := sqlstore.SchemaFingerprint(ctx, byList); down != empty {
		t.Fatal("the Downs left tables")
	}
	// Another table and rows do not move it.
	if _, err := byApply.ExecContext(ctx, `CREATE TABLE host_table(x)`); err != nil {
		t.Fatal(err)
	}
	_ = sqlstore.New(byApply).Save(context.Background(), "n", 0, 6, map[datatype.AttributeID][]byte{0: {1}}, nil)
	if c, _ := sqlstore.SchemaFingerprint(ctx, byApply); c != a {
		t.Fatal("a host table or a row moved the fingerprint")
	}
}

// TestMigrationsPin is the pin a host keeps: four steps, v1, v2 (the
// seal mark), v3 (the seal canary's column) and v4 (the nodes' own
// entries); the schema names only matter_client_* tables.
func TestMigrationsPin(t *testing.T) {
	t.Parallel()
	ms := sqlstore.Migrations()
	versions := make([]string, 0, len(ms))
	for _, m := range ms {
		versions = append(versions, m.Version)
	}
	if !slices.Equal(versions, []string{"v1", "v2", "v3", "v4"}) {
		t.Fatalf("migrations %v", versions)
	}
	for _, line := range strings.Split(sqlstore.Schema(), "\n") {
		if strings.HasPrefix(line, "CREATE TABLE") && !strings.Contains(line, " matter_client_") {
			t.Fatalf("a table outside matter_client_*: %s", line)
		}
	}
}
