// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
)

// IdentityRecord is the per-fabric node operational credential bundle.
// One identity per fabric: the bridge has exactly one operational node
// per fabric.
type IdentityRecord struct {
	// FabricIndex links this identity to matter_fabrics.fabric_index.
	FabricIndex datatype.FabricIndex
	// NOC is the Node Operational Certificate bytes (Matter-cert TLV
	// per §11.18.4.4).
	NOC []byte
	// ICAC is the optional Intermediate CA certificate. nil means
	// the NOC is signed directly by the fabric root.
	ICAC []byte
	// PrivateKey is the 32-byte raw P-256 scalar matching the NOC's
	// public key: the storage of the node's default operational keystore
	// (cluster/core, contract.OperationalKeystore), which alone writes
	// and reads it. A [Store] made by [NewSealed] seals it at rest; one
	// made by [New] persists it as it is. It is empty when the host's
	// keystore holds the key (node.Config.OperationalKeystore).
	PrivateKey []byte
	// IPK is the 16-byte Identity Protection Key for this fabric
	// (used in CASE Sigma).
	IPK []byte
}

// ipkSize is the IPK's size, the length cluster/core's AddNOC accepts
// (operational_credentials.go, IPKValue); UpsertIdentity and GetIdentity
// refuse another.
const ipkSize = 16

// checkIdentity is the write side of the identity's lengths: an ipkSize
// IPK, what GetIdentity accepts (store/memstore copies the rule). The
// private key may be empty: a host keystore keeps it.
func checkIdentity(rec IdentityRecord) error {
	if len(rec.IPK) != ipkSize {
		return fmt.Errorf("store: ipk length=%d (want %d)", len(rec.IPK), ipkSize)
	}
	return nil
}

// identityTable is the table the identity's secrets are sealed in.
const identityTable = "matter_node_identities"

// UpsertIdentity inserts or replaces the identity row for
// rec.FabricIndex. The fabric must already exist (FK constraint). The
// IPK must be 16 bytes, what GetIdentity accepts; the private key may be
// empty (a host keystore's), and is stored as an empty value, not NULL. A pending UpdateNOC's prior credentials stay. Without a sealer it refuses
// a row a sealer sealed, whose prior key it would leave sealed under a
// clear mark.
func (s *Store) UpsertIdentity(ctx context.Context, rec IdentityRecord) error {
	if err := checkIdentity(rec); err != nil {
		return fmt.Errorf("store: upsert identity: %w", err)
	}
	rec.PrivateKey = nonNilKey(rec.PrivateKey)
	if s.sealer != nil {
		return s.inTx(ctx, "upsert identity", func(tx *sql.Tx) error { return s.upsertSealedIdentity(ctx, tx, rec) })
	}
	if err := s.refuseClearSecretWrite(ctx, s.db); err != nil {
		return fmt.Errorf("store: upsert identity: %w", err)
	}
	res, err := s.db.ExecContext(
		ctx, `
INSERT INTO matter_node_identities
    (fabric_index, noc, icac, private_key, ipk)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(fabric_index) DO UPDATE SET
    noc         = excluded.noc,
    icac        = excluded.icac,
    private_key = excluded.private_key,
    ipk         = excluded.ipk
WHERE matter_node_identities.sealed = 0`,
		rec.FabricIndex, rec.NOC, nullableBytes(rec.ICAC), rec.PrivateKey, rec.IPK,
	)
	if err != nil {
		return fmt.Errorf("store: upsert identity: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: upsert identity: %w", err)
	} else if n == 0 {
		return fmt.Errorf("store: upsert identity: %w", ErrNoSealer)
	}
	return nil
}

// upsertSealedIdentity is UpsertIdentity under a sealer, in tx: the row's
// secrets sealed, a sealed prior key kept; a row without the seal mark is
// refused ([ErrUnseal]). Its first statement writes, so the transaction
// holds the write lock before it reads.
func (s *Store) upsertSealedIdentity(ctx context.Context, tx *sql.Tx, rec IdentityRecord) error {
	if _, err := tx.ExecContext(ctx, `UPDATE matter_node_identities SET sealed = sealed WHERE fabric_index = ?`, rec.FabricIndex); err != nil {
		return err
	}
	var (
		prior  []byte
		sealed bool
	)
	err := tx.QueryRowContext(ctx, `SELECT prior_private_key, sealed FROM matter_node_identities WHERE fabric_index = ?`, rec.FabricIndex).Scan(&prior, &sealed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// a new identity
	case err != nil:
		return err
	case !sealed:
		return clearRowUnderSealer(identityTable)
	}
	key, err := s.sealColumn(rec.PrivateKey, identityTable, "private_key", rec.FabricIndex)
	if err != nil {
		return err
	}
	ipk, err := s.sealColumn(rec.IPK, identityTable, "ipk", rec.FabricIndex)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO matter_node_identities
    (fabric_index, noc, icac, private_key, ipk, prior_private_key, sealed)
VALUES (?, ?, ?, ?, ?, ?, 1)
ON CONFLICT(fabric_index) DO UPDATE SET
    noc               = excluded.noc,
    icac              = excluded.icac,
    private_key       = excluded.private_key,
    ipk               = excluded.ipk,
    prior_private_key = excluded.prior_private_key,
    sealed            = 1`,
		rec.FabricIndex, rec.NOC, nullableBytes(rec.ICAC), key, ipk, nullableBytes(prior))
	return err
}

// GetIdentity returns the identity for fabricIndex. Returns
// [ErrIdentityNotFound] when no row exists.
func (s *Store) GetIdentity(ctx context.Context, fabricIndex datatype.FabricIndex) (IdentityRecord, error) {
	var (
		rec    IdentityRecord
		icac   sql.NullString
		sealed bool
	)
	rec.FabricIndex = fabricIndex
	err := s.db.QueryRowContext(ctx, `
SELECT noc, icac, private_key, ipk, sealed FROM matter_node_identities
WHERE fabric_index = ?`, fabricIndex).Scan(&rec.NOC, &icac, &rec.PrivateKey, &rec.IPK, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return IdentityRecord{}, ErrIdentityNotFound
	}
	if err != nil {
		return IdentityRecord{}, fmt.Errorf("store: get identity: %w", err)
	}
	if icac.Valid {
		rec.ICAC = []byte(icac.String)
	}
	if rec.PrivateKey, err = s.openColumn(rec.PrivateKey, sealed, identityTable, "private_key", fabricIndex); err != nil {
		return IdentityRecord{}, fmt.Errorf("store: get identity: %w", err)
	}
	if rec.IPK, err = s.openColumn(rec.IPK, sealed, identityTable, "ipk", fabricIndex); err != nil {
		return IdentityRecord{}, fmt.Errorf("store: get identity: %w", err)
	}
	if len(rec.IPK) != ipkSize {
		return IdentityRecord{}, fmt.Errorf("store: get identity: ipk length=%d (want %d)", len(rec.IPK), ipkSize)
	}
	return rec, nil
}

// nonNilKey is key, or an empty value for a nil one: the private_key
// column is NOT NULL, and an empty key — a host keystore's — is stored
// (and sealed) as an empty value.
func nonNilKey(key []byte) []byte {
	if key == nil {
		return []byte{}
	}
	return key
}

// nullableBytes turns a nil byte slice into a SQL NULL. modernc.org/sqlite
// stores []byte{} and NULL as distinct values, and we want NULL for
// "no ICAC".
func nullableBytes(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}
