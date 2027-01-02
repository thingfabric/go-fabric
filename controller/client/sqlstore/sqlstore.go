// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package sqlstore is a durable [client.Store] on SQLite (ADR 0020, stage
// 4): the images, settings and commissioning records of a controller's
// client nodes: the images in the tables matter_client_values and
// matter_client_versions, the nodes' own entries in matter_client_entries.
// It is the place of matter.js's storage contexts under
// nodes/<id>/endpoints/<ep>/<cluster>/<attr> with the version under
// "__version__" (packages/node/src/storage/client/ at 2fc8945be).
//
// The schema ships the way store/ ships the device's: [Schema] is the DDL
// as one idempotent script, [Apply] runs it, [Migrations] are the same
// schema as versioned steps for a host's own migration tool, and
// [SchemaFingerprint] tells a host that its tables match this release's.
// The list is this package's own, so a device-side host's pin on
// len(store.Migrations()) does not move for a controller table.
//
// The package takes an open *sql.DB and never opens one; it is written
// against modernc.org/sqlite, which the module already depends on.
package sqlstore

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// Store is a [client.Store] over a database the schema was applied to. It
// is safe for concurrent use: database/sql is, and SQLite serializes the
// writers.
type Store struct {
	db *sql.DB
	// sealer seals the secret values ([NewSealed]); nil keeps them clear.
	sealer store.Sealer
}

var _ client.Store = (*Store)(nil)

// New returns the store over db, which [Apply] (or the host's migration
// of [Migrations]) prepared. It keeps every value as it is; a sealed
// value it reads is [store.ErrNoSealer], and it refuses to overwrite one
// with a clear value or to delete one short of EraseNode, and to write a secret value at all into a registry
// that carries the seal canary ([NewSealed]): [store.ErrNoSealer], with
// nothing of the Save written.
func New(db *sql.DB) *Store { return &Store{db: db} }

// sealAAD is the aad of one sealed value of matter_client_values,
// binding it to its table, column and row, so a value moved to another row
// does not open; each part is length-prefixed, as store's sealAAD builds
// its own. Since migration v4 no value of the image is sealed: a row it
// marks is a secret of a node's own entry a release before v4 sealed
// there, which [NewSealed] opens under it and moves ([moveSealedV3Values]).
func sealAAD(nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) []byte {
	b := []byte(sealAADPrefix)
	add := func(p []byte) { b = appendAADPart(b, p) }
	add([]byte("matter_client_values"))
	add([]byte("value"))
	add([]byte(nodeID))
	add(binary.BigEndian.AppendUint16(nil, uint16(ep)))
	add(binary.BigEndian.AppendUint32(nil, uint32(cluster)))
	add(binary.BigEndian.AppendUint32(nil, uint32(attribute)))
	return b
}

