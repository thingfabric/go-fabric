// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// settingSecretSealedPrefix prefixes the mark [Store.AdoptSecret] keeps
// beside a secret it has seen sealed: the setting
// "store.secret_sealed:<name>", a plain row of value "1". The prefix is
// reserved for the store: a [Settings] write of a key that begins with it
// is refused, and a mark goes only with its value ([Store.DeleteSettings],
// [Store.DeleteSettingsWithPrefix]).
const settingSecretSealedPrefix = "store.secret_sealed:"

// isReservedSetting reports whether name is the store's own: the seal
// canary or a sealed mark.
func isReservedSetting(name string) bool {
	return name == settingSealCanary || strings.HasPrefix(name, settingSecretSealedPrefix)
}

// SecretAdopter is the capability [AdoptSecretSetting] uses: a [Settings]
// that adopts a secret kept in clear once, in one transaction with the
// mark that bounds the adoption to once. [Store] has it; a store that
// seals nothing (store/memstore) has no clear row to adopt and need not.
type SecretAdopter interface {
	// AdoptSecret reads key as [AdoptSecretSetting] describes, in one
	// transaction: value and ok as GetSetting returns them, adopted true
	// when a clear row was sealed and marked by this call. The clear value's
	// former bytes are then scrubbed from the medium, or the scrub is owed.
	AdoptSecret(ctx context.Context, key SecretSetting) (value string, ok, adopted bool, err error)
}

// scrubOwer is a [SecretAdopter] that says whether the scrub after an
// adoption is still owed ([Store.ScrubOwed]). It decides about one log line,
// so a wrapper without it loses that line alone.
type scrubOwer interface {
	ScrubOwed(ctx context.Context) (bool, error)
}

// AdoptSecretSetting reads key, a host's secret that a release of the
// host kept in clear before it declared the key a [SecretSetting]: the
// upgrade step a host owes such a key, in one form for every host.
//
// A sealed store refuses a SecretSetting whose row is in clear
// ([ErrUnseal]); the store cannot tell a row older than the declaration
// from one written into the file since. AdoptSecretSetting adopts the
// clear row once: it reads it as the [Setting] it was written as, writes
// it back sealed under key together with a mark that key's value is
// sealed, and logs the adoption on logger (nil is [slog.Default]). The
// mark is also set on the first read that finds the row sealed. Once the
// mark stands, a clear row is the [ErrUnseal] it is, adopted no more. A
// sealed row that does not open keeps its error.
//
// An adoption scrubs the file of the clear value's former bytes ([Scrub]),
// once, so call it before the store serves. A scrub that does not finish
// does not fail the adoption: it stays owed ([Store.ScrubOwed]), is logged and
// is run by the next [NewSealed]. Copies of the file taken before keep the
// clear value.
//
// The adoption is st's [SecretAdopter] capability, which [Store] has: the
// read, the sealed write and the mark are one transaction, and the mark is
// the store's own row, which no [Settings] write sets and no delete
// removes apart from its value. A st without the capability is read with
// GetSetting: nothing is adopted and no mark is set. A store that seals
// nothing (store/memstore) has no clear row to refuse, so turning a sealer
// on later still finds the one adoption; a wrapper around a [Store] must
// forward [SecretAdopter], or a clear row stays [ErrUnseal].
//
// The mark lives in the same settings table as the value: it bounds the
// adoption to once, it is no integrity protection against a writer of the
// file, who could delete the mark as well as the seal canary
// ([NewSealed]). [Settings.DeleteSettings] of a key (a factory reset)
// removes its mark with the value.
func AdoptSecretSetting(ctx context.Context, st Settings, key SecretSetting, logger *slog.Logger) (value string, ok bool, err error) {
	a, can := st.(SecretAdopter)
	if !can {
		return st.GetSetting(ctx, key)
	}
	value, ok, adopted, err := a.AdoptSecret(ctx, key)
	if err != nil {
		return "", false, err
	}
	if adopted {
		if logger == nil {
			logger = slog.Default()
		}
		logger.WarnContext(ctx, "store: adopted a secret setting kept in clear and sealed it; a clear value of it is refused from now on",
			"key", key.Name())
		if s, can := st.(scrubOwer); can {
			if owed, err := s.ScrubOwed(ctx); err != nil || owed {
				logger.WarnContext(ctx, "matter.store.seal_scrub_owed",
					slog.String("detail", "the adopted secret's former bytes may remain in the database file until a later start scrubs it"),
					slog.Any("err", err))
			}
		}
	}
	return value, ok, nil
}

