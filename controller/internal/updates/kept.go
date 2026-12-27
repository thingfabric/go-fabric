// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// A store that failed is tried again after storeRetryFirst, then after twice the
// time before, storeRetryMost at the longest.
const (
	storeRetryFirst = time.Minute
	storeRetryMost  = time.Hour
)

// kept is a set of the manager's that a host's store keeps over a restart: the
// consents, the updates found. The store is read as the manager starts and written
// with the whole set after each change of it, off the manager's lock. A store that
// fails is tried again: by the next change of the manager's state, by a timer, and
// a last time as the manager closes.
//
// Its lock is the manager's (m.mu), but for attempted, which the lock of the saves
// guards (m.saveMu). m.saveMu is taken before m.mu, never with it held, and readMu
// before both.
type kept[T any] struct {
	m *Manager
	// name names the set in the log.
	name string
	// save writes the set to the store; nil keeps the set in memory.
	save func(ctx context.Context, set []T) error
	// set is what the manager holds now, in the store's order.
	set func() []T
	// read reads the stored set and takes it over; it ends in readLocked or
	// failedLocked. Called without m.mu.
	read func()
	// readMu lets one attempt at a time read the store: the retry's and Close's may
	// meet. A read writes the set back that it found, and an older one would undo
	// what was saved after the newer.
	readMu sync.Mutex
	// report, when set, tells the host that the store failed, once, and with nil that
	// it works again. m.mu is held.
	report func(err error)

	// dirty marks a change no save has taken yet. loaded is set once the stored set
	// is the manager's: no change is saved before, so what is stored is not
	// overwritten unread.
	dirty, loaded bool
	// seq numbers the snapshots, attempted is the newest a save was tried for: an
	// older one never overwrites it.
	seq, attempted uint64

	// err is the store's last error, nil while it works; retry the timer of the
	// next attempt, and wait how long it was set for.
	err   error
	retry clock.Timer
	wait  time.Duration
}

// errClosedBeforeSave is the store's error for a change Close overtook.
var errClosedBeforeSave = errors.New("updates: the manager closed before the change was saved")

// readLocked notes that the stored set is the manager's now. m.mu is held.
func (k *kept[T]) readLocked() {
	k.loaded = true
	k.worksLocked()
}

// worksLocked notes that the store works. m.mu is held.
func (k *kept[T]) worksLocked() {
	if k.err != nil && k.report != nil {
		k.report(nil)
	}
	k.err, k.wait = nil, 0
	k.stopLocked()
}

// stopLocked stops the retry. m.mu is held.
func (k *kept[T]) stopLocked() {
	if k.retry != nil {
		k.retry.Stop()
		k.retry = nil
	}
}

// failedLocked notes that the store failed and sets the retry. m.mu is held.
func (k *kept[T]) failedLocked(err error) {
	if k.err == nil && k.report != nil {
		k.report(err)
	}
	k.err = err
	if k.retry != nil || k.m.closed {
		return
	}
	k.wait = min(max(2*k.wait, storeRetryFirst), storeRetryMost)
	k.retry = k.m.clock.AfterFunc(k.wait, func() {
		k.m.goWork(func() {
			k.m.mu.Lock()
			k.retry = nil
			k.m.mu.Unlock()
			k.tryAgain()
		})
	})
}

// tryAgain reads the store, or saves the change it refused. An attempt under way is
// waited for, and what it read is not read again. Called without m.mu.
func (k *kept[T]) tryAgain() {
	k.readMu.Lock()
	defer k.readMu.Unlock()
	k.m.mu.Lock()
	failing, loaded := k.err != nil && !k.m.closed, k.loaded
	k.m.unlock() // saves what is dirty
	if failing && !loaded {
		k.read()
	}
}

// notStored is the store's error while it does not have what the manager holds, nil
// once it does. It waits for the saves under way. Called without m.mu.
func (k *kept[T]) notStored() error {
	m := k.m
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k.attempted < k.seq {
		m.mu.Unlock()
		m.saved.Wait()
		m.mu.Lock()
	}
	switch {
	case k.save == nil || k.loaded && !k.dirty:
		return nil
	case k.err == nil && m.closed:
		return errClosedBeforeSave
	}
	return k.err
}

// takeSaveLocked takes a snapshot of a changed set and returns the save of it, for
// the caller to run once m.mu is released; nil when there is nothing to save.
// m.mu is held.
func (k *kept[T]) takeSaveLocked() func() {
	if k.m.closed {
		return nil // saveLast has what is left
	}
	return k.snapshotLocked()
}

// carrierLocked is the number of the snapshot that carries what is marked changed
// now, 0 with nothing marked: whoever takes the next one takes this change with it.
// m.mu is held.
func (k *kept[T]) carrierLocked() uint64 {
	if !k.dirty {
		return 0
	}
	return k.seq + 1
}

// awaitTried waits until a save of the snapshot seq, or of a newer one, was tried and
// has returned. An operation that took a snapshot saves it without waiting for one of
// the same set, so the wait ends. Called without m.mu.
func (k *kept[T]) awaitTried(seq uint64) {
	k.m.saveMu.Lock()
	defer k.m.saveMu.Unlock()
	for k.attempted < seq {
		k.m.saved.Wait()
	}
}

// saveLast saves what no save has stored as the manager closed: the change a save
// under way then was refused, and one that came as Close began. Nothing changes the
// set any more. Called without m.mu.
func (k *kept[T]) saveLast() {
	k.m.mu.Lock()
	save := k.snapshotLocked()
	k.m.mu.Unlock()
	if save != nil {
		save()
	}
}

// snapshotLocked is takeSaveLocked for a closed manager too. m.mu is held.
func (k *kept[T]) snapshotLocked() func() {
	if !k.dirty || !k.loaded || k.save == nil {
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
	m.saved.Broadcast()
	err := k.save(m.saveCtx, snapshot)
	if err != nil {
		m.log.Warn("ota.manager."+k.name+"_save_failed", slog.Int("count", len(snapshot)), slog.Any("err", err))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err == nil:
		k.worksLocked()
	case seq == k.seq:
		k.dirty = true
		k.failedLocked(err)
	}
	m.emitEventsLocked()
}