// NewSealed returns the store over db with its secret entries sealed
// under s — every entry whose key is a [store.SecretSetting]
// ([Store.SaveEntries]): the kept onboarding codes and the ICD Check-In
// keys; every other value stays clear. db must carry migration v4
// ([Apply]). It
// does what [store.NewSealed] does for the device's store
// (store/seal.go, NewSealed and sealClearRows), on the registry's own
// tables.
//
// The seal canary. The first NewSealed marks the registry with one: a
// reserved matter_client_metadata row holds a known value sealed under s.
// Every later NewSealed opens the canary first, so a sealer under another
// key fails with [store.ErrUnseal] before anything is written — whether or
// not the registry holds a sealed value yet — and a registry that carries
// the canary has a secret value in clear refused with ErrUnseal instead of
// adopted. A store without a sealer ([New]) refuses to write a secret
// value into a registry that carries it ([store.ErrNoSealer]). The canary
// is not tamper protection: whoever can write the file can delete the row,
// and the registry then counts as never sealed. [Reseal] moves it to a new
// sealer; the controller's factory reset drops it once the registry is
// empty.
//
// Every NewSealed moves a value a release before v4 sealed in the image's
// table into its entry, under the entry's aad ([moveSealedV3Values]); a
// registry the canary marks has its canary opened first. The first
// NewSealed (no canary yet) checks the key on one sealed value the
// registry already holds, if any, then seals every field of the entries
// that were secret at v3 ([legacySecretEntries]) it finds in clear — a
// registry a store without a sealer wrote — and writes
// the canary, in one transaction that also records that a scrub of the
// file is owed — also when no value was in clear, because the free pages may
// hold those of a node forgotten before; a failure leaves the registry as it
// was. While a scrub is owed NewSealed rewrites the file and empties the
// -wal ([store.Scrub]), so the clear values do not stay behind in free
// pages, and then deletes the record. A scrub that does not finish (a full
// disk, a reader holding the -wal) does not fail NewSealed: the values are
// sealed, the store is returned, the scrub stays owed ([Store.ScrubOwed])
// and every later NewSealed tries it again.
//
// While the store is open it writes no secret entry in clear, and a field
// of a secret entry it reads without the seal mark is refused with
// [store.ErrUnseal].
func NewSealed(ctx context.Context, db *sql.DB, s store.Sealer) (*Store, error) {
	if s == nil {
		return nil, errors.New("sqlstore: NewSealed: nil Sealer")
	}
	st := &Store{db: db, sealer: s}
	if err := checkSchema(ctx, db, "NewSealed"); err != nil {
		return nil, err
	}
	_, marked, err := readCanary(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: NewSealed: %w", err)
	}
	if !marked {
		// The transaction reads the canary again: a NewSealed under another
		// key may have marked the registry since.
		if marked, _, err = st.sealUnmarked(ctx); err != nil {
			return nil, err
		}
	}
	if marked {
		if err := st.openMarked(ctx); err != nil {
			return nil, err
		}
	}
	if owed, err := st.ScrubOwed(ctx); err != nil {
		return nil, fmt.Errorf("sqlstore: NewSealed: %w", err)
	} else if !owed {
		return st, nil
	}
	if err := store.Scrub(ctx, db); err != nil {
		// Owed, and visible through ScrubOwed: the values are sealed, and a
		// full disk or a reader must not keep the controller down
		// (as store's sealClearRows).
		return st, nil //nolint:nilerr // the owed scrub is a state, not a failure
	}
	// A mark that will not go keeps ScrubOwed true and the next NewSealed
	// scrubs again: the state of an unfinished scrub.
	_, _ = db.ExecContext(ctx, `DELETE FROM matter_client_metadata WHERE key = ?`, metadataKeySealScrubOwed)
	return st, nil
}

// metadataKeySealScrubOwed marks a sealing whose [store.Scrub] has not
// finished: set in the sealing's (or [Reseal]'s) transaction, deleted once
// the scrub ran (store's metadataKeySealScrubOwed, in the registry's own
// table; [Store.ScrubOwed]).
const metadataKeySealScrubOwed = "sqlstore.seal_scrub_owed"

// openMarked is NewSealed's open of a registry that carries the canary:
// the canary opened under the sealer (the key check), the values v3
// sealed moved into their entries, and a clear secret field refused.
func (s *Store) openMarked(ctx context.Context) error {
	data, _, err := readCanary(ctx, s.db)
	if err != nil {
		return fmt.Errorf("sqlstore: NewSealed: %w", err)
	}
	if err := openCanary(s.sealer, data); err != nil {
		return fmt.Errorf("sqlstore: NewSealed: the sealer does not open the registry's seal canary: %w", err)
	}
	if err := s.moveSealedV3(ctx); err != nil {
		return err
	}
	if v, err := clearSecretValue(ctx, s.db); err != nil {
		return fmt.Errorf("sqlstore: NewSealed: %w", err)
	} else if v != "" {
		return fmt.Errorf("sqlstore: NewSealed: %w: the value of %s is not sealed in a sealed registry", store.ErrUnseal, v)
	}
	return nil
}