// insertSealedMark is the statement that sets a mark; one that stands
// stays.
const insertSealedMark = `INSERT INTO matter_settings (key, value, sealed) VALUES (?, '1', 0) ON CONFLICT(key) DO NOTHING`

// AdoptSecret implements [SecretAdopter] in one transaction: the row of
// key and its mark are read, and a clear row a sealer refuses is written
// back sealed with its mark, or a sealed row that opens is marked. The
// transaction of a clear row records the owed scrub, which runs after its
// commit; one that does not finish stays owed and is no error. A
// Store without a sealer reads the value as it is and marks nothing.
func (s *Store) AdoptSecret(ctx context.Context, key SecretSetting) (value string, ok, adopted bool, err error) {
	if err := checkSettingKey(key); err != nil {
		return "", false, false, err
	}
	if isReservedSetting(key.Name()) {
		return "", false, false, fmt.Errorf("store: adopt %q: %w", key.Name(), errReservedSetting)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, false, fmt.Errorf("store: adopt %q: begin tx: %w", key.Name(), err)
	}
	defer func() { _ = tx.Rollback() }()
	// A write first, so the transaction holds the write lock before it
	// reads, as createSetting (settings.go): adoptions over one database
	// at once would otherwise each take a read lock and fail the upgrade
	// with SQLITE_BUSY instead of waiting out the busy timeout.
	if _, err := tx.ExecContext(ctx, `UPDATE matter_settings SET value = value WHERE key = ?`, key.Name()); err != nil {
		return "", false, false, fmt.Errorf("store: adopt %q: %w", key.Name(), err)
	}
	var stored string
	var sealed bool
	switch err := tx.QueryRowContext(ctx, `SELECT value, sealed FROM matter_settings WHERE key = ?`, key.Name()).Scan(&stored, &sealed); {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, false, nil
	case err != nil:
		return "", false, false, fmt.Errorf("store: get setting %q: %w", key.Name(), err)
	}
	mark := settingSecretSealedPrefix + key.Name()
	var one int
	marked := true
	switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM matter_settings WHERE key = ?`, mark).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		marked = false
	case err != nil:
		return "", false, false, fmt.Errorf("store: read the sealed mark of %q: %w", key.Name(), err)
	}
	value, oerr := s.openSetting(key, stored, sealed)
	switch {
	case oerr == nil && (!sealed || marked):
		return value, true, false, nil
	case oerr == nil:
		if _, err := tx.ExecContext(ctx, insertSealedMark, mark); err != nil {
			return "", false, false, fmt.Errorf("store: mark %q sealed: %w", key.Name(), err)
		}
		if err := tx.Commit(); err != nil {
			return "", false, false, fmt.Errorf("store: mark %q sealed: commit: %w", key.Name(), err)
		}
		return value, true, false, nil
	case !errors.Is(oerr, ErrUnseal) || sealed:
		// Another error, or a sealed row that does not open: its own
		// error stands.
		return "", false, false, fmt.Errorf("store: get setting %q: %w", key.Name(), oerr)
	case marked:
		return "", false, false, fmt.Errorf("%w: %q does not open, and its value was sealed before; a value in clear is not adopted again", oerr, key.Name())
	}
	if err := s.writeSetting(ctx, tx, key, stored); err != nil {
		return "", false, false, fmt.Errorf("store: adopt %q: %w", key.Name(), err)
	}
	if _, err := tx.ExecContext(ctx, insertSealedMark, mark); err != nil {
		return "", false, false, fmt.Errorf("store: adopt %q: mark: %w", key.Name(), err)
	}
	if err := oweScrub(ctx, tx); err != nil {
		return "", false, false, fmt.Errorf("store: adopt %q: %w", key.Name(), err)
	}
	if err := tx.Commit(); err != nil {
		return "", false, false, fmt.Errorf("store: adopt %q: commit: %w", key.Name(), err)
	}
	// The value is sealed either way; ScrubOwed says what is left.
	_, _ = settleScrub(ctx, s.db)
	return stored, true, true, nil
}
