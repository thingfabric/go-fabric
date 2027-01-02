// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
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
// daemon has taken over. One that cannot be read is for its check, or for the role's open,
// to judge.
//
// A copy beside a log is refused: SQLite would play the log into it, which may be that of
// the store that was there, and the two are of different moments.
func (b *beginning) lookForPutBack(ctx context.Context, it *item) error {
	if there, err := holdsSomething(b.path(it.Name)); !it.Store || err != nil || !there {
		return nil //nolint:nilerr // [beginning.liveState] tells of it
	}
	listed := b.taken(it.Name)
	if listed && slices.Contains(b.mark.InFile, it.Name) {
		path := b.held[it.Name].Path
		mark, err := storeseam.StartMarkAlone(ctx, path)
		if err == nil && mark != "" && !b.isOurs(it.Name, mark) && hasLog(path) {
			// It stays on the marker, so that the next start finds the same.
			it.unread, it.Reason = true, Refused
			it.Err = fmt.Errorf("backup: %s is an older copy beside a log, which may be that of the store that was there: remove %s-wal and %s-journal, or put the copy in place with store.Restore", it.Name, it.Name, it.Name)
			return nil
		}
	}
	change, resumed := b.resumed[it.Name]
	mark, can, err := b.markOf(ctx, it.Name, listed)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && can {
		if first, _, _ := strings.Cut(mark, " "); first == storeseam.MarkRestored && (listed || !resumed) { // or it is that of the start that was cut short
			it.restored = mark
		}
		it.putBack = listed && !b.isOurs(it.Name, mark)
	}
	if it.putBack {
		b.was = without(b.was, it.Name)
	} else if !listed { // a start that was cut short may have taken it off
		it.putBack = change.Reason == PutBack.String()
	}
	return nil
}

// markOf is [storeseam.StartMark] of the live store name. One that is not listed stays as it
// is, log included: a start may be about to set it aside.
func (b *beginning) markOf(ctx context.Context, name string, listed bool) (mark string, can bool, err error) {
	if !listed {
		err = storeseam.Look(ctx, b.held[name].Path, func(db *sql.DB) (err error) {
			mark, can, err = storeseam.StartMark(ctx, db)
			return err
		})
		return mark, can, err
	}
	db, err := b.held[name].Open()
	if err != nil {
		return "", false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return storeseam.StartMark(ctx, db)
}

// hasLog reports whether a log or a journal with content lies beside the database at path.
func hasLog(path string) bool {
	for _, suffix := range []string{"-wal", "-journal"} {
		if info, err := os.Stat(path + suffix); err == nil && info.Size() > 0 {
			return true
		}
	}
	return false
}

// isOurs reports whether mark is that of the store name as the last start left it, or as
// [store.Restore] put it there since.
func (b *beginning) isOurs(name, mark string) bool {
	id, former, _ := strings.Cut(mark, " ")
	switch id {
	case storeseam.MarkCopy:
		return false
	case storeseam.MarkRestored:
		return !slices.Contains(b.mark.Restored[name], mark)
	}
	for _, known := range []string{b.mark.Started[name], b.startedOnDisk[name]} {
		if id == known || id != "" && former == known {
			return true
		}
	}
	return false
}

// drawStarts draws the names of this start. One that goes on with the decision of a start
// that was cut short keeps that one's, so that what is on the disk already holds.
func (b *beginning) drawStarts(items []*item) {
	b.started, b.inLog = map[string]string{}, map[string]bool{}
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
		// Another program that has the database open, a shell for one, can keep the name in
		// the log. Then the file alone says nothing to the next start.
		alone, aloneErr := storeseam.StartMarkAlone(ctx, b.held[it.Name].Path)
		id, _, _ := strings.Cut(alone, " ")
		b.inLog[it.Name] = can && (err != nil || aloneErr != nil || id == "" || id != b.started[it.Name])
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
