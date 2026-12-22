// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"context"
	"log/slog"
)

// kept is a set of the manager's that a host's store keeps over a restart: the
// consents, the updates found. The store is written with the whole set after each
// change of it, off the manager's lock.
//
// Its lock is the manager's (m.mu), but for attempted, which the lock of the saves
// guards (m.saveMu). m.saveMu is taken before m.mu, never with it held.
type kept[T any] struct {
	m *Manager
	// name names the set in the log.
	name string
	// save writes the set to the store; nil keeps the set in memory.
	save func(ctx context.Context, set []T) error
	// set is what the manager holds now, in the store's order.
	set func() []T
	// dirty marks a change no save has taken yet. loaded is set once the stored
	// set was read: nothing is saved before, so the stored set is not overwritten
	// unread.
	dirty, loaded bool
	// seq numbers the snapshots, attempted is the newest a save was tried for: an
	// older one never overwrites it.
	seq, attempted uint64
}

// takeSaveLocked takes a snapshot of a changed set and returns the save of it, for
// the caller to run once m.mu is released; nil when there is nothing to save.
// m.mu is held.
func (k *kept[T]) takeSaveLocked() func() {
	if !k.dirty || !k.loaded || k.save == nil || k.m.closed {
		return nil
	}
	k.dirty = false
	k.seq++
	seq, snapshot := k.seq, k.set()
	k.m.saves.Add(1)
	return func() { k.saveSnapshot(seq, snapshot) }
}

// saveSnapshot saves the snapshot seq unless a newer one was tried already. A
// failed save leaves the set changed while seq is the newest snapshot; a newer one
// carries the change and is saved on its own. Called without m.mu.
func (k *kept[T]) saveSnapshot(seq uint64, snapshot []T) {
	m := k.m
	defer m.saves.Done()
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if seq <= k.attempted {
		return
	}
	k.attempted = seq
	if err := k.save(m.saveCtx, snapshot); err != nil {
		m.log.Warn("ota.manager."+k.name+"_save_failed", slog.Int("count", len(snapshot)), slog.Any("err", err))
		m.mu.Lock()
		if seq == k.seq {
			k.dirty = true
		}
		m.mu.Unlock()
	}
}
