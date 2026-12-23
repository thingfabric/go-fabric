// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/store"
)

// entryAAD is the aad of one sealed field of a node's entry, binding it to
// its table, column and row — the node, the entry's name and the field —
// so a field moved to another row, or to another entry, does not open.
func entryAAD(nodeID, entry string, field uint32) []byte {
	b := []byte(sealAADPrefix)
	add := func(p []byte) { b = appendAADPart(b, p) }
	add([]byte("matter_client_entries"))
	add([]byte("value"))
	add([]byte(nodeID))
	add([]byte(entry))
	add(binary.BigEndian.AppendUint32(nil, field))
	return b
}

// errNilEntryKey is a nil key given to an entry method.
var errNilEntryKey = errors.New("sqlstore: nil entry key")

// LoadEntry implements client.Store: the fields of the node's entry under
// key, empty when it has none. The row is the truth: a sealed field read
// through a [store.Setting] is [store.ErrSettingKind]; a sealed field
// without a sealer is [store.ErrNoSealer]; a field of a
// [store.SecretSetting] in clear under a sealer is [store.ErrUnseal].
func (s *Store) LoadEntry(ctx context.Context, nodeID string, key store.SettingKey) (map[uint32][]byte, error) {
	if key == nil {
		return nil, errNilEntryKey
	}
	name := key.Name()
	rows, err := s.db.QueryContext(ctx, `SELECT field, value, sealed FROM matter_client_entries WHERE node_id = ? AND entry = ?`, nodeID, name)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: load entry %q of %q: %w", name, nodeID, err)
	}
	out := map[uint32][]byte{}
	for rows.Next() {
		var (
			field  uint32
			value  []byte
			sealed bool
		)
		if err := rows.Scan(&field, &value, &sealed); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sqlstore: load entry %q of %q: %w", name, nodeID, err)
		}
		if value, err = s.openEntryField(nodeID, key, field, value, sealed); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sqlstore: load entry %q of %q: %w", name, nodeID, err)
		}
		out[field] = value
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("sqlstore: load entry %q of %q: %w", name, nodeID, err)
	}
	return out, nil
}

// openEntryField is one stored field as the store reads it through key
// (the row-truth rules of [Store.LoadEntry]).
func (s *Store) openEntryField(nodeID string, key store.SettingKey, field uint32, value []byte, sealed bool) ([]byte, error) {
	switch {
	case sealed && !key.Secret():
		return nil, store.ErrSettingKind
	case sealed && s.sealer == nil:
		return nil, store.ErrNoSealer
	case sealed:
		v, err := s.sealer.Open(value, entryAAD(nodeID, key.Name(), field))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", store.ErrUnseal, err)
		}
		return v, nil
	case key.Secret() && s.sealer != nil:
		return nil, fmt.Errorf("%w: a field of a secret entry in clear under a sealer", store.ErrUnseal)
	}
	return value, nil
}

// SaveEntries implements client.Store in one transaction: every field
// given is written, a nil one deleted. A field of a [store.SecretSetting]
// is sealed under a sealer; without one it is written in clear, and in a
// registry that carries the seal canary refused with [store.ErrNoSealer].
// An entry the store holds sealed written through a [store.Setting], or
// one name given as both kinds, is [store.ErrSettingKind]; a sealed field
// a store without a sealer would overwrite is [store.ErrNoSealer]. A
// refusal writes nothing of the call.
func (s *Store) SaveEntries(ctx context.Context, nodeID string, entries map[store.SettingKey]map[uint32][]byte) error {
	keys, err := sortedEntryKeys(entries)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlstore: save entries of %q: %w", nodeID, err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, key := range keys {
		if err := s.writeEntry(ctx, tx, nodeID, key, entries[key]); err != nil {
			return fmt.Errorf("sqlstore: save entry %q of %q: %w", key.Name(), nodeID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlstore: save entries of %q: %w", nodeID, err)
	}
	return nil
}

// sortedEntryKeys are the keys of entries in name order; a nil key is
// refused, and so is one name given as both kinds.
func sortedEntryKeys(entries map[store.SettingKey]map[uint32][]byte) ([]store.SettingKey, error) {
	keys := make([]store.SettingKey, 0, len(entries))
	for k := range entries {
		if k == nil {
			return nil, errNilEntryKey
		}
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b store.SettingKey) int {
		switch {
		case a.Name() < b.Name():
			return -1
		case a.Name() > b.Name():
			return 1
		}
		return 0
	})
	for i := 1; i < len(keys); i++ {
		if keys[i].Name() == keys[i-1].Name() {
			return nil, fmt.Errorf("%w: entry %q given as both kinds", store.ErrSettingKind, keys[i].Name())
		}
	}
	return keys, nil
}

// writeEntry writes one entry's fields on tx.
func (s *Store) writeEntry(ctx context.Context, tx *sql.Tx, nodeID string, key store.SettingKey, fields map[uint32][]byte) error {
	name := key.Name()
	if !key.Secret() {
		var sealed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_entries WHERE node_id = ? AND entry = ? AND sealed = 1`, nodeID, name).Scan(&sealed); err != nil {
			return err
		}
		if sealed > 0 {
			return store.ErrSettingKind
		}
	} else if s.sealer == nil {
		if err := refuseClearSecretWrite(ctx, tx); err != nil {
			return err
		}
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		v := fields[field]
		if v == nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM matter_client_entries WHERE node_id = ? AND entry = ? AND field = ?`, nodeID, name, field); err != nil {
				return err
			}
			continue
		}
		if key.Secret() && s.sealer != nil {
			sealedValue, err := s.sealer.Seal(v, entryAAD(nodeID, name, field))
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO matter_client_entries(node_id, entry, field, value, sealed) VALUES(?, ?, ?, ?, 1)
				ON CONFLICT(node_id, entry, field) DO UPDATE SET value = excluded.value, sealed = 1`, nodeID, name, field, sealedValue); err != nil {
				return err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO matter_client_entries(node_id, entry, field, value, sealed) VALUES(?, ?, ?, ?, 0)
			ON CONFLICT(node_id, entry, field) DO UPDATE SET value = excluded.value WHERE matter_client_entries.sealed = 0`, nodeID, name, field, v)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return store.ErrNoSealer
		}
	}
	return nil
}

// EraseEntries implements client.Store: the named entries of the node go,
// whatever their kind.
func (s *Store) EraseEntries(ctx context.Context, nodeID string, keys ...store.SettingKey) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlstore: erase entries of %q: %w", nodeID, err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, k := range keys {
		if k == nil {
			return errNilEntryKey
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM matter_client_entries WHERE node_id = ? AND entry = ?`, nodeID, k.Name()); err != nil {
			return fmt.Errorf("sqlstore: erase entry %q of %q: %w", k.Name(), nodeID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlstore: erase entries of %q: %w", nodeID, err)
	}
	return nil
}
