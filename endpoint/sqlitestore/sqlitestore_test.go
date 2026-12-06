// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package sqlitestore_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/store"
)

// The store must satisfy the port it exists to implement; a signature drift
// on either side is a compile error rather than a test failure.
var _ endpoint.Store = (*sqlitestore.Store)(nil)

// openAt opens (creating on first use) a database at path with the schema
// applied, and closes it when the test ends. Two calls with the same path
// are what a restart looks like from this package's side. The module's
// opener puts the pragmas on the DSN — foreign keys, the busy timeout and
// here WAL — because SQLite resets connection-scoped pragmas per
// connection, and a pool opens more than one.
func openAt(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlitestore.Apply(t.Context(), db); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	return db
}

// newStore returns a store over a fresh database in t's temp directory.
func newStore(t *testing.T) *sqlitestore.Store {
	t.Helper()
	return sqlitestore.New(openAt(t, filepath.Join(t.TempDir(), "endpoints.db")))
}

// assign is the "new source arrives" call the assembler makes.
func assign(t *testing.T, s *sqlitestore.Store, key, scope string, deviceType datatype.DeviceTypeID) datatype.EndpointNumber {
	t.Helper()
	id, err := s.UpsertEndpointAssigning(t.Context(), endpoint.Record{
		Key: endpoint.StringKey(key), Scope: scope, DeviceType: deviceType,
	})
	if err != nil {
		t.Fatalf("assign %s: %v", key, err)
	}
	return id
}

// TestApplyIsIdempotent covers the boot path: a host applies the schema on
// every start, so the second application must be a no-op rather than a
// "table already exists" failure that only shows up on the second run.
func TestApplyIsIdempotent(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "endpoints.db")
	db := openAt(t, path)
	s := sqlitestore.New(db)
	first := assign(t, s, "src:1", "scope", 0x0100)

	if err := sqlitestore.Apply(t.Context(), db); err != nil {
		t.Fatalf("second Apply: %v", err)
	}
	rec, err := s.GetEndpoint(t.Context(), endpoint.StringKey("src:1"))
	if err != nil {
		t.Fatalf("GetEndpoint after re-Apply: %v", err)
	}
	if rec.EndpointID != first {
		t.Errorf("re-applying the schema moved src:1 from endpoint %d to %d", first, rec.EndpointID)
	}
}

// TestSchemaIsTheEmbeddedText guards the reason the DDL moved into the
// module: Schema must hand back real DDL, so a host feeding it to its own
// migration tool gets the tables rather than an empty string.
func TestSchemaIsTheEmbeddedText(t *testing.T) {
	t.Parallel()
	if !strings.Contains(sqlitestore.Schema(), "CREATE TABLE IF NOT EXISTS matter_endpoints") {
		t.Errorf("Schema() does not create matter_endpoints:\n%s", sqlitestore.Schema())
	}
}

// TestGetEndpointMissReturnsErrNotFound pins the sentinel the assembler
// branches on. Any other error makes the whole assembly fail instead of
// allocating a number for a new source.
func TestGetEndpointMissReturnsErrNotFound(t *testing.T) {
	t.Parallel()
	_, err := newStore(t).GetEndpoint(t.Context(), endpoint.StringKey("absent"))
	if !errors.Is(err, endpoint.ErrNotFound) {
		t.Errorf("GetEndpoint(absent) = %v, want endpoint.ErrNotFound", err)
	}
}

// TestEndpointIDsSurviveAReopen is the whole point of the package: the
// numbers a controller has cached must still be there after a restart.
func TestEndpointIDsSurviveAReopen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "endpoints.db")

	first := sqlitestore.New(openAt(t, path))
	lightID := assign(t, first, "demo:light:1", "demo", 0x0100)
	thermoID := assign(t, first, "demo:thermometer:1", "demo", 0x0302)

	// A second handle on the same file stands in for the restart: nothing
	// of the first store's in-process state carries over.
	second := sqlitestore.New(openAt(t, path))
	for _, want := range []struct {
		key string
		id  uint16
	}{{"demo:light:1", uint16(lightID)}, {"demo:thermometer:1", uint16(thermoID)}} {
		rec, err := second.GetEndpoint(t.Context(), endpoint.StringKey(want.key))
		if err != nil {
			t.Fatalf("GetEndpoint(%s) after reopen: %v", want.key, err)
		}
		if rec.EndpointID != datatype.EndpointNumber(want.id) {
			t.Errorf("%s came back as endpoint %d, was %d before the restart", want.key, rec.EndpointID, want.id)
		}
	}
	// And a source that arrives after the restart must not land on a
	// number the counter already handed out.
	if got := assign(t, second, "demo:light:2", "demo", 0x0100); got == lightID || got == thermoID {
		t.Errorf("post-restart allocation returned %d, which is already in use", got)
	}
}