// checkKeyOnOneSealed opens one sealed value the registry holds on tx,
// if any, under the store's sealer — a value of the image a release before
// v4 sealed, else a sealed field of an entry; one that does not open is
// [store.ErrUnseal].
func (s *Store) checkKeyOnOneSealed(ctx context.Context, tx *sql.Tx) error {
	var (
		nodeID  string
		ep      datatype.EndpointNumber
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		value   []byte
	)
	err := tx.QueryRowContext(ctx, `SELECT node_id, endpoint, cluster, attribute, value FROM matter_client_values WHERE sealed = 1 LIMIT 1`).Scan(&nodeID, &ep, &cluster, &attr, &value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("sqlstore: open sealed store: %w", err)
	default:
		if _, err := s.sealer.Open(value, sealAAD(nodeID, ep, cluster, attr)); err != nil {
			return fmt.Errorf("sqlstore: open sealed store: %w: %w", store.ErrUnseal, err)
		}
		return nil
	}
	var (
		entry string
		field uint32
	)
	err = tx.QueryRowContext(ctx, `SELECT node_id, entry, field, value FROM matter_client_entries WHERE sealed = 1 LIMIT 1`).Scan(&nodeID, &entry, &field, &value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("sqlstore: open sealed store: %w", err)
	default:
		if _, err := s.sealer.Open(value, entryAAD(nodeID, entry, field)); err != nil {
			return fmt.Errorf("sqlstore: open sealed store: %w: %w", store.ErrUnseal, err)
		}
	}
	return nil
}

// moveSealedV3 runs [moveSealedV3Values] in a transaction of its own,
// which takes the write lock first (sealUnmarked's rule).
func (s *Store) moveSealedV3(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlstore: NewSealed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE matter_client_metadata SET value = value WHERE key = ?`, metadataKeySealScrubOwed); err != nil {
		return fmt.Errorf("sqlstore: NewSealed: %w", err)
	}
	moved, err := moveSealedV3Values(ctx, tx, s.sealer)
	if err != nil {
		return fmt.Errorf("sqlstore: NewSealed: move the values v3 sealed: %w", err)
	}
	if moved == 0 {
		return nil
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlstore: NewSealed: %w", err)
	}
	return nil
}

// sealUnmarked seals a registry without the canary in one transaction that
// holds the write lock first: the canary read again (marked reports one a
// concurrent NewSealed wrote meanwhile, and nothing is written), the key
// check on one sealed value, every clear secret value sealed and the
// canary written, with the scrub owed recorded. It
// returns how many values it sealed.
func (s *Store) sealUnmarked(ctx context.Context) (marked bool, sealed int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// A write first, so the transaction holds the write lock before it
	// reads, as store's sealUnmarked takes it.
	if _, err := tx.ExecContext(ctx, `UPDATE matter_client_metadata SET value = value WHERE key = ?`, metadataKeySealScrubOwed); err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	}
	if _, marked, err := readCanary(ctx, tx); err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	} else if marked {
		return true, 0, nil
	}
	// The key check before the sealing: a wrong key must not seal the
	// clear values beside values it does not open.
	if err := s.checkKeyOnOneSealed(ctx, tx); err != nil {
		return false, 0, err
	}
	if _, err := moveSealedV3Values(ctx, tx, s.sealer); err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: move the values v3 sealed: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT node_id, entry, field, value FROM matter_client_entries WHERE sealed = 0 AND entry IN (`+legacySecretEntriesSQL()+`)`) //nolint:gosec // the package's constants
	if err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	}
	type row struct {
		nodeID, entry string
		field         uint32
		value         []byte
	}
	var plain []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.nodeID, &r.entry, &r.field, &r.value); err != nil {
			_ = rows.Close()
			return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
		}
		plain = append(plain, r)
	}
	if err := closeRows(rows); err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	}
	for _, r := range plain {
		v, err := s.sealer.Seal(r.value, entryAAD(r.nodeID, r.entry, r.field))
		if err != nil {
			return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE matter_client_entries SET value = ?, sealed = 1 WHERE node_id = ? AND entry = ? AND field = ?`, v, r.nodeID, r.entry, r.field); err != nil {
			return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
		}
	}
	if err := writeCanary(ctx, tx, s.sealer); err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	}
	// Owed whether or not a value was in clear: a node forgotten before the
	// first sealing left its clear bytes in the free pages, and no row tells
	// of them (as store's sealUnmarked).
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO matter_client_metadata (key, value) VALUES (?, 1)`, metadataKeySealScrubOwed); err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, 0, fmt.Errorf("sqlstore: seal: %w", err)
	}
	return false, len(plain), nil
}

// readValue is the stored value of one row of the image as the store reads
// it: a sealed value — one a release before v4 sealed, which [NewSealed]
// moves out — opened, or [store.ErrNoSealer] without a sealer.
func (s *Store) readValue(nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID, value []byte, sealed bool) ([]byte, error) {
	switch {
	case sealed && s.sealer == nil:
		return nil, store.ErrNoSealer
	case sealed:
		v, err := s.sealer.Open(value, sealAAD(nodeID, ep, cluster, attr))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", store.ErrUnseal, err)
		}
		return v, nil
	}
	return value, nil
}

