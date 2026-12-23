// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// secretMark is the mark AdoptSecretSetting keeps for hostSecret.
const secretMark = store.Setting("store.secret_sealed:host.signing_key")

// TestAdoptSecretSettingAdoptsOnce: a host secret a store without a
// sealer kept in clear is adopted by the first AdoptSecretSetting under a
// sealer — sealed, marked and logged — and a clear row written over it
// later is ErrUnseal, adopted no more.
func TestAdoptSecretSettingAdoptsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestDB(t)
	old := store.New(db)
	if err := old.SetSetting(ctx, hostSecret, "host"); err != nil {
		t.Fatal(err)
	}
	// A store that seals nothing reads it as it is and sets no mark.
	if v, ok, err := store.AdoptSecretSetting(ctx, old, hostSecret, nil); err != nil || !ok || v != "host" {
		t.Fatalf("AdoptSecretSetting without a sealer = %q, %v, %v", v, ok, err)
	}
	if _, ok, _ := old.GetSetting(ctx, secretMark); ok {
		t.Fatal("a store without a sealer marked the secret sealed")
	}
	s := sealedOver(t, db)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	if v, ok, err := store.AdoptSecretSetting(ctx, s, hostSecret, logger); err != nil || !ok || v != "host" {
		t.Fatalf("the adoption = %q, %v, %v", v, ok, err)
	}
	if _, sealed := settingRow(t, db, hostSecret.Name()); !sealed {
		t.Fatal("the adoption left the row in clear")
	}
	if v, ok, err := s.GetSetting(ctx, secretMark); err != nil || !ok || v != "1" {
		t.Fatalf("the mark after the adoption = %q, %v, %v", v, ok, err)
	}
	if !strings.Contains(logs.String(), "host.signing_key") {
		t.Errorf("the adoption is not logged:\n%s", logs.String())
	}
	if v, ok, err := store.AdoptSecretSetting(ctx, s, hostSecret, logger); err != nil || !ok || v != "host" {
		t.Fatalf("a read of the sealed secret = %q, %v, %v", v, ok, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE matter_settings SET value = 'chosen', sealed = 0 WHERE key = ?`, hostSecret.Name()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AdoptSecretSetting(ctx, s, hostSecret, logger); !errors.Is(err, store.ErrUnseal) {
		t.Fatalf("a clear row after the adoption = %v, want store.ErrUnseal", err)
	}
	if v, sealed := settingRow(t, db, hostSecret.Name()); sealed || v != "chosen" {
		t.Fatalf("a refused clear row was rewritten: %q, sealed %v", v, sealed)
	}
}

// TestAdoptSecretSettingMarksASealedRow: a secret a sealed store wrote is
// marked on its first read, so a clear row written over it afterwards is
// never adopted; a sealed row that does not open keeps its error and
// writes nothing.
func TestAdoptSecretSettingMarksASealedRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestDB(t)
	s := sealedOver(t, db)
	if err := s.SetSetting(ctx, hostSecret, "sealed"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := store.AdoptSecretSetting(ctx, s, hostSecret, slog.New(slog.DiscardHandler)); err != nil || !ok || v != "sealed" {
		t.Fatalf("the first read = %q, %v, %v", v, ok, err)
	}
	if _, ok, err := s.GetSetting(ctx, secretMark); err != nil || !ok {
		t.Fatalf("the mark after the first read of a sealed row: %v, %v", ok, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE matter_settings SET value = 'chosen', sealed = 0 WHERE key = ?`, hostSecret.Name()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AdoptSecretSetting(ctx, s, hostSecret, slog.New(slog.DiscardHandler)); !errors.Is(err, store.ErrUnseal) {
		t.Fatalf("a clear row over a marked secret = %v, want store.ErrUnseal", err)
	}

	other := openTestDB(t)
	foreign := sealedOver(t, other)
	if err := foreign.SetSetting(ctx, hostSecret, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.ExecContext(ctx, `UPDATE matter_settings SET value = 'garbage' WHERE key = ?`, hostSecret.Name()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AdoptSecretSetting(ctx, foreign, hostSecret, slog.New(slog.DiscardHandler)); !errors.Is(err, store.ErrUnseal) {
		t.Fatalf("a sealed row that does not open = %v, want store.ErrUnseal", err)
	}
	if v, sealed := settingRow(t, other, hostSecret.Name()); !sealed || v != "garbage" {
		t.Fatalf("a sealed row that does not open was rewritten: %q, sealed %v", v, sealed)
	}
	if _, ok, _ := foreign.GetSetting(ctx, secretMark); ok {
		t.Fatal("a sealed row that does not open was marked")
	}
}

// TestAdoptSecretSettingOverMemstore: a memory store seals nothing; the
// read is a plain read, no mark is written.
func TestAdoptSecretSettingOverMemstore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := memstore.New()
	if v, ok, err := store.AdoptSecretSetting(ctx, m, hostSecret, nil); err != nil || ok || v != "" {
		t.Fatalf("an absent secret = %q, %v, %v", v, ok, err)
	}
	if err := m.SetSetting(ctx, hostSecret, "m"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := store.AdoptSecretSetting(ctx, m, hostSecret, nil); err != nil || !ok || v != "m" {
		t.Fatalf("a kept secret = %q, %v, %v", v, ok, err)
	}
	if _, ok, _ := m.GetSetting(ctx, secretMark); ok {
		t.Fatal("a memory store's secret was marked sealed")
	}
}
