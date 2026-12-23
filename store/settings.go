// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SettingKey is the key of one setting: its name, and whether its value is
// a secret. The two kinds are [Setting] and [SecretSetting], and the owner
// of a key declares its kind where it declares the key — a cluster
// server, the node, the controller's CA, a host — so the store keeps no
// list of its consumers' secrets: a [Store] made by [NewSealed] seals the
// value of every [SecretSetting] it writes, a host's keys as much as the
// module's.
//
// The row is the truth on a read: a sealed row read through a [Setting] is
// [ErrSettingKind], never opened as a value that is not a secret, and a
// [Setting] written over a sealed row is refused with ErrSettingKind, so a
// declaration that loses its secret kind fails instead of writing the
// secret in clear. A [SecretSetting] whose row a sealed store finds in
// clear is [ErrUnseal], as every other clear secret row under a sealer.
type SettingKey interface {
	// Name is the key's name: the matter_settings row's key, and a part
	// of a sealed value's aad.
	Name() string
	// Secret reports whether the value is a secret.
	Secret() bool
	settingKey()
}

// Setting is the key of a setting whose value is not a secret: kept as it
// is by every store.
type Setting string

// Name implements [SettingKey].
func (k Setting) Name() string { return string(k) }

// Secret implements [SettingKey]: false.
func (Setting) Secret() bool { return false }

func (Setting) settingKey() {}

// SecretSetting is the key of a setting whose value is a secret: a key, a
// credential, anything whose reader learns what the node keeps from a
// copy of its database. A [Store] made by [NewSealed] seals it; a Store
// made by [New] keeps it as it is and refuses to write it into a
// database a sealer marked ([ErrNoSealer]).
type SecretSetting string

// Name implements [SettingKey].
func (k SecretSetting) Name() string { return string(k) }

// Secret implements [SettingKey]: true.
func (SecretSetting) Secret() bool { return true }

func (SecretSetting) settingKey() {}

// ErrSettingKind is a setting whose row and key disagree on whether the
// value is a secret: a sealed row read or overwritten through a [Setting],
// or one name given as both kinds in one call. The key's declaration lost
// its secret kind; the value stays as it was.
var ErrSettingKind = errors.New("store: the setting's row is sealed and its key is not a SecretSetting")

// Setting keys for persisted writable cluster attributes. Matter
// §11.1.5 marks NodeLabel (0x0005) and Location (0x0006) with the "N"
// (non-volatile) quality — a commissioner write must survive a daemon
// restart. matter.js persists them through the behavior state storage
// (BasicInformationServer state with persistent qualities).
const (
	// SettingNodeLabel holds the commissioner-written
	// BasicInformation.NodeLabel.
	SettingNodeLabel Setting = "basic_information.node_label"
	// SettingLocation holds the commissioner-written
	// BasicInformation.Location (ISO-3166 2-letter code).
	SettingLocation Setting = "basic_information.location"
	// SettingUniqueID holds BasicInformation.UniqueID. The attribute
	// carries quality F (fixed for the lifetime of the device, Matter
	// §11.1.5.19), which a derivation can only approximate: it is stable
	// exactly as long as its inputs are, so a config edit to the bridge
	// label would move the node's identity under every controller cache.
	// Persisting the value on first boot and feeding it back through
	// core.BasicInformationConfig.UniqueID makes the attribute genuinely fixed — the same
	// shape matter.js uses (BasicInformationServer's uniqueId, quality
	// "FN": created once, restored from state afterwards).
	SettingUniqueID Setting = "basic_information.unique_id"
	// SettingTermsAcceptance holds the committed terms-and-conditions
	// acceptance of GeneralCommissioning's TC feature, "<version>:<bits>"
	// (cluster/core general_commissioning_tc.go); erased with the store.
	SettingTermsAcceptance Setting = "general_commissioning.tc_acceptance"
)

// MetadataKeyEventNumber is the matter_metadata key holding the
// persisted EventNumber ceiling. The event log seeds its counter from
// this value at boot and re-persists a new ceiling ahead of use, so
// event numbers stay monotonic across restarts (Matter §7.14.1.1;
// chip EventManagement's counter-epoch pattern).
const MetadataKeyEventNumber = "event_number_ceiling"

// GetSetting returns the persisted string for key. ok=false when the
// key has never been written (callers keep their configured default). A
// sealed value is opened ([NewSealed]); the row is the truth
// ([SettingKey]).
func (s *Store) GetSetting(ctx context.Context, key SettingKey) (value string, ok bool, err error) {
	if err := checkSettingKey(key); err != nil {
		return "", false, err
	}
	value, ok, err = s.readSetting(ctx, s.db, key)
	if err != nil {
		return "", false, fmt.Errorf("store: get setting %q: %w", key.Name(), err)
	}
	return value, ok, nil
}

// errReservedSetting is a Settings write of a key the store keeps for
// itself: the seal canary's, or one with the sealed mark's prefix
// (store.secret_sealed:, [AdoptSecretSetting]).
var errReservedSetting = errors.New("store: the key is reserved for the store")

