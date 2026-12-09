// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// adoptedSealed returns a sealed store whose hostSecret is sealed and
// adopted, its mark standing.
func adoptedSealed(t *testing.T) (*store.Store, *sql.DB) {
	t.Helper()
	ctx := t.Context()
	db := openTestDB(t)
	s := sealedOver(t, db)
	if err := s.SetSetting(ctx, hostSecret, "sealed"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AdoptSecretSetting(ctx, s, hostSecret, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.GetSetting(ctx, secretMark); err != nil || !ok {
		t.Fatalf("the mark after the first read: %v, %v", ok, err)
	}
	return s, db
}

func markStands(ctx context.Context, t *testing.T, s *store.Store) bool {
	t.Helper()
	_, ok, err := s.GetSetting(ctx, secretMark)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestSealedMarkIsReservedForTheStore (fact note PR D follow-up §2, probe
// 1): the mark is the store's own — a Settings write of it is refused, a
// delete that names it leaves it.
func TestSealedMarkIsReservedForTheStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _ := adoptedSealed(t)
	if err := s.SetSetting(ctx, secretMark, "x"); err == nil {
		t.Error("SetSetting of the mark succeeded")
	}
	if err := s.SetSettings(ctx, map[store.SettingKey]string{secretMark: "x"}); err == nil {
		t.Error("SetSettings of the mark succeeded")
	}
	if _, _, err := s.CreateSetting(ctx, store.Setting("store.secret_sealed:other"), "1"); err == nil {
		t.Error("CreateSetting of a mark succeeded")
	}
	if err := s.DeleteSettings(ctx, secretMark); err != nil {
		t.Fatal(err)
	}
	if !markStands(ctx, t, s) {
		t.Fatal("DeleteSettings of the mark removed it")
	}
}

// TestSealedMarkSurvivesAPortDeleteBesideAFileWriter (probe 2): a host
// that deletes settings through the port — the mark named, or a prefix
// over "store." — no longer opens the adoption of a clear value a writer
// of the file puts in the sealed row's place.
func TestSealedMarkSurvivesAPortDeleteBesideAFileWriter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, db := adoptedSealed(t)
	if err := s.DeleteSettings(ctx, secretMark); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSettingsWithPrefix(ctx, "store."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE matter_settings SET value = 'chosen', sealed = 0 WHERE key = ?`, hostSecret.Name()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AdoptSecretSetting(ctx, s, hostSecret, slog.New(slog.DiscardHandler)); !errors.Is(err, store.ErrUnseal) {
		t.Fatalf("a clear row after the port deletes = %v, want store.ErrUnseal", err)
	}
	if v, sealed := settingRow(t, db, hostSecret.Name()); sealed || v != "chosen" {
		t.Fatalf("the refused clear row was adopted: %q, sealed %v", v, sealed)
	}
}

// TestSealedMarkGoesOnlyWithItsValue (probe 3): over the port alone, a
// delete of the value takes its mark with it in the same transaction (no
// mark left standing for a value that is gone), a delete of the mark
// alone or of a prefix over "store." leaves it, and a prefix delete over
// the value's name takes both.
func TestSealedMarkGoesOnlyWithItsValue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _ := adoptedSealed(t)
	if err := s.DeleteSettingsWithPrefix(ctx, "store."); err != nil {
		t.Fatal(err)
	}
	if !markStands(ctx, t, s) {
		t.Fatal("DeleteSettingsWithPrefix(store.) removed the mark of a value that stays")
	}
	if err := s.DeleteSettings(ctx, hostSecret); err != nil {
		t.Fatal(err)
	}
	if markStands(ctx, t, s) {
		t.Fatal("DeleteSettings of the value left its mark")
	}

	s2, db2 := adoptedSealed(t)
	if err := s2.DeleteSettingsWithPrefix(ctx, "host."); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s2.GetSetting(ctx, hostSecret); err != nil || ok {
		t.Fatalf("the value after DeleteSettingsWithPrefix(host.): %v, %v", ok, err)
	}
	if markStands(ctx, t, s2) {
		t.Fatal("DeleteSettingsWithPrefix over the value's name left its mark")
	}
	// The seal canary stays through both deletes (settingRow fails on a
	// missing row).
	settingRow(t, db2, store.SettingSealCanary)
}
