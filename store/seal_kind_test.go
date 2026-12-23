// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// settingRow is a matter_settings row as the file holds it.
func settingRow(t *testing.T, db *sql.DB, key string) (value string, sealed bool) {
	t.Helper()
	if err := db.QueryRowContext(t.Context(), `SELECT value, sealed FROM matter_settings WHERE key = ?`, key).Scan(&value, &sealed); err != nil {
		t.Fatalf("row %s: %v", key, err)
	}
	return value, sealed
}

// hostSecret is a key a host declares a secret: the store knows it only
// by its kind (#50).
const hostSecret store.SecretSetting = "host.signing_key"

// TestHostSecretSettingIsSealed (#50): a host's SecretSetting is sealed by
// a sealed store as the module's are — the row sealed, the value not in
// it — read back opened, refused to a store without the sealer, and kept
// as it is by a store without one on a database no sealer marked.
func TestHostSecretSettingIsSealed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestDB(t)
	s := sealedOver(t, db)
	const secret = "host-secret-value"
	if err := s.SetSetting(ctx, hostSecret, secret); err != nil {
		t.Fatal(err)
	}
	if v, sealed := settingRow(t, db, hostSecret.Name()); !sealed || v == secret {
		t.Fatalf("the host secret's row = %q, sealed %v; want sealed", v, sealed)
	}
	if v, ok, err := s.GetSetting(ctx, hostSecret); err != nil || !ok || v != secret {
		t.Fatalf("GetSetting of the host secret = %q, %v, %v", v, ok, err)
	}
	if _, _, err := store.New(db).GetSetting(ctx, hostSecret); !errors.Is(err, store.ErrNoSealer) {
		t.Fatalf("a store without the sealer reads the host secret: %v; want ErrNoSealer", err)
	}
	if err := store.New(db).SetSetting(ctx, store.SecretSetting("host.other"), "x"); !errors.Is(err, store.ErrNoSealer) {
		t.Fatalf("a store without the sealer writes a host secret into a sealed database: %v; want ErrNoSealer", err)
	}

	clearDB := openTestDB(t)
	plain := store.New(clearDB)
	if err := plain.SetSetting(ctx, hostSecret, secret); err != nil {
		t.Fatal(err)
	}
	if v, sealed := settingRow(t, clearDB, hostSecret.Name()); sealed || v != secret {
		t.Fatalf("without a sealer the row = %q, sealed %v; want the value in clear", v, sealed)
	}
	if v, ok, err := plain.GetSetting(ctx, hostSecret); err != nil || !ok || v != secret {
		t.Fatalf("GetSetting without a sealer = %q, %v, %v", v, ok, err)
	}
}

