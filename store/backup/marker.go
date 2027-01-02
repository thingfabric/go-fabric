// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/internal/atomicfile"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// begunFile has the content of the marker while the decision it stands for is carried
// out, and then becomes it.
const begunFile = Marker + ".begun"

const markerText = `The daemon writes this file once it has started on this directory.
Leave it out of every copy and backup of the directory: without it the next start
knows that the directory was restored, and takes the snapshot in ` + Dir + `/.
`

// mark is the last line of the marker, as JSON.
type mark struct {
	// Decision is a name drawn for the decision. The stores whose numbers were raised
	// for it carry it, so a start that goes on with the decision leaves them alone.
	Decision string `json:"decision"`
	// Snapshot is the id of the snapshot it was made on.
	Snapshot string `json:"snapshot,omitempty"`
	// Taken are the files the daemon has taken over: checked whole, a store's numbers
	// raised, or begun by the daemon itself. A start owes that to every file that is not
	// among them, one of a role that was switched off until now for instance. In
	// [begunFile] it is what the marker is to say when all goes well.
	Taken []string `json:"taken,omitempty"`
}

// readMark reads the marker at path; there is false for none. One without the line, a
// file somebody made by hand, has taken nothing over.
func readMark(path string) (m mark, there bool, err error) {
	b, err := os.ReadFile(path) //nolint:gosec // the package's own file
	if errors.Is(err, fs.ErrNotExist) {
		return mark{}, false, nil
	} else if err != nil {
		return mark{}, false, err
	}
	text := strings.TrimSpace(string(b))
	if json.Unmarshal([]byte(text[strings.LastIndexByte(text, '\n')+1:]), &m) != nil {
		m = mark{}
	}
	return m, true, nil
}

func writeMark(path string, m mark) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, []byte(markerText+string(line)+"\n"))
}

// marking is held from reading the marker to writing it: a host may have more than one
// [Directory] on a data directory.
var marking sync.Mutex

// changeMark writes what change makes of the files the marker lists as taken over, as it
// is on the disk now; equal names are no change. there is false for no marker.
func changeMark(dir string, change func(taken map[string]bool)) (there bool, err error) {
	marking.Lock()
	defer marking.Unlock()
	path := filepath.Join(dir, Marker)
	m, there, err := readMark(path)
	if err != nil || !there {
		return there, err
	}
	return true, m.change(change, func(m mark) error { return writeMark(path, m) })
}

// change gives write the mark with the names change makes of Taken, if they are others.
func (m mark) change(change func(taken map[string]bool), write func(mark) error) error {
	taken := map[string]bool{}
	for _, name := range m.Taken {
		taken[name] = true
	}
	change(taken)
	names := sortedNames(taken)
	if slices.Equal(names, m.Taken) {
		return nil
	}
	m.Taken = names
	return write(m)
}

// readMarks reads the marker, or what a start that did not get through left of it.
func (b *beginning) readMarks() (err error) {
	if b.mark, b.marked, err = readMark(b.path(Marker)); err != nil {
		return err
	}
	if b.marked {
		_ = os.Remove(b.path(begunFile))
		for _, name := range b.mark.Taken {
			b.took[name] = true
		}
	} else if b.mark, b.again, err = readMark(b.path(begunFile)); err != nil {
		return err
	}
	return nil
}

// nameDecision names the decision: that of a start that was cut short on the same
// snapshot goes on.
func (b *beginning) nameDecision() {
	id := ""
	if b.snap != nil {
		id = b.snap.id
	}
	if b.mark.Decision == "" || !b.marked && b.mark.Snapshot != id {
		b.mark, b.again = mark{Decision: rand.Text()}, false
	}
	if !b.marked {
		b.mark.Snapshot = id
	}
}

// taken reports whether the daemon has taken the live file name over.
func (b *beginning) taken(name string) bool { return b.took[name] }

// announce writes the decision's name to the disk before the first file changes for it.
func (b *beginning) announce(items []*item) error {
	b.named = b.again
	if b.marked || b.named { // named: with the list of the start that was cut short
		return nil
	}
	replaces, changes := false, false
	b.mark.Taken = nil
	for _, it := range items {
		b.mark.Taken = append(b.mark.Taken, it.Name)
		replaces = replaces || it.from != ""
		changes = changes || it.from != "" || it.Store && it.Source == Live
	}
	slices.Sort(b.mark.Taken)
	if !changes {
		return nil
	}
	if err := b.steps.before("name the decision"); err != nil {
		return err
	}
	if err := writeMark(b.path(begunFile), b.mark); err != nil {
		if replaces {
			return err
		}
		b.unnamed = err
		return nil
	}
	b.named = true
	return nil
}