// TestRemovedNumberIsNeverReissued is the invariant the port documents. A
// reissued number makes a new accessory arrive under a removed one's
// identity on every controller that cached the list.
func TestRemovedNumberIsNeverReissued(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	gone := assign(t, s, "src:gone", "scope", 0x0100)

	if err := s.RemoveEndpoint(t.Context(), endpoint.StringKey("src:gone")); err != nil {
		t.Fatalf("RemoveEndpoint: %v", err)
	}
	if got := assign(t, s, "src:new", "scope", 0x0100); got == gone {
		t.Errorf("the number %d freed by src:gone was reissued to src:new", got)
	}
}

// TestRemoveEndpointIsIdempotent: the assembler's garbage collection does
// not coordinate with concurrent removals, so a missing row is a success.
func TestRemoveEndpointIsIdempotent(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if err := s.RemoveEndpoint(t.Context(), endpoint.StringKey("never-existed")); err != nil {
		t.Errorf("removing an absent row returned %v, want nil", err)
	}
}

// TestListEndpointsFiltersByScopeAndOrders covers the read the garbage
// collector makes: one scope at a time, so a partition that has not loaded
// cannot delete another's rows.
func TestListEndpointsFiltersByScopeAndOrders(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	assign(t, s, "a:1", "alpha", 0x0100)
	assign(t, s, "b:1", "beta", 0x0100)
	assign(t, s, "a:2", "alpha", 0x0302)

	alpha, err := s.ListEndpoints(t.Context(), "alpha")
	if err != nil {
		t.Fatalf("ListEndpoints(alpha): %v", err)
	}
	if len(alpha) != 2 {
		t.Fatalf("ListEndpoints(alpha) returned %d rows, want 2: %+v", len(alpha), alpha)
	}
	if alpha[0].EndpointID > alpha[1].EndpointID {
		t.Errorf("rows are not ascending by endpoint id: %d then %d", alpha[0].EndpointID, alpha[1].EndpointID)
	}
	for _, rec := range alpha {
		if rec.Scope != "alpha" {
			t.Errorf("scope filter leaked a %q row into the alpha listing: %+v", rec.Scope, rec)
		}
	}

	all, err := s.ListEndpoints(t.Context(), "")
	if err != nil {
		t.Fatalf(`ListEndpoints(""): %v`, err)
	}
	if len(all) != 3 {
		t.Errorf(`ListEndpoints("") returned %d rows, want every scope's 3`, len(all))
	}
}

