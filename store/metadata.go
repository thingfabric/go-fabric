// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
)

// metadataKey is the KV key for the monotonically-advancing fabric-index
// counter. Mirrors matter.js FabricManager.ts #nextFabricIndex.
const metadataKeyNextFabricIndex = "next_fabric_index"

// getNextFabricIndexFromMetadata reads the persisted next_fabric_index
// counter from matter_metadata, or returns 1 as the default when the
// table/row is absent (supports databases migrated before migration 013).
func getNextFabricIndexFromMetadata(ctx context.Context, tx *sql.Tx) (datatype.FabricIndex, error) {
	row := tx.QueryRowContext(ctx, `SELECT value FROM matter_metadata WHERE key = ?`, metadataKeyNextFabricIndex)
	var v int64
	if err := row.Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 1, nil
		}
		return 0, fmt.Errorf("store: read next_fabric_index: %w", err)
	}
	if v < 1 || v > 254 {
		return 0, fmt.Errorf("%w: %d", errFabricCounterRange, v)
	}
	return datatype.FabricIndex(v), nil //nolint:gosec // bounded by range check above; see #20
}

// errFabricCounterRange is a next_fabric_index row that names no index.
var errFabricCounterRange = errors.New("store: next_fabric_index out of range")

// bumpNextFabricIndex advances the next_fabric_index counter to the next
// free slot, wrapping 255→1, and persists the result in
// matter_metadata. A counter out of range starts again past added, the
// index just allocated: left as it was, every later AddFabric would take the
// lowest free index, one just removed included. The table row must already exist (inserted by
// migration 013).
//
// A failing update is skipped: the fabric insert stands, and the next
// AddFabric skips occupied slots from whatever the counter holds. (The
// table itself cannot be absent here: AddFabric's first statement writes
// it, review II, R2-P7-sec-03.)
func bumpNextFabricIndex(ctx context.Context, tx *sql.Tx, added datatype.FabricIndex, occupied []datatype.FabricIndex) error {
	// Build lookup set of occupied indices.
	occupiedSet := make(map[datatype.FabricIndex]struct{}, len(occupied))
	for _, idx := range occupied {
		occupiedSet[idx] = struct{}{}
	}

	current, err := getNextFabricIndexFromMetadata(ctx, tx)
	if errors.Is(err, errFabricCounterRange) {
		current, err = added, nil
	}
	if err != nil {
		return err
	}

	// Advance past the just-used slot + find the next free one,
	// wrapping at 255→1. Stop after a full cycle to detect full table.
	next := current
	for range 254 {
		// Advance.
		if next == 254 {
			next = 1
		} else {
			next++
		}
		if _, taken := occupiedSet[next]; !taken {
			break
		}
	}

	// If we wrapped all the way around, fall back — caller already
	// checked capacity.
	if _, taken := occupiedSet[next]; taken {
		// Table full; do not update the counter. AddFabric's capacity
		// check will have already returned ErrFabricExhausted.
		return nil
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO matter_metadata (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metadataKeyNextFabricIndex, int64(next),
	); err != nil {
		// Best-effort, as AddFabric's caller of it states.
		return nil //nolint:nilerr // intentional: the counter is advisory
	}
	return nil
}