// write writes the marker, and with it the decision is through.
func (b *beginning) write(d *Directory, items []*item) error {
	before := b.mark.Taken
	replaced := false
	for _, it := range items {
		replaced = replaced || it.from != ""
		if it.NumbersErr == nil && it.Reason != Refused {
			b.took[it.Name] = true
		}
	}
	b.mark.Taken = sortedNames(b.took)
	if b.marked {
		if !slices.Equal(b.mark.Taken, before) { // or the next start finds them done
			_, _ = changeMark(b.dir, func(taken map[string]bool) {
				for _, it := range items {
					if b.took[it.Name] {
						taken[it.Name] = true
					}
				}
			})
		}
		return nil
	}
	if err := b.steps.before("mark"); err != nil {
		return err
	}
	var err error
	if b.named && slices.Equal(b.mark.Taken, before) {
		if err = os.Rename(b.path(begunFile), b.path(Marker)); err == nil {
			err = syncFolder(b.dir)
		}
	} else if err = writeMark(b.path(Marker), b.mark); err == nil {
		_ = os.Remove(b.path(begunFile))
	}
	if err != nil {
		if replaced {
			return err // the next start must not take the live stores for the snapshot's
		}
		// Nothing was replaced, and the next start decides the same. A full disk
		// does not keep the daemon down.
		d.unmarked = &b.mark
	}
	return nil
}

// markLater writes the marker a start had no room for.
func (d *Directory) markLater() error {
	if d.unmarked == nil {
		return nil
	}
	return d.writeUnmarked(*d.unmarked)
}

func (d *Directory) writeUnmarked(m mark) error {
	marking.Lock()
	defer marking.Unlock()
	if err := writeMark(filepath.Join(d.dir, Marker), m); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(d.dir, begunFile))
	d.unmarked = nil
	return nil
}

// takeOver brings the store name onto the marker when the daemon made it since [Begin]:
// the next start then goes on with it as with the others. Whatever lay in the directory
// when Begin decided stays off, whoever opened it, for it may be older than what a peer
// remembers; the start that names it raises its numbers.
func (d *Directory) takeOver(ctx context.Context, name string) error {
	m, marked, err := readMark(filepath.Join(d.dir, Marker))
	if err != nil {
		return err
	}
	if !marked && d.unmarked != nil {
		m = *d.unmarked
	}
	if slices.Contains(m.Taken, name) {
		return nil
	}
	live := filepath.Join(d.dir, name)
	if there, err := storeseam.FileExists(live); err != nil {
		return err
	} else if !there {
		return fmt.Errorf("%w: %s", store.ErrNoStore, name)
	}
	info, err := os.Stat(live)
	if err != nil {
		return err
	}
	if lay, there := d.lay[name]; there && lay == nil {
		return nil
	}
	for _, lay := range d.lay {
		if lay != nil && os.SameFile(lay, info) {
			return nil
		}
	}
	if !marked && d.unmarked == nil {
		return ErrNotBegun
	}
	// A name on the marker without a store behind it would answer for whatever file
	// comes to lie there.
	if err := setUp(ctx, live); err != nil {
		return err
	}
	if err := syncFolder(d.dir); err != nil {
		return err
	}
	if err := d.steps.before("mark " + name); err != nil {
		return err
	}
	add := func(taken map[string]bool) { taken[name] = true }
	if d.unmarked != nil {
		return d.unmarked.change(add, d.writeUnmarked)
	}
	if there, err := changeMark(d.dir, add); err != nil {
		return err
	} else if !there {
		return ErrNotBegun
	}
	return nil
}

// setUp returns [store.ErrNoStore] for a database no role has set a store up in.
func setUp(ctx context.Context, file string) (err error) {
	db, err := store.OpenSQLite(file)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	st, err := store.Inspect(ctx, db)
	if err == nil && !st.Initialized {
		err = fmt.Errorf("%w: %s", store.ErrNoStore, filepath.Base(file))
	}
	return err
}

// giveUp takes name off the marker once its file is gone, so that the marker does not
// answer for another file of the name.
func (d *Directory) giveUp(name string) error {
	for _, file := range []string{name, name + ".restore-pending"} {
		if there, err := exists(filepath.Join(d.dir, file)); err != nil || there {
			return err
		}
	}
	delete(d.lay, name)
	remove := func(taken map[string]bool) { delete(taken, name) }
	if d.unmarked != nil {
		return d.unmarked.change(remove, func(m mark) error { d.unmarked = &m; return nil })
	}
	if err := d.steps.before("unmark " + name); err != nil {
		return err
	}
	_, err := changeMark(d.dir, remove)
	return err
}

// whatLies are the files of the folder dir by name, nil for one that cannot be looked at.
func whatLies(dir string) (map[string]fs.FileInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	lie := map[string]fs.FileInfo{}
	for _, e := range entries {
		info, err := os.Stat(filepath.Join(dir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			info = nil
		}
		lie[e.Name()] = info
	}
	return lie, nil
}