// TestConcurrentAssignmentsAreDistinct exercises the transaction around the
// counter. Two assemblies racing must not be handed one number; without the
// read-bump-insert being atomic they are.
func TestConcurrentAssignmentsAreDistinct(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	const n = 16
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids = make(map[uint16]string, n)
	)
	for i := range n {
		wg.Go(func() {
			key := fmt.Sprintf("src:%d", i)
			id, err := s.UpsertEndpointAssigning(context.Background(), endpoint.Record{
				Key: endpoint.StringKey(key), Scope: "scope", DeviceType: 0x0100,
			})
			if err != nil {
				t.Errorf("assign %s: %v", key, err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if other, clash := ids[uint16(id)]; clash {
				t.Errorf("endpoint %d handed to both %s and %s", id, other, key)
			}
			ids[uint16(id)] = key
		})
	}
	wg.Wait()
	if len(ids) != n {
		t.Errorf("%d concurrent assignments produced %d distinct numbers", n, len(ids))
	}
}

// TestStoredNumberWinsOverACallerSuppliedOne: the assembler re-states
// records it read back, and a stored number is the one a controller
// cached. Honouring the caller's value instead would silently renumber an
// endpoint.
func TestStoredNumberWinsOverACallerSuppliedOne(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	stored := assign(t, s, "src:1", "scope", 0x0100)

	got, err := s.UpsertEndpointAssigning(t.Context(), endpoint.Record{
		Key: endpoint.StringKey("src:1"), Scope: "scope", EndpointID: stored + 40, DeviceType: 0x0100,
	})
	if err != nil {
		t.Fatalf("upsert with a conflicting id: %v", err)
	}
	if got != stored {
		t.Errorf("upsert returned %d for a source already stored as %d", got, stored)
	}
}

// TestExplicitNumberRaisesTheAllocationCounter: a host restoring a number
// it allocated elsewhere must not leave the counter below it, or the next
// allocation collides with the row and the UNIQUE index fails the assembly.
func TestExplicitNumberRaisesTheAllocationCounter(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	const placed uint16 = 40
	if _, err := s.UpsertEndpointAssigning(t.Context(), endpoint.Record{
		Key: endpoint.StringKey("src:placed"), Scope: "scope", EndpointID: datatype.EndpointNumber(placed), DeviceType: 0x0100,
	}); err != nil {
		t.Fatalf("place endpoint %d: %v", placed, err)
	}
	next := assign(t, s, "src:fresh", "scope", 0x0100)
	if next <= datatype.EndpointNumber(placed) {
		t.Errorf("fresh allocation returned %d, at or below the hand-placed %d", next, placed)
	}
}

// hostKey is a composite [endpoint.SourceKey] of the shape the port
// describes: a host whose source identity has parts keeps its own type so
// it can recover them by type assertion rather than by parsing.
type hostKey struct {
	central string
	address string
}

func (k hostKey) String() string { return k.central + ":" + k.address }

// parseHostKey is the decoder such a host supplies. Only its author can
// write it: the module has no way to know where the separator is.
func parseHostKey(rendered string) endpoint.SourceKey {
	central, address, _ := strings.Cut(rendered, ":")
	return hostKey{central: central, address: address}
}

// assembleTwice runs two assemblies over one spec — a boot
// and the next reassembly — and returns the endpoint id each produced.
func assembleTwice(t *testing.T, s endpoint.Store, key endpoint.SourceKey) (boot, reassembly uint16) {
	t.Helper()
	asm, err := endpoint.New(s, endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatalf("endpoint.New: %v", err)
	}
	snap := []endpoint.Snapshot{{
		Scope: "site",
		Endpoints: []endpoint.Spec{{
			StableKey: key, DeviceType: 0x0100, FriendlyName: "lamp", Source: lampSource(t),
		}},
	}}
	var ids [2]uint16
	for i := range ids {
		topo, err := asm.Assemble(t.Context(), snap)
		if err != nil {
			t.Fatalf("Assemble #%d: %v", i+1, err)
		}
		// Endpoints[0] and [1] are the root and the aggregator.
		if len(topo.Endpoints) != 3 {
			t.Fatalf("Assemble #%d produced %d endpoints, want root + aggregator + 1", i+1, len(topo.Endpoints))
		}
		ids[i] = uint16(topo.Endpoints[2].ID)
	}
	return ids[0], ids[1]
}

// lamp is an OnOffLight source: the assembler refuses a Spec with no
// Source, Measurement or PowerSource, which would serve nothing
// (R2-C2-err-0453, decision 528).
type lamp struct{ onoff *onoff.Server }

func (lamp) MatterDeviceType() datatype.DeviceTypeID { return 0x0100 }
func (l lamp) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{l.onoff}
}

func lampSource(t *testing.T) lamp {
	t.Helper()
	srv, err := onoff.New(onoff.Config{Features: onoffdef.FeatureLighting, Bridged: true})
	if err != nil {
		t.Fatalf("onoff.New: %v", err)
	}
	return lamp{onoff: srv}
}

// TestKeyDecoderListsTheHostsKey drives the real assembler: the endpoint
// number is stable across reassemblies, and ListEndpoints returns the
// host's own key type through the decoder.
func TestKeyDecoderListsTheHostsKey(t *testing.T) {
	t.Parallel()
	db := openAt(t, filepath.Join(t.TempDir(), "endpoints.db"))
	s := sqlitestore.New(db, sqlitestore.WithKeyDecoder(parseHostKey))

	key := hostKey{central: "ccu1", address: "ABC:1"}
	first, second := assembleTwice(t, s, key)
	if first != second {
		t.Errorf("endpoint id changed between two assemblies: %d then %d", first, second)
	}
	rows, err := s.ListEndpoints(t.Context(), "site")
	if err != nil {
		t.Fatalf("ListEndpoints: %v", err)
	}
	if len(rows) != 1 || rows[0].Key != endpoint.SourceKey(key) {
		t.Errorf("after two assemblies the store lists %v, want one row with the host's key", rows)
	}
}

