// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// settingSecretSealedPrefix prefixes the mark AdoptSecretSetting keeps
// beside a secret it has seen sealed: the setting
// "store.secret_sealed:<name>", a plain Setting of value "1".
const settingSecretSealedPrefix = "store.secret_sealed:"

// secretSealedMark is the mark of key.
func secretSealedMark(key SecretSetting) Setting {
	return Setting(settingSecretSealedPrefix + key.Name())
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
// sealed (one [Settings.SetSettings]), and logs the adoption on logger
// (nil is [slog.Default]). The mark is also set on the first read that
// finds the row sealed. Once the mark stands, a clear row is the
// [ErrUnseal] it is, adopted no more. A sealed row that does not open
// keeps its error, and a store that seals nothing (store.New,
// store/memstore) reads the value as it is and sets no mark, so turning a
// sealer on later still finds the one adoption.
//
// The mark lives in the same settings table as the value: it bounds the
// adoption to once, it is no integrity protection against a writer of the
// file, who could delete the mark as well as the seal canary
// ([NewSealed]). [Settings.DeleteSettings] of every key (a factory reset)
// removes the marks with the values.
//
// The read of the clear row and the sealed write are not one transaction:
// a sealed write of key by another caller in between is replaced by the
// adopted value. Call it once at start, before anything else writes key.
func AdoptSecretSetting(ctx context.Context, st Settings, key SecretSetting, logger *slog.Logger) (value string, ok bool, err error) {
	value, ok, err = st.GetSetting(ctx, key)
	switch {
	case err == nil:
		if ok {
			if err := markSealedOnce(ctx, st, key); err != nil {
				return "", false, err
			}
		}
		return value, ok, nil
	case !errors.Is(err, ErrUnseal):
		return "", false, err
	}
	_, marked, merr := st.GetSetting(ctx, secretSealedMark(key))
	if merr != nil {
		return "", false, fmt.Errorf("store: read the sealed mark of %q: %w", key.Name(), merr)
	}
	if marked {
		return "", false, fmt.Errorf("%w: %q does not open, and its value was sealed before; a value in clear is not adopted again", err, key.Name())
	}
	plain, found, cerr := st.GetSetting(ctx, Setting(key))
	if cerr != nil || !found {
		// A sealed row that does not open: ErrSettingKind on the Setting
		// read. Its own error stands.
		return "", false, err
	}
	if err := st.SetSettings(ctx, map[SettingKey]string{key: plain, secretSealedMark(key): "1"}); err != nil {
		return "", false, fmt.Errorf("store: adopt %q: %w", key.Name(), err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.WarnContext(ctx, "store: adopted a secret setting kept in clear and sealed it; a clear value of it is refused from now on",
		"key", key.Name())
	return plain, true, nil
}

// markSealedOnce sets key's mark when key's row is sealed and the mark is
// not yet set. A sealed row read through a Setting is [ErrSettingKind];
// a row a store without a sealer kept reads, and is not marked.
func markSealedOnce(ctx context.Context, st Settings, key SecretSetting) error {
	_, marked, err := st.GetSetting(ctx, secretSealedMark(key))
	if err != nil {
		return fmt.Errorf("store: read the sealed mark of %q: %w", key.Name(), err)
	}
	if marked {
		return nil
	}
	if _, _, err := st.GetSetting(ctx, Setting(key)); !errors.Is(err, ErrSettingKind) {
		return nil
	}
	if err := st.SetSetting(ctx, secretSealedMark(key), "1"); err != nil {
		return fmt.Errorf("store: mark %q sealed: %w", key.Name(), err)
	}
	return nil
}
