// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package switchserver

import (
	"context"
	"errors"
	"testing"

	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestStorePathsKeepThePressLogic: CurrentPosition is the press logic's —
// a store of it through a promoted path of the embedded server is
// refused, and the position a read answers is the one the server
// reported — and NumberOfPositions is the store's, so a Set of it is the
// range the next position is checked against (issue #768).
func TestStorePathsKeepThePressLogic(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureLatchingSwitch})
	if err != nil {
		t.Fatal(err)
	}
	one := uint8(1)
	for name, store := range map[string]func() error{
		"Set": func() error { return s.Set(context.Background(), swdef.AttrCurrentPosition, one) },
		"SetAttributesFrom": func() error {
			return s.SetAttributesFrom(context.Background(), contract.OriginHostSet, swdef.Patch{CurrentPosition: &one})
		},
		"Tx": func() error {
			tx := s.Begin(context.Background())
			defer tx.Commit()
			return tx.SetAttributes(contract.OriginHostSet, swdef.Patch{CurrentPosition: &one})
		},
	} {
		if err := store(); !errors.Is(err, specserver.ErrNotHeld) {
			t.Errorf("%s of CurrentPosition = %v, want ErrNotHeld", name, err)
		}
	}
	position := func() any {
		v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), swdef.AttrCurrentPosition)
		return v
	}
	if got := position(); got != uint8(0) {
		t.Fatalf("CurrentPosition = %v after refused stores, want 0", got)
	}
	if err := s.SetCurrentPosition(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if got := position(); got != uint8(1) {
		t.Errorf("CurrentPosition = %v after SetCurrentPosition(1), want 1", got)
	}
	if err := s.SetCurrentPosition(context.Background(), 2); !errors.Is(err, ErrPositionOutOfRange) {
		t.Fatalf("SetCurrentPosition(2) with two positions = %v, want ErrPositionOutOfRange", err)
	}
	if err := s.Set(context.Background(), swdef.AttrNumberOfPositions, uint8(3)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentPosition(context.Background(), 2); err != nil {
		t.Errorf("SetCurrentPosition(2) after NumberOfPositions 3 = %v", err)
	}
}

// TestValueIsTheReportedPosition: the promoted Value answers CurrentPosition
// as MatterRead does — the position the server reported, not the store's
// value from New — and every other attribute from the store.
func TestValueIsTheReportedPosition(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureLatchingSwitch})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentPosition(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Value(swdef.AttrCurrentPosition); !ok || v != uint8(1) {
		t.Errorf("Value(CurrentPosition) = %v, %v after SetCurrentPosition(1), want 1", v, ok)
	}
	if v, ok := s.Value(swdef.AttrNumberOfPositions); !ok || v != uint8(2) {
		t.Errorf("Value(NumberOfPositions) = %v, %v, want the stored 2", v, ok)
	}
}