// checkSettingKey refuses a nil key.
func checkSettingKey(key SettingKey) error {
	if key == nil {
		return errors.New("store: nil setting key")
	}
	return nil
}

// checkSettingWrite refuses a write of a key reserved for the store — the
// seal canary's and every sealed mark's (isReservedSetting) — and a secret
// setting a Store without a sealer would write in clear into a sealed
// database ([ErrNoSealer]).
func (s *Store) checkSettingWrite(ctx context.Context, q sqlExecQuerier, key SettingKey) error {
	if err := checkSettingKey(key); err != nil {
		return err
	}
	if isReservedSetting(key.Name()) {
		return errReservedSetting
	}
	if key.Secret() {
		return s.refuseClearSecretWrite(ctx, q)
	}
	return nil
}

// upsertSetting is the statement of SetSetting and SetSettings. A value
// in clear replaces only a row in clear: over a sealed row it changes
// nothing, and writeSetting refuses it.
const upsertSetting = `
INSERT INTO matter_settings (key, value, sealed) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, sealed = excluded.sealed
WHERE matter_settings.sealed = 0 OR excluded.sealed = 1`

// writeSetting writes one setting on q: checked, sealed when the store
// has a sealer and the key is a [SecretSetting], and refused over a sealed
// row when the value is written in clear — [ErrSettingKind] for a
// [Setting], [ErrNoSealer] for a secret a store without a sealer writes.
func (s *Store) writeSetting(ctx context.Context, q sqlExecQuerier, key SettingKey, value string) error {
	if err := s.checkSettingWrite(ctx, q, key); err != nil {
		return err
	}
	stored, sealed, err := s.sealSetting(key, value)
	if err != nil {
		return err
	}
	res, err := q.ExecContext(ctx, upsertSetting, key.Name(), stored, sealed)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return clearOverSealed(key)
	}
	return nil
}

// clearOverSealed is the error of a value in clear written over a sealed
// row.
func clearOverSealed(key SettingKey) error {
	if key.Secret() {
		return fmt.Errorf("%w: the row is sealed", ErrNoSealer)
	}
	return ErrSettingKind
}

// SetSetting upserts the persisted string for key, sealed when the store
// has a sealer and the key is a [SecretSetting] ([NewSealed]).
func (s *Store) SetSetting(ctx context.Context, key SettingKey, value string) error {
	if err := s.writeSetting(ctx, s.db, key, value); err != nil {
		return fmt.Errorf("store: set setting %q: %w", settingName(key), err)
	}
	return nil
}

// settingName is key's name for an error, "" for a nil key.
func settingName(key SettingKey) string {
	if key == nil {
		return ""
	}
	return key.Name()
}

// sortedSettingKeys returns the keys of values in ascending name order; a
// nil key, and one name given as both kinds, are errors.
func sortedSettingKeys(values map[SettingKey]string) ([]SettingKey, error) {
	keys := make([]SettingKey, 0, len(values))
	seen := make(map[string]bool, len(values))
	for k := range values {
		if err := checkSettingKey(k); err != nil {
			return nil, err
		}
		if seen[k.Name()] {
			return nil, fmt.Errorf("%w: %q is given as a Setting and as a SecretSetting", ErrSettingKind, k.Name())
		}
		seen[k.Name()] = true
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b SettingKey) int { return strings.Compare(a.Name(), b.Name()) })
	return keys, nil
}

