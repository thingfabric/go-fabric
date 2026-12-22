// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"crypto/cipher"
	"encoding/binary"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
)

// ICDRegistration is one registered Check-In client of an ICD node: the
// RegisteredClients entry of the ICD Management cluster (quality "N",
// fabric-scoped) together with its ICDToken key, which matter.js keeps
// beside the attribute in the server's nonvolatile icdKeys
// (IcdManagementServer.ts:777-791 at effbe2151).
type ICDRegistration struct {
	FabricIndex      datatype.FabricIndex
	CheckInNodeID    datatype.NodeID
	MonitoredSubject uint64
	// Key is the 16-byte ICDToken the client registered. Store keeps it
	// sealed at rest ([SettingICDKey]); here it is clear.
	Key []byte
	// ClientType is ClientTypeEnum: 0 Permanent, 1 Ephemeral.
	ClientType uint8
}

// metadataKeyICDCounter is the matter_metadata key of the ICDCounter
// attribute (quality "N C", icd-management.element.ts:52).
const metadataKeyICDCounter = "icd_management.counter"

// ListICDRegistrations returns every fabric's registrations, by fabric and
// then in the order they first registered, each key opened from its
// sealed form (a key an earlier release stored in clear is read as it is):
// the sealer's for a row it sealed ([NewSealed]), [SettingICDKey]'s
// otherwise.
func (s *Store) ListICDRegistrations(ctx context.Context) ([]ICDRegistration, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT fabric_index, check_in_node_id, monitored_subject, icd_key, client_type, sealed FROM matter_icd_registrations
ORDER BY fabric_index ASC, position ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list icd registrations: %w", err)
	}
	defer rows.Close() //nolint:errcheck // cleanup-only; the scan error is the actionable one

	var (
		out    []ICDRegistration
		sealed []bool
	)
	for rows.Next() {
		var (
			r             ICDRegistration
			node, subject []byte
			mark          bool
		)
		if err := rows.Scan(&r.FabricIndex, &node, &subject, &r.Key, &r.ClientType, &mark); err != nil {
			return nil, fmt.Errorf("store: list icd registrations: scan: %w", err)
		}
		if len(node) != 8 || len(subject) != 8 {
			return nil, fmt.Errorf("store: list icd registrations: node id of %d, subject of %d bytes", len(node), len(subject))
		}
		r.CheckInNodeID = datatype.NodeID(binary.BigEndian.Uint64(node))
		r.MonitoredSubject = binary.BigEndian.Uint64(subject)
		out = append(out, r)
		sealed = append(sealed, mark)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list icd registrations: rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("store: list icd registrations: %w", err)
	}
	var aead cipher.AEAD
	for i := range out {
		r := &out[i]
		if sealed[i] || s.sealer != nil {
			if r.Key, err = s.openColumn(r.Key, sealed[i], "matter_icd_registrations", "icd_key",
				r.FabricIndex, uint64ToBE(uint64(r.CheckInNodeID)), uint64ToBE(r.MonitoredSubject)); err != nil {
				return nil, fmt.Errorf("store: list icd registrations: fabric %d node %016X: %w", r.FabricIndex, r.CheckInNodeID, err)
			}
			continue
		}
		if len(r.Key) == icdKeySize {
			continue
		}
		if aead == nil {
			if aead, err = s.icdAEAD(ctx, s.db); err != nil {
				return nil, err
			}
		}
		if r.Key, err = openICDKey(aead, r.Key, icdAAD(r.FabricIndex, r.CheckInNodeID, r.MonitoredSubject)); err != nil {
			return nil, fmt.Errorf("store: list icd registrations: fabric %d node %016X: %w", r.FabricIndex, r.CheckInNodeID, err)
		}
	}
	return out, nil
}

// ReplaceICDRegistrations replaces fabricIndex's registrations with regs,
// in order, leaving every other fabric's as they are. The entries'
// FabricIndex is ignored: they belong to fabricIndex. A removed fabric
// takes its registrations along. Each key is stored sealed, bound to its
// fabric, check-in node and monitored subject: by the store's sealer
// ([NewSealed]), or without one under the store's ICD key ([SettingICDKey],
// created on the first one).
func (s *Store) ReplaceICDRegistrations(ctx context.Context, fabricIndex datatype.FabricIndex, regs []ICDRegistration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: replace icd registrations: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM matter_icd_registrations WHERE fabric_index = ?`, fabricIndex); err != nil {
		return fmt.Errorf("store: replace icd registrations: delete: %w", err)
	}
	var aead cipher.AEAD
	if len(regs) > 0 && s.sealer == nil {
		if err := s.refuseClearSecretWrite(ctx, tx); err != nil {
			return fmt.Errorf("store: replace icd registrations: %w", err)
		}
		if aead, err = s.icdAEAD(ctx, tx); err != nil {
			return err
		}
	}
	for i, r := range regs {
		node, subject := uint64ToBE(uint64(r.CheckInNodeID)), uint64ToBE(r.MonitoredSubject)
		var (
			stored []byte
			mark   bool
		)
		if s.sealer != nil {
			if stored, err = s.sealColumn(r.Key, "matter_icd_registrations", "icd_key", fabricIndex, node, subject); err != nil {
				return err
			}
			mark = true
		} else {
			stored = sealICDKey(aead, r.Key, icdAAD(fabricIndex, r.CheckInNodeID, r.MonitoredSubject))
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO matter_icd_registrations (fabric_index, position, check_in_node_id, monitored_subject, icd_key, client_type, sealed)
VALUES (?, ?, ?, ?, ?, ?, ?)`, fabricIndex, i, node, subject, stored, r.ClientType, mark); err != nil {
			return fmt.Errorf("store: replace icd registrations: insert %d: %w", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: replace icd registrations: commit: %w", err)
	}
	return nil
}

// LoadICDCounter returns the ICDCounter SaveICDCounter stored last; ok is
// false before the first save.
func (s *Store) LoadICDCounter(ctx context.Context) (counter uint32, ok bool, err error) {
	v, ok, err := s.GetMetadataCounter(ctx, metadataKeyICDCounter)
	if err != nil || !ok {
		return 0, ok, err
	}
	return uint32(v), true, nil //nolint:gosec // G115: SaveICDCounter stores a uint32
}

// SaveICDCounter stores the ICDCounter.
func (s *Store) SaveICDCounter(ctx context.Context, counter uint32) error {
	return s.SetMetadataCounter(ctx, metadataKeyICDCounter, uint64(counter))
}
