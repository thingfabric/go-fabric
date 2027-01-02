// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// Each start draws a name for each store and writes it into the store first, with the name
// the marker still has, and then into the marker. So a store that does not carry the
// marker's name is not the one the last start left, and a start that is cut short between
// the two writes leaves one that does.

// startText is what the store carries of a start that drew id, over a marker with former.
func startText(id, former string) string { return strings.TrimSpace(id + " " + former) }

// lookForPutBack takes the live store of it, where somebody put it there, off those the
// daemon has taken over.
func (b *beginning) lookForPutBack(ctx context.Context, it *item) (err error) {
	switch {
	case !it.Store:
	case !b.taken(it.Name): // or a start that was cut short has done so
		it.putBack = b.resumed[it.Name].Reason == PutBack.String()
	default:
		if it.putBack, err = b.isPutBack(ctx, it); it.putBack {
			b.was = without(b.was, it.Name)
		}
	}
	return err
}

// isPutBack reports whether the live store of it, which the marker lists, is another one
// than the last start left: an older copy somebody put there. One that cannot be read is
// for its check, or for the role's open, to judge.
//
// A copy beside the log of the store that was there is refused: SQLite would play the log
// into it, and the two are of different moments.
func (b *beginning) isPutBack(ctx context.Context, it *item) (bool, error) {
	if there, err := holdsSomething(b.path(it.Name)); err != nil || !there {
		return false, nil //nolint:nilerr // [beginning.liveState] tells of it
	}
	// The start that gave the store its name closed it, which brought the name into the
	// file itself. So the file alone never has an older one, whatever log a kill left.
	alone, err := storeseam.StartMarkAlone(ctx, b.held[it.Name].Path)
	other := err == nil && alone != "" && !b.isOurs(it.Name, alone)
	var mark string
	can := false
	read := func(db *sql.DB) (err error) {
		mark, can, err = storeseam.StartMark(ctx, db)
		return err
	}
	if other {
		err = storeseam.Look(ctx, b.held[it.Name].Path, read)
	} else if db, openErr := b.held[it.Name].Open(); openErr != nil {
		err = openErr
	} else {
		err = errors.Join(read(db), db.Close())
	}
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case err != nil || !can:
		return other, nil //nolint:nilerr // as above
	case !b.isOurs(it.Name, mark):
		return true, nil
	case other:
		// It stays on the marker, so that the next start finds the same.
		it.unread, it.Reason, it.Err = true, Refused, fmt.Errorf("backup: %s is an older copy beside the log of the store that was there: remove %s-wal and %s-journal, or put the copy in place with store.Restore", it.Name, it.Name, it.Name)
		return false, nil
	}
	if first, _, _ := strings.Cut(mark, " "); first == storeseam.MarkRestored {
		it.restored = mark
	}
	return false, nil
}

// isOurs reports whether mark is that of the store name as the last start left it, or as
// [store.Restore] put it there since.
func (b *beginning) isOurs(name, mark string) bool {
	known := b.mark.Started[name]
	id, former, _ := strings.Cut(mark, " ")
	switch id {
	case storeseam.MarkCopy:
		return false
	case storeseam.MarkRestored:
		return !slices.Contains(b.mark.Restored[name], mark)
	}
	return id == known || id != "" && former == known
}

// drawStarts draws the names of this start. One that goes on with the decision of a start
// that was cut short keeps that one's, so that what is on the disk already holds.
func (b *beginning) drawStarts(items []*item) {
	b.started = map[string]string{}
	for _, it := range items {
		if !it.Store || it.Source == None {
			continue
		}
		b.started[it.Name] = rand.Text()
		if id := b.mark.Started[it.Name]; id != "" && !b.marked {
			b.started[it.Name] = id
		}
	}
}

// markStarts writes the names of this start into the stores. Where that fails, on a full
// disk for instance, the store keeps its former one, and the marker with it.
func (b *beginning) markStarts(ctx context.Context, items []*item) error {
	for _, it := range items {
		if b.started[it.Name] == "" || it.Source == None || it.NumbersErr != nil {
			continue
		}
		if err := b.steps.before("mark the start of " + it.Name); err != nil {
			return err
		}
		can, err := b.markStart(ctx, it.Name)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Without a marker each store was raised, which alone says that it is the one.
		if b.marked && (!can || err != nil) {
			delete(b.started, it.Name)
		}
	}
	return nil
}

func (b *beginning) markStart(ctx context.Context, name string) (can bool, err error) {
	// The former name is that of the marker on the disk, which a later process reads, not
	// of one that could not be written.
	onDisk, _, err := readMark(b.path(Marker))
	if err != nil {
		return true, err
	}
	db, err := b.held[name].Open()
	if err != nil {
		return true, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	// A migration under way is told by the content of the file, which the name changes.
	migration := filepath.Join(b.dir, BeforeMigration, name, migrating)
	before, pending := readUnderWay(migration)
	if pending {
		state, err := b.stateOf(ctx, db, name)
		if err != nil {
			return true, err
		}
		pending = state == before.State
	}
	can, err = storeseam.MarkStart(ctx, db, startText(b.started[name], onDisk.Started[name]))
	if err != nil || !can || !pending {
		return can, err
	}
	// Where this fails the next copy is one too many.
	if before.State, err = b.stateOf(ctx, db, name); err == nil {
		_ = writeUnderWay(migration, before)
	}
	return true, nil
}