type clusterKey struct {
	ep      datatype.EndpointNumber
	cluster datatype.ClusterID
}

// Load implements client.Store: the endpoints in number order, their
// clusters in id order. A cluster with a version row but no values loads
// empty, as client.MemoryStore keeps a cluster a Save wrote.
func (s *Store) Load(ctx context.Context, nodeID string) ([]client.StoredEndpoint, error) {
	clusters := map[clusterKey]*client.StoredCluster{}
	get := func(k clusterKey) *client.StoredCluster {
		c := clusters[k]
		if c == nil {
			c = &client.StoredCluster{ID: k.cluster, Values: map[datatype.AttributeID][]byte{}}
			clusters[k] = c
		}
		return c
	}
	rows, err := s.db.QueryContext(ctx, `SELECT endpoint, cluster, attribute, value, sealed FROM matter_client_values WHERE node_id = ?`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: load %q: %w", nodeID, err)
	}
	for rows.Next() {
		var k clusterKey
		var attr datatype.AttributeID
		var value []byte
		var sealed bool
		if err := rows.Scan(&k.ep, &k.cluster, &attr, &value, &sealed); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sqlstore: load %q: %w", nodeID, err)
		}
		if value, err = s.readValue(nodeID, k.ep, k.cluster, attr, value, sealed); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sqlstore: load %q: %w", nodeID, err)
		}
		get(k).Values[attr] = value
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("sqlstore: load %q: %w", nodeID, err)
	}
	rows, err = s.db.QueryContext(ctx, `SELECT endpoint, cluster, version FROM matter_client_versions WHERE node_id = ?`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: load %q: %w", nodeID, err)
	}
	for rows.Next() {
		var k clusterKey
		var version sql.NullInt64
		if err := rows.Scan(&k.ep, &k.cluster, &version); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sqlstore: load %q: %w", nodeID, err)
		}
		c := get(k)
		if version.Valid {
			v := datatype.DataVersion(version.Int64) //nolint:gosec // the column's CHECK bounds it
			c.Version = &v
		}
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("sqlstore: load %q: %w", nodeID, err)
	}
	keys := make([]clusterKey, 0, len(clusters))
	for k := range clusters {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b clusterKey) int {
		return cmp.Or(cmp.Compare(a.ep, b.ep), cmp.Compare(a.cluster, b.cluster))
	})
	out := []client.StoredEndpoint{}
	for _, k := range keys {
		if len(out) == 0 || out[len(out)-1].Number != k.ep {
			out = append(out, client.StoredEndpoint{Number: k.ep})
		}
		ep := &out[len(out)-1]
		ep.Clusters = append(ep.Clusters, *clusters[k])
	}
	return out, nil
}

func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

