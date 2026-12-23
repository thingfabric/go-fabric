// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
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
	if err := s.SetSetting(ctx, store.SecretSetting(secretMark.Name()), "x"); err == nil {
		t.Error("SetSetting of the mark as a SecretSetting succeeded")
	}
	for _, reserved := range []string{secretMark.Name(), store.SettingSealCanary} {
		if _, _, err := store.AdoptSecretSetting(ctx, s, store.SecretSetting(reserved), slog.New(slog.DiscardHandler)); err == nil {
			t.Errorf("AdoptSecretSetting of the reserved %q succeeded", reserved)
		}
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
	s, db := adoptedSealed(t)
	if err := s.DeleteSettingsWithPrefix(ctx, "store."); err != nil {
		t.Fatal(err)
	}
	if !markStands(ctx, t, s) {
		t.Fatal("DeleteSettingsWithPrefix(store.) removed the mark of a value that stays")
	}
	// The seal canary stays through the delete under "store." (settingRow
	// fails on a missing row).
	settingRow(t, db, store.SettingSealCanary)
	if err := s.DeleteSettings(ctx, hostSecret); err != nil {
		t.Fatal(err)
	}
	if markStands(ctx, t, s) {
		t.Fatal("DeleteSettings of the value left its mark")
	}

	s2, _ := adoptedSealed(t)
	if err := s2.DeleteSettingsWithPrefix(ctx, "host."); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s2.GetSetting(ctx, hostSecret); err != nil || ok {
		t.Fatalf("the value after DeleteSettingsWithPrefix(host.): %v, %v", ok, err)
	}
	if markStands(ctx, t, s2) {
		t.Fatal("DeleteSettingsWithPrefix over the value's name left its mark")
	}
}

// TestSealedMarkResetAdoptsAgain pins the factory reset (fact note PR D
// follow-up, Nachtrag 3, question 4): DeleteSettings of the value takes
// its mark, so a clear value written afterwards is a fresh database's and
// is adopted once more — the state the port holder could reach by writing
// the value sealed; a writer of the file alone cannot delete it.
func TestSealedMarkResetAdoptsAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, db := adoptedSealed(t)
	if err := s.DeleteSettings(ctx, hostSecret); err != nil {
		t.Fatal(err)
	}
	if err := store.New(db).SetSetting(ctx, store.Setting(hostSecret.Name()), "clear"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := store.AdoptSecretSetting(ctx, s, hostSecret, slog.New(slog.DiscardHandler)); err != nil || !ok || v != "clear" {
		t.Fatalf("the adoption after the reset = %q, %v, %v; want clear, true, nil", v, ok, err)
	}
	if _, sealed := settingRow(t, db, hostSecret.Name()); !sealed || !markStands(ctx, t, s) {
		t.Fatal("the value adopted after the reset is not sealed and marked")
	}
}

// TestAdoptSecretConcurrentAdoptionsWait (Nachtrag 3, M1): adoptions of
// one clear value over one database at once, beside unrelated writes, all
// succeed — the transaction takes the write lock before it reads, so none
// fails with SQLITE_BUSY — and the row ends sealed and marked, adopted
// once.
func TestAdoptSecretConcurrentAdoptionsWait(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for round := range 10 {
		db := openTestDB(t)
		if err := store.New(db).SetSetting(ctx, store.Setting(hostSecret.Name()), "clear"); err != nil {
			t.Fatal(err)
		}
		const n = 4
		errs := make(chan error, 2*n)
		var wg sync.WaitGroup
		for i := range n {
			s := sealedOver(t, db)
			wg.Go(func() {
				v, ok, err := store.AdoptSecretSetting(ctx, s, hostSecret, slog.New(slog.DiscardHandler))
				if err == nil && (!ok || v != "clear") {
					err = fmt.Errorf("adoption = %q, %v", v, ok)
				}
				errs <- err
			})
			wg.Go(func() { errs <- s.SetSetting(ctx, store.Setting(fmt.Sprintf("host.other.%d", i)), "v") })
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if _, sealed := settingRow(t, db, hostSecret.Name()); !sealed {
			t.Fatalf("round %d: the row is not sealed", round)
		}
	}
}
