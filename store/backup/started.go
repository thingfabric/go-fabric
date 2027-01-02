// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"crypto/rand"
	"path/filepath"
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
func (b *beginning) isPutBack(ctx context.Context, it *item) (bool, error) {
	if there, err := holdsSomething(b.path(it.Name)); err != nil || !there {
		return false, nil //nolint:nilerr // [beginning.liveState] tells of it
	}
	db, err := b.held[it.Name].Open()
	if err != nil {
		return false, nil //nolint:nilerr // as above
	}
	defer func() { _ = db.Close() }()
	mark, can, err := storeseam.StartMark(ctx, db)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil || !can {
		return false, nil //nolint:nilerr // as above
	}
	known := b.mark.Started[it.Name]
	switch mark {
	case storeseam.MarkCopy:
		return true, nil
	case storeseam.MarkRestored: // [store.Restore] put it there, or the numbers were raised
		return false, nil
	}
	id, former, _ := strings.Cut(mark, " ")
	return id != known && (id == "" || former != known), nil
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
		// A migration under way is told by the content of the file, see [underWay].
		if pending, err := exists(filepath.Join(b.dir, BeforeMigration, it.Name, migrating)); b.taken(it.Name) && (pending || err != nil) {
			delete(b.started, it.Name)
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
		if !can || err != nil && b.marked {
			delete(b.started, it.Name)
		}
	}
	return nil
}

func (b *beginning) markStart(ctx context.Context, name string) (can bool, err error) {
	db, err := b.held[name].Open()
	if err != nil {
		return true, err
	}
	former := ""
	if b.marked {
		former = b.mark.Started[name]
	}
	can, err = storeseam.MarkStart(ctx, db, startText(b.started[name], former))
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	return can, err
}