// TestWithoutAKeyDecoderTheNumberIsStillStable is the negative control
// for the test above: without a decoder the listed key is a StringKey, not
// the host's — and since v0.13.0, when the assembler stopped collecting
// stored rows absent from its snapshots, that costs no endpoint number.
func TestWithoutAKeyDecoderTheNumberIsStillStable(t *testing.T) {
	t.Parallel()
	db := openAt(t, filepath.Join(t.TempDir(), "endpoints.db"))
	s := sqlitestore.New(db) // no decoder: rows come back as endpoint.StringKey

	key := hostKey{central: "ccu1", address: "ABC:1"}
	first, second := assembleTwice(t, s, key)
	if first != second {
		t.Errorf("endpoint id changed between two assemblies: %d then %d", first, second)
	}
	rows, err := s.ListEndpoints(t.Context(), "site")
	if err != nil {
		t.Fatalf("ListEndpoints: %v", err)
	}
	if len(rows) != 1 || rows[0].Key == endpoint.SourceKey(key) {
		t.Errorf("without a decoder the store lists %v, want one row with a StringKey", rows)
	}
}

// TestEraseEndpointsRestartsTheNumbering is the factory reset's erase:
// every row goes and the next allocation is the first bridged number
// again, as matter.js ServerEndpointStores.ts erase (:63-77) sets
// #nextNumber back; a removal alone still does not reissue.
func TestEraseEndpointsRestartsTheNumbering(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for i := range 5 {
		assign(t, s, fmt.Sprintf("src:%d", i), "scope", 0x0100)
	}
	last := assign(t, s, "src:last", "other", 0x0100)
	if err := s.RemoveEndpoint(t.Context(), endpoint.StringKey("src:last")); err != nil {
		t.Fatalf("RemoveEndpoint: %v", err)
	}
	if got := assign(t, s, "src:after-remove", "scope", 0x0100); got <= last {
		t.Fatalf("a removal reissued %d (the removed number was %d)", got, last)
	}

	if err := s.EraseEndpoints(t.Context()); err != nil {
		t.Fatalf("EraseEndpoints: %v", err)
	}
	if recs, err := s.ListEndpoints(t.Context(), ""); err != nil || len(recs) != 0 {
		t.Fatalf("records after the erase %v (%v), want none", recs, err)
	}
	if got := assign(t, s, "src:0", "scope", 0x0100); got != 2 {
		t.Fatalf("first number after the erase %d, want 2", got)
	}
	if got := assign(t, s, "src:1", "scope", 0x0100); got != 3 {
		t.Fatalf("second number after the erase %d, want 3", got)
	}
	if err := s.RemoveEndpoint(t.Context(), endpoint.StringKey("src:1")); err != nil {
		t.Fatalf("RemoveEndpoint: %v", err)
	}
	if got := assign(t, s, "src:2", "scope", 0x0100); got == 3 {
		t.Fatal("after the erase a removal reissued its number 3")
	}
}

// TestEraseEndpointsRefusals: an erase on a database Apply never ran on
// says so instead of leaving a store that allocates nothing, and a closed
// database's error is returned.
func TestEraseEndpointsRefusals(t *testing.T) {
	t.Parallel()
	db := openAt(t, filepath.Join(t.TempDir(), "endpoints.db"))
	if _, err := db.ExecContext(t.Context(), `DELETE FROM matter_endpoint_allocation`); err != nil {
		t.Fatal(err)
	}
	s := sqlitestore.New(db)
	if err := s.EraseEndpoints(t.Context()); err == nil || !strings.Contains(err.Error(), "allocation row missing") {
		t.Fatalf("erase without the allocation row: %v", err)
	}
	_ = db.Close()
	if err := s.EraseEndpoints(t.Context()); err == nil {
		t.Fatal("erase on a closed database succeeded")
	}
}
