// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A store held for a look at it belongs to the holder until the release, and the
// look tells a whole store from an empty and from a torn one.
func TestAHeldStoreIsLookedAtBeforeItIsOpened(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "matter.db")
	look := func(t *testing.T) (whole, empty bool) {
		t.Helper()
		h, err := hold(path)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Release()
		if other, err := OpenSQLite(path); !errors.Is(err, ErrLocked) {
			if err == nil {
				_ = other.Close()
			}
			t.Fatalf("open beside the holder = %v, want ErrLocked", err)
		}
		db, err := h.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		whole, empty, err = checkStore(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if whole && !empty {
			there, version, due, err := schemaState(ctx, db)
			if err != nil || !there || version != SchemaVersion || due {
				t.Fatalf("schema = %v %d, due %v, %v; want the current one", there, version, due, err)
			}
		}
		return whole, empty
	}

	if there, err := fileExists(path); there || err != nil {
		t.Fatalf("file before the first open = %v, %v", there, err)
	}
	if whole, empty := look(t); !whole || !empty {
		t.Fatalf("no store yet: whole %v, empty %v; want both", whole, empty)
	}

	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if there, err := fileExists(path); !there || err != nil {
		t.Fatalf("file after the first open = %v, %v", there, err)
	}
	if whole, empty := look(t); !whole || empty {
		t.Fatalf("a closed store: whole %v, empty %v; want whole only", whole, empty)
	}

	// Every page behind the first is overwritten, as a copy cut short leaves it.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	copy(raw[4096:], bytes.Repeat([]byte{0xa5}, len(raw)-4096))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if whole, _ := look(t); whole {
		t.Fatal("a torn store is called whole")
	}
}

// The numbers of a store that stays in place rise once for a decision, however often
// the start that made it is repeated, and once more for the next decision.
func TestTheNumbersOfAStoreInPlaceRiseOncePerDecision(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "matter.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if err := New(db).SaveICDCounter(ctx, 7); err != nil {
		t.Fatal(err)
	}
	last := uint32(7)
	for _, step := range []struct {
		decision string
		rises    bool
	}{{"first", true}, {"first", false}, {"second", true}} {
		if err := raiseInPlace(ctx, db, step.decision); err != nil {
			t.Fatal(err)
		}
		now, _, err := New(db).LoadICDCounter(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if rose := now > last; rose != step.rises {
			t.Fatalf("decision %q: counter %d after %d; want a rise: %v", step.decision, now, last, step.rises)
		}
		last = now
		if done, err := restoredFor(ctx, path, step.decision); err != nil || !done {
			t.Fatalf("the store carries %q = %v, %v", step.decision, done, err)
		}
	}
}