// SetSettings implements [Settings]: every key of values is upserted in one
// transaction, in ascending key order, so a failure on any key rolls back
// the ones before it and the call leaves none of them written.
func (s *Store) SetSettings(ctx context.Context, values map[SettingKey]string) error {
	if len(values) == 0 {
		return nil
	}
	keys, err := sortedSettingKeys(values)
	if err != nil {
		return fmt.Errorf("store: set settings: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set settings: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, k := range keys {
		if err := s.writeSetting(ctx, tx, k, values[k]); err != nil {
			return fmt.Errorf("store: set settings: %q: %w", k.Name(), err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: set settings: commit: %w", err)
	}
	return nil
}

// CreateSetting implements [Settings]: value is written under key only
// when the key holds none, in one transaction, so of several callers that
// create one key at once exactly one writes it and every one returns the
// value that one wrote.
func (s *Store) CreateSetting(ctx context.Context, key SettingKey, value string) (stored string, created bool, err error) {
	stored, created, err = s.createSetting(ctx, key, value)
	if err != nil {
		return "", false, fmt.Errorf("store: create setting %q: %w", settingName(key), err)
	}
	return stored, created, nil
}

func (s *Store) createSetting(ctx context.Context, key SettingKey, value string) (stored string, created bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkSettingKey(key); err != nil {
		return "", false, err
	}
	// A write first, so the transaction holds the write lock before it
	// reads (as fabric.go's AllocateFabricIndex): two creators over one
	// database, each with a read lock taken, would otherwise deadlock on
	// the upgrade, and SQLite fails one at once with SQLITE_BUSY instead
	// of waiting out its busy timeout.
	if _, err := tx.ExecContext(ctx, `UPDATE matter_settings SET value = value WHERE key = ?`, key.Name()); err != nil {
		return "", false, err
	}
	if err := s.checkSettingWrite(ctx, tx, key); err != nil {
		return "", false, err
	}
	sealedValue, sealed, err := s.sealSetting(key, value)
	if err != nil {
		return "", false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO matter_settings (key, value, sealed) VALUES (?, ?, ?) ON CONFLICT(key) DO NOTHING`,
		key.Name(), sealedValue, sealed)
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	stored, created = value, n == 1
	if !created {
		var ok bool
		if stored, ok, err = s.readSetting(ctx, tx, key); err != nil {
			return "", false, err
		} else if !ok {
			return "", false, errors.New("store: the key is neither stored nor created")
		}
	}
	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("commit: %w", err)
	}
	return stored, created, nil
}

// DeleteSettings implements [Settings]: every key is deleted in one
// transaction, so a failure on any key keeps all of them. A key's sealed
// mark ([AdoptSecretSetting]) goes with it in the same transaction; a key
// reserved for the store — the seal canary, a mark named directly — is
// left as it is.
func (s *Store) DeleteSettings(ctx context.Context, keys ...SettingKey) error {
	if len(keys) == 0 {
		return nil
	}
	for _, k := range keys {
		if err := checkSettingKey(k); err != nil {
			return fmt.Errorf("store: delete settings: %w", err)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: delete settings: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, k := range keys {
		if isReservedSetting(k.Name()) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM matter_settings WHERE key IN (?, ?)`,
			k.Name(), settingSecretSealedPrefix+k.Name()); err != nil {
			return fmt.Errorf("store: delete settings: %q: %w", k.Name(), err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: delete settings: commit: %w", err)
	}
	return nil
}

// DeleteSettingsWithPrefix implements [Settings] in one transaction: the
// keys from prefix up to, not including, prefix with its final "." raised
// to "/" — exactly the keys that begin with prefix under the BINARY
// collation the key column compares with — and the sealed marks of those
// keys. The keys reserved for the store are left: the seal canary, and a
// mark whose own name begins with prefix (one of "store.") unless its
// value's does.
func (s *Store) DeleteSettingsWithPrefix(ctx context.Context, prefix string) error {
	if err := checkSettingsPrefix(prefix); err != nil {
		return err
	}
	end := settingsPrefixEnd(prefix)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: delete settings with prefix %q: begin tx: %w", prefix, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM matter_settings WHERE key >= ? AND key < ? AND key <> ? AND NOT (key >= ? AND key < ?)`,
		prefix, end, settingSealCanary, settingSecretSealedPrefix, settingSecretSealedPrefixEnd); err != nil {
		return fmt.Errorf("store: delete settings with prefix %q: %w", prefix, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM matter_settings WHERE key >= ? AND key < ?`,
		settingSecretSealedPrefix+prefix, settingSecretSealedPrefix+end); err != nil {
		return fmt.Errorf("store: delete settings with prefix %q: the sealed marks: %w", prefix, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: delete settings with prefix %q: commit: %w", prefix, err)
	}
	return nil
}

// settingSecretSealedPrefixEnd is the first key after every sealed mark:
// the mark prefix with its final ":" raised to ";".
const settingSecretSealedPrefixEnd = "store.secret_sealed;"

// checkSettingsPrefix refuses a prefix [Settings.DeleteSettingsWithPrefix]
// does not accept: one that does not end in ".", the empty one included.
func checkSettingsPrefix(prefix string) error {
	if !strings.HasSuffix(prefix, ".") {
		return fmt.Errorf(`store: delete settings with prefix %q: a prefix must end in "."`, prefix)
	}
	return nil
}

// settingsPrefixEnd is the first key after every key that begins with
// prefix, which ends in ".": the prefix with that dot raised to "/".
func settingsPrefixEnd(prefix string) string {
	return prefix[:len(prefix)-1] + "/"
}

// GetMetadataCounter returns the persisted integer counter for key
// from matter_metadata. ok=false when the key has never been written.
func (s *Store) GetMetadataCounter(ctx context.Context, key string) (value uint64, ok bool, err error) {
	row := s.db.QueryRowContext(ctx, `SELECT value FROM matter_metadata WHERE key = ?`, key)
	var v int64
	if err := row.Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("store: get metadata %q: %w", key, err)
	}
	if v < 0 {
		return 0, false, fmt.Errorf("store: metadata %q negative: %d", key, v)
	}
	return uint64(v), true, nil
}

// SetMetadataCounter upserts the integer counter for key in
// matter_metadata.
func (s *Store) SetMetadataCounter(ctx context.Context, key string, value uint64) error {
	if value > 1<<62 {
		return fmt.Errorf("store: metadata %q overflows int64: %d", key, value)
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO matter_metadata (key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, int64(value)); err != nil { //nolint:gosec // bounded by the 1<<62 guard above
		return fmt.Errorf("store: set metadata %q: %w", key, err)
	}
	return nil
}
