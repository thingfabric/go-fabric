// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/ordered"
)

// entryWrites are the saves of a node's own entries: its settings, its record,
// its ICD registration. Each writes the whole entry, so the newest one is what the
// store owes. One the store refused is made again by the next save of the entry,
// by a timer — also for a node that is stopped, since a disabled node whose mark
// was refused would be enabled after a restart — and with the store's final flush.
type entryWrites struct {
	writes *storeWrites
	clock  clock.Clock
	log    *slog.Logger

	// mu guards what follows.
	mu      sync.Mutex
	entries ordered.Map[string, *entryWrite]
	timer   clock.Timer
	wait    time.Duration
	// over: the node is closed or its rows are erased; no save is made again.
	over bool
}

// The names of the entries in the log.
const (
	settingsEntry = "settings"
	recordEntry   = "record"
	icdEntry      = "icd registration"
)

// entryWrite is the newest save of an entry.
type entryWrite struct {
	write func(io context.Context) error
	last  *storeWrite
	// refused is set once the store refused it.
	refused bool
}

// save adds write, the whole entry name, as the newest. The caller holds the
// node's lock.
func (e *entryWrites) save(name string, write func(io context.Context) error) *storeWrite {
	e.mu.Lock()
	defer e.mu.Unlock()
	w := &entryWrite{write: write}
	e.entries.Set(name, w)
	return e.addLocked(name, w)
}

// unsaved is the save of the entry name that has not succeeded: the one under way,
// or the refused one, which it makes again. nil: the store has the entry as the
// node does.
func (e *entryWrites) unsaved(name string) *storeWrite {
	e.mu.Lock()
	defer e.mu.Unlock()
	w, ok := e.entries.Get(name)
	switch {
	case !ok:
		return nil
	case w.refused:
		return e.addLocked(name, w)
	}
	return w.last
}

// drop makes the newest save of the entry name once at most: it is not made
// again when the store refuses, or refused, it. The caller saves the entry
// anew, or erases the node.
func (e *entryWrites) drop(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.entries.Delete(name)
}

// addLocked adds w, the newest save of name. The caller holds mu.
func (e *entryWrites) addLocked(name string, w *entryWrite) *storeWrite {
	w.refused = false
	w.last = e.writes.add(func(io context.Context) error {
		err := w.write(io)
		e.mu.Lock()
		defer e.mu.Unlock()
		if newest, _ := e.entries.Get(name); newest != w {
			return err // the newer one is queued behind
		}
		if err == nil {
			e.entries.Delete(name)
			e.wait = 0
			return nil
		}
		w.refused = true
		e.armLocked() //nolint:contextcheck // the next attempt runs on its own, under the store's context
		return err
	})
	return w.last
}

// armLocked arms the timer of the next attempt. The caller holds mu.
func (e *entryWrites) armLocked() {
	if e.timer != nil || e.over {
		return
	}
	e.wait = min(max(2*e.wait, storeRetryFirst), storeRetryMost)
	e.timer = e.clock.AfterFunc(e.wait, func() {
		e.mu.Lock()
		e.timer = nil
		e.mu.Unlock()
		e.again()
		_ = e.writes.drain(context.Background())
	})
}

// again adds the refused saves once more.
func (e *entryWrites) again() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.over {
		return
	}
	for name, w := range e.entries.All() {
		if w.refused {
			e.writes.then(e.addLocked(name, w), func(err error) {
				e.log.Warn("matter.controller.client.store_write_failed", slog.String("what", name), slog.Any("err", err))
			})
		}
	}
}

// end makes no save again from here on.
func (e *entryWrites) end() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.over = true
	e.entries.Clear()
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
}
