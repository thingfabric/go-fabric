// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"database/sql"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/store"
)

// resealSealer is an AES-GCM sealer under a key of 32 bytes b.
func resealSealer(t *testing.T, b byte) store.Sealer {
	t.Helper()
	s, err := store.NewAESGCMSealer(bytes.Repeat([]byte{b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// copyUpgradeFixture is the path of a copy of the fixture's database, as
// the release wrote it.
func (fx upgradeFixture) copyUpgradeFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controller.db")
	if err := os.WriteFile(path, gunzip(t, filepath.Join(upgradeFixtureDir, fx.name+".db.gz")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// resealFile runs controller.Reseal on the file at path.
func resealFile(t *testing.T, path string, old, next store.Sealer) error {
	t.Helper()
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	return controller.Reseal(t.Context(), db, old, next)
}

// upgradeFixtures are the fixtures that have (sealed) or have not a sealer.
func upgradeFixtures(t *testing.T, sealed bool) []upgradeFixture {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(upgradeFixtureDir, "*.db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	var out []upgradeFixture
	for _, file := range files {
		if fx := loadUpgradeFixture(t, strings.TrimSuffix(filepath.Base(file), ".db.gz")); (len(fx.keys.SealerKey) != 0) == sealed {
			out = append(out, fx)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no fixtures with sealed = %v", sealed)
	}
	return out
}

// TestResealOfAReleasedDatabase: a key rotation that is the first thing an
// updated host does with the database of an earlier release. Reseal applies
// the schemas itself, and a controller under the new key has everything the
// release stored. Under another old key it fails, and the controller under
// the right one has everything still.
func TestResealOfAReleasedDatabase(t *testing.T) {
	t.Parallel()
	for _, fx := range upgradeFixtures(t, true) {
		t.Run(fx.name, func(t *testing.T) {
			t.Parallel()
			old, next := fx.sealer(t), resealSealer(t, 9)
			last := big.NewInt(fx.exp.NextCertificate - 1)

			refused := fx.copyUpgradeFixture(t)
			if err := resealFile(t, refused, resealSealer(t, 8), next); !errors.Is(err, controller.ErrUnseal) {
				t.Errorf("Reseal from another key = %v, want ErrUnseal", err)
			}
			fx.holdsInController(t, refused, old, last)

			path := fx.copyUpgradeFixture(t)
			if err := resealFile(t, path, old, next); err != nil {
				t.Fatalf("Reseal: %v", err)
			}
			db, err := controller.OpenDB(path)
			if err != nil {
				t.Fatal(err)
			}
			_, stale := store.NewSealed(t.Context(), db, old)
			_, staleRegistry := sqlstore.NewSealed(t.Context(), db, old)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(stale, store.ErrUnseal) || !errors.Is(staleRegistry, store.ErrUnseal) {
				t.Errorf("the stores open under the old key: %v, %v", stale, staleRegistry)
			}
			fx.holdsInController(t, path, next, last)
			fx.holdsImages(t, path, next)
		})
	}
}

// TestResealOfAReleasedClearDatabase: a database no sealer ever wrote has its
// secrets in clear after the schemas as well. Reseal refuses it and changes no
// secret; the first New with a Sealer seals it.
func TestResealOfAReleasedClearDatabase(t *testing.T) {
	t.Parallel()
	for _, fx := range upgradeFixtures(t, false) {
		t.Run(fx.name, func(t *testing.T) {
			t.Parallel()
			if fx.name == afterOlderRelease {
				t.Skip("its nodes are TestUpgradeAfterAnOlderRelease's")
			}
			path := fx.copyUpgradeFixture(t)
			if err := resealFile(t, path, resealSealer(t, 8), resealSealer(t, 9)); !errors.Is(err, controller.ErrUnseal) {
				t.Fatalf("Reseal of a database in clear = %v, want ErrUnseal", err)
			}
			fx.holdsInController(t, path, nil, big.NewInt(fx.exp.NextCertificate-1))
		})
	}
}

// TestResealAfterAnUnfinishedSealing: a first New with a Sealer that ended
// after store's half leaves the registry's secrets in clear beside a sealed
// store. Reseal refuses that database; New under the same key finishes the
// sealing, and Reseal moves it.
func TestResealAfterAnUnfinishedSealing(t *testing.T) {
	t.Parallel()
	fx := loadUpgradeFixture(t, "v0.36.1-clear")
	path, old, next := fx.copyUpgradeFixture(t), resealSealer(t, 8), resealSealer(t, 9)
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyAll(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NewSealed(t.Context(), db, old); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := resealFile(t, path, old, next); !errors.Is(err, controller.ErrUnseal) {
		t.Fatalf("Reseal = %v, want ErrUnseal", err)
	}
	last := fx.holdsInController(t, path, old, big.NewInt(fx.exp.NextCertificate-1))
	if err := resealFile(t, path, old, next); err != nil {
		t.Fatalf("Reseal after New under the old key: %v", err)
	}
	fx.holdsInController(t, path, next, last)
}

// TestResealBesideASettingThatBecameASecret: a setting a host kept in clear in
// a sealed database, and declares a secret since, does not stop Reseal and is
// adopted under the new key.
func TestResealBesideASettingThatBecameASecret(t *testing.T) {
	t.Parallel()
	fx := loadUpgradeFixture(t, "v0.23.0-sealed")
	path, next := fx.copyUpgradeFixture(t), resealSealer(t, 9)
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO matter_settings (key, value, sealed) VALUES ('host.token', 'made for the test', 0)`); err != nil {
		t.Fatal(err)
	}
	if err := controller.Reseal(t.Context(), db, fx.sealer(t), next); err != nil {
		t.Fatalf("Reseal: %v", err)
	}
	st, err := store.NewSealed(t.Context(), db, next)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, err := store.AdoptSecretSetting(t.Context(), st, store.SecretSetting("host.token"), nil); err != nil || !ok || v != "made for the test" {
		t.Errorf("the adopted setting = %q, %v, %v", v, ok, err)
	}
	var sealed bool
	if err := db.QueryRowContext(t.Context(), `SELECT sealed FROM matter_settings WHERE key = 'host.token'`).Scan(&sealed); err != nil || !sealed {
		t.Errorf("the adopted setting is sealed: %v, %v", sealed, err)
	}
}

// TestResealMakesNoStore: Reseal of a database that holds none, such as the
// file a mistyped path created, is refused and leaves it empty.
func TestResealMakesNoStore(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "other.db")
	if err := resealFile(t, path, resealSealer(t, 8), resealSealer(t, 9)); !errors.Is(err, store.ErrNoStore) {
		t.Errorf("Reseal of an empty database = %v, want store.ErrNoStore", err)
	}
	if n := countTables(t, path); n != 0 {
		t.Errorf("the refused Reseal made %d tables", n)
	}
}

// TestResealLeavesANewerDatabase: a database a newer release wrote, in either
// of its schemas, is refused with no change.
func TestResealLeavesANewerDatabase(t *testing.T) {
	t.Parallel()
	fx := loadUpgradeFixture(t, "v0.23.0-sealed")
	for name, stamp := range map[string]string{
		"store":    `INSERT OR REPLACE INTO matter_metadata (key, value) VALUES ('store.schema_version', 9999)`,
		"registry": `INSERT OR REPLACE INTO matter_client_metadata (key, value) VALUES ('sqlstore.schema_version', 9999)`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := fx.copyUpgradeFixture(t)
			db, err := controller.OpenDB(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.ExecContext(t.Context(), stamp); err != nil {
				t.Fatal(err)
			}
			before := dumpDatabase(t.Context(), t, db)
			if err := controller.Reseal(t.Context(), db, fx.sealer(t), resealSealer(t, 9)); !errors.Is(err, store.ErrSchemaNewer) {
				t.Errorf("Reseal = %v, want store.ErrSchemaNewer", err)
			}
			if after := dumpDatabase(t.Context(), t, db); after != before {
				t.Errorf("the refused Reseal changed the database: %s", firstDifference(after, before))
			}
		})
	}
}

func countTables(t *testing.T, path string) (n int) {
	t.Helper()
	var db *sql.DB
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sqlite_master`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