// Save implements client.Store in one transaction: each given attribute is
// written, a nil value deleted (EndpointStore.ts:86-87 deletes an
// undefined key); the cluster's version is set to version, NULL for nil,
// as client.MemoryStore replaces it. A sealed row a write or a delete
// would touch is refused as writeValue says, and nothing of the Save is
// written.
func (s *Store) Save(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlstore: save %q: %w", nodeID, err)
	}
	defer func() { _ = tx.Rollback() }()
	write, err := tx.PrepareContext(ctx, writeValueSQL)
	if err != nil {
		return fmt.Errorf("sqlstore: save %q: %w", nodeID, err)
	}
	defer func() { _ = write.Close() }()
	for _, attr := range slices.Sorted(maps.Keys(values)) {
		v := values[attr]
		if v == nil {
			err = deleteValue(ctx, tx, nodeID, ep, cluster, attr)
		} else {
			err = writeValue(ctx, write, nodeID, ep, cluster, attr, v)
		}
		if err != nil {
			return fmt.Errorf("sqlstore: save %q: %w", nodeID, err)
		}
	}
	var ver any
	if version != nil {
		ver = int64(*version)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO matter_client_versions(node_id, endpoint, cluster, version) VALUES(?, ?, ?, ?)
		ON CONFLICT(node_id, endpoint, cluster) DO UPDATE SET version = excluded.version`, nodeID, ep, cluster, ver); err != nil {
		return fmt.Errorf("sqlstore: save %q: %w", nodeID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlstore: save %q: %w", nodeID, err)
	}
	return nil
}

// writeValueSQL is writeValue's statement.
const writeValueSQL = `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value, sealed) VALUES(?, ?, ?, ?, ?, 0)
	ON CONFLICT(node_id, endpoint, cluster, attribute) DO UPDATE SET value = excluded.value WHERE matter_client_values.sealed = 0`

// writeValue writes one value of the image through write, writeValueSQL
// prepared once for its transaction, in clear: no value of the
// image is a secret. A sealed row it would overwrite — one a release
// before v4 sealed and no [NewSealed] has moved yet — is refused with
// [store.ErrNoSealer] (nothing is written).
func writeValue(ctx context.Context, write *sql.Stmt, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID, v []byte) error {
	res, err := write.ExecContext(ctx, nodeID, ep, cluster, attr, v)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return store.ErrNoSealer
	}
	return nil
}

// refuseSealedValues refuses a delete of the image's values that where
// selects when one of them is sealed: a value a release before v4 sealed
// and no [NewSealed] has moved yet is a node's secret, not part of the
// image, and deleting it with the image would lose it for good. That is
// [store.ErrNoSealer], as writeValue refuses to overwrite it.
func refuseSealedValues(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	var sealed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM matter_client_values WHERE `+where+` AND sealed <> 0)`, args...).Scan(&sealed); err != nil { //nolint:gosec // fixed clauses
		return err
	}
	if sealed {
		return fmt.Errorf("%w: a value sealed before v4 is not moved yet", store.ErrNoSealer)
	}
	return nil
}

// deleteValue deletes one value of the image; a sealed one is refused
// (refuseSealedValues).
func deleteValue(ctx context.Context, tx *sql.Tx, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) error {
	const where = `node_id = ? AND endpoint = ? AND cluster = ? AND attribute = ?`
	if err := refuseSealedValues(ctx, tx, where, nodeID, ep, cluster, attr); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM matter_client_values WHERE `+where, nodeID, ep, cluster, attr)
	return err
}

// erase deletes the rows of tables that where selects. Unless whole is
// set — EraseNode, which removes the node with its secrets on purpose — a
// sealed value of the image among them is refused (refuseSealedValues)
// and nothing is deleted.
func (s *Store) erase(ctx context.Context, tables []string, whole bool, what, where string, args ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlstore: erase %s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if !whole {
		if err := refuseSealedValues(ctx, tx, where, args...); err != nil {
			return fmt.Errorf("sqlstore: erase %s: %w", what, err)
		}
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+where, args...); err != nil { //nolint:gosec // fixed table names and clauses
			return fmt.Errorf("sqlstore: erase %s: %w", what, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlstore: erase %s: %w", what, err)
	}
	return nil
}

// EraseCluster implements client.Store.
func (s *Store) EraseCluster(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID) error {
	return s.erase(ctx, imageTables, false, "cluster", `node_id = ? AND endpoint = ? AND cluster = ?`, nodeID, ep, cluster)
}

// EraseEndpoint implements client.Store.
func (s *Store) EraseEndpoint(ctx context.Context, nodeID string, ep datatype.EndpointNumber) error {
	return s.erase(ctx, imageTables, false, "endpoint", `node_id = ? AND endpoint = ?`, nodeID, ep)
}

// imageTables are the tables of a node's image.
var imageTables = []string{"matter_client_values", "matter_client_versions"}

// nodeTables are the tables of all a node has: its image and its entries.
var nodeTables = append(slices.Clone(imageTables), "matter_client_entries")

// EraseNode implements client.Store: the image and the entries.
func (s *Store) EraseNode(ctx context.Context, nodeID string) error {
	return s.erase(ctx, nodeTables, true, "node", `node_id = ?`, nodeID)
}

// NodeIDs implements client.Store: the distinct node ids of the image's
// tables and the entries', sorted.
func (s *Store) NodeIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT node_id FROM matter_client_values UNION SELECT node_id FROM matter_client_versions
			UNION SELECT node_id FROM matter_client_entries ORDER BY node_id`)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: node ids: %w", err)
	}
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sqlstore: node ids: %w", err)
		}
		out = append(out, id)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("sqlstore: node ids: %w", err)
	}
	return out, nil
}
