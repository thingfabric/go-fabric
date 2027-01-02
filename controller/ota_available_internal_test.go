// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/store"
)

// TestOTAAvailableLoadTellsContentFromStore (go-fabric#733): a stored value
// that is not the records' JSON — malformed, of the wrong type, or with a
// time that does not parse — is
// softwareupdate.ErrAvailableUpdatesUnreadable, which the manager drops
// and overwrites; a store that cannot be read is not.
func TestOTAAvailableLoadTellsContentFromStore(t *testing.T) {
	t.Parallel()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(context.Background(), db, nil); err != nil {
		t.Fatal(err)
	}
	st := otaAvailable{st: store.New(db)}
	ctx := context.Background()
	for _, v := range []string{`[{`, `{"fabricIndex":1}`, `[{"fabricIndex":"x"}]`, `[{"checkedAt":"yesterday"}]`} {
		if err := st.st.SetSetting(ctx, store.Setting(otaAvailableKey), v); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Load(ctx); !errors.Is(err, softwareupdate.ErrAvailableUpdatesUnreadable) {
			t.Errorf("Load of %s = %v, want ErrAvailableUpdatesUnreadable", v, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(ctx); err == nil || errors.Is(err, softwareupdate.ErrAvailableUpdatesUnreadable) {
		t.Fatalf("Load from a closed database = %v, want a store error that is not ErrAvailableUpdatesUnreadable", err)
	}
}