// TestSettingRowIsTheTruth (#50, A-E14b): a sealed row read through a
// Setting is ErrSettingKind and never returned; a Setting written over it
// — alone, in a SetSettings or a CreateSetting — is refused with nothing
// changed; a SecretSetting a store without the sealer writes over it is
// ErrNoSealer. The AAD still binds the key: a sealed value moved to
// another key does not open.
func TestSettingRowIsTheTruth(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestDB(t)
	s := sealedOver(t, db)
	if err := s.SetSetting(ctx, hostSecret, "kept"); err != nil {
		t.Fatal(err)
	}
	before, _ := settingRow(t, db, hostSecret.Name())
	asPlain := store.Setting(hostSecret)
	if v, _, err := s.GetSetting(ctx, asPlain); !errors.Is(err, store.ErrSettingKind) || v != "" {
		t.Fatalf("a sealed row read through a Setting = %q, %v; want ErrSettingKind", v, err)
	}
	for name, err := range map[string]error{
		"SetSetting":  s.SetSetting(ctx, asPlain, "clear"),
		"SetSettings": s.SetSettings(ctx, map[store.SettingKey]string{asPlain: "clear", store.Setting("beside"): "v"}),
	} {
		if !errors.Is(err, store.ErrSettingKind) {
			t.Errorf("%s of a Setting over a sealed row = %v; want ErrSettingKind", name, err)
		}
	}
	if _, _, err := s.CreateSetting(ctx, asPlain, "clear"); !errors.Is(err, store.ErrSettingKind) {
		t.Errorf("CreateSetting of a Setting over a sealed row = %v; want ErrSettingKind", err)
	}
	if err := store.New(db).SetSetting(ctx, hostSecret, "clear"); !errors.Is(err, store.ErrNoSealer) {
		t.Errorf("a store without the sealer writes over a sealed row: %v; want ErrNoSealer", err)
	}
	if after, sealed := settingRow(t, db, hostSecret.Name()); after != before || !sealed {
		t.Fatalf("the sealed row changed: %q sealed %v, was %q", after, sealed, before)
	}
	if _, ok, err := s.GetSetting(ctx, store.Setting("beside")); err != nil || ok {
		t.Fatalf("the refused SetSettings wrote its other key: ok=%v err=%v", ok, err)
	}
	if v, ok, err := s.GetSetting(ctx, hostSecret); err != nil || !ok || v != "kept" {
		t.Fatalf("the secret after the refusals = %q, %v, %v; want kept", v, ok, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO matter_settings (key, value, sealed) VALUES ('host.moved', ?, 1)`, before); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetSetting(ctx, store.SecretSetting("host.moved")); !errors.Is(err, store.ErrUnseal) {
		t.Fatalf("a sealed value moved to another key = %v; want ErrUnseal", err)
	}
}

// TestSealingAnOldDatabaseWithClearSecrets (#50): a database a store
// without a sealer wrote — a secret the store once sealed by name and a
// host's secret, both in clear — opens under NewSealed: the first is
// sealed by the upgrade step, the host's stays in clear and a
// SecretSetting read of it is ErrUnseal, until its owner reads it as the
// Setting it was and writes it back as the SecretSetting it is
// (store.AdoptSecretSetting does it once).
func TestSealingAnOldDatabaseWithClearSecrets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestDB(t)
	old := store.New(db)
	const wifi = store.SecretSetting("netcomm.wifi.networks")
	if err := old.SetSetting(ctx, wifi, `[{"ssid":"home"}]`); err != nil {
		t.Fatal(err)
	}
	if err := old.SetSetting(ctx, hostSecret, "host"); err != nil {
		t.Fatal(err)
	}
	s := sealedOver(t, db)
	if _, sealed := settingRow(t, db, wifi.Name()); !sealed {
		t.Fatal("the upgrade step left the Wi-Fi networks in clear")
	}
	if v, ok, err := s.GetSetting(ctx, wifi); err != nil || !ok || v != `[{"ssid":"home"}]` {
		t.Fatalf("the Wi-Fi networks after the upgrade = %q, %v, %v", v, ok, err)
	}
	if _, sealed := settingRow(t, db, hostSecret.Name()); sealed {
		t.Fatal("the store sealed a key it does not know as a secret")
	}
	if _, _, err := s.GetSetting(ctx, hostSecret); !errors.Is(err, store.ErrUnseal) {
		t.Fatalf("a host secret in clear under a sealer = %v; want ErrUnseal", err)
	}
	v, ok, err := s.GetSetting(ctx, store.Setting(hostSecret))
	if err != nil || !ok || v != "host" {
		t.Fatalf("the host's upgrade read = %q, %v, %v", v, ok, err)
	}
	if err := s.SetSetting(ctx, hostSecret, v); err != nil {
		t.Fatal(err)
	}
	if _, sealed := settingRow(t, db, hostSecret.Name()); !sealed {
		t.Fatal("the host's upgrade write left the row in clear")
	}
	if v, ok, err := s.GetSetting(ctx, hostSecret); err != nil || !ok || v != "host" {
		t.Fatalf("the host secret after its upgrade = %q, %v, %v", v, ok, err)
	}
}

// TestCreateSettingSealsASecret: a sealed store's CreateSetting seals a
// SecretSetting it creates and opens the one it finds.
func TestCreateSettingSealsASecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestDB(t)
	s := sealedOver(t, db)
	if v, created, err := s.CreateSetting(ctx, hostSecret, "first"); err != nil || !created || v != "first" {
		t.Fatalf("CreateSetting = %q, %v, %v", v, created, err)
	}
	if v, sealed := settingRow(t, db, hostSecret.Name()); !sealed || v == "first" {
		t.Fatalf("the created row = %q, sealed %v; want sealed", v, sealed)
	}
	if v, created, err := s.CreateSetting(ctx, hostSecret, "second"); err != nil || created || v != "first" {
		t.Fatalf("CreateSetting of a held secret = %q, %v, %v; want first, false", v, created, err)
	}
	if _, _, err := s.CreateSetting(ctx, store.Setting("store.seal_canary"), "x"); err == nil {
		t.Fatal("CreateSetting of the seal canary's key succeeded")
	}
}
