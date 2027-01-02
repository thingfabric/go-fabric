// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/atomicfile"
)

// IncompleteError is a [Directory.Take] that made its snapshot without everything that
// belongs in it: the snapshot stands, and an archive of it starts. With every other error
// of Take there is no new snapshot. Ask errors.As for it before errors.Is for anything else:
// it gives the reasons of its stores too, and one of them may be a context error of a
// Snapshotter that gave up alone.
type IncompleteError struct {
	// Missed are the stores and files, at least one, by name.
	Missed []Missed
}

func (e *IncompleteError) Error() string {
	each := make([]string, len(e.Missed))
	for i, m := range e.Missed {
		each[i] = m.Err.Error()
		switch {
		case !m.Kept.IsZero():
			each[i] += " (it has the copy of " + m.Kept.Format(time.RFC3339) + ")"
		case m.Dropped:
			each[i] += " (the older copy of it was given up)"
		}
	}
	return "backup: take: the snapshot is incomplete: " + strings.Join(each, "; ")
}

// Unwrap gives errors.Is the reason of each.
func (e *IncompleteError) Unwrap() []error {
	errs := make([]error, len(e.Missed))
	for i, m := range e.Missed {
		errs[i] = m.Err
	}
	return errs
}

// Missed is a store or plain file the snapshot of a [Directory.Take] has no copy of its
// own moment of.
type Missed struct {
	// Name is the file; Store tells a store from a plain file.
	Name  string
	Store bool
	// Err is why: the store is damaged or cannot be read, the plain file is not one a
	// start can take, or Take was not given the name ([ErrLeftOut]).
	Err error
	// Kept is the time of the older copy the snapshot carries instead, one of the
	// snapshot that lay there; zero where it carries none.
	Kept time.Time
	// Dropped reports that the snapshot that lay there had a copy and this one has not: the
	// copy is not the file that was written, or it holds in clear what the store has sealed.
	Dropped bool
}

// ErrLeftOut is the [Missed].Err of a store or file [Directory.Take] was not given, though
// it is there and a start or [Directory.Opened] took it over, or the snapshot that lay there
// has it. [Directory.Forget] gives one up that is gone for good: without it each Take names
// it, and a restore of the older copy brings it back.
var ErrLeftOut = errors.New("backup: it was left out")

// Take writes the snapshot of a backup: the hook before the copy. Each of stores is
// written by its Snapshotter and checked, and each of files that is there and not empty
// is copied and checked ([File].Check), so that a start can take it. The snapshot appears
// as a whole, in the place of one an earlier backup left.
//
// stores and files are those the directory has at the moment, whether [Begin] knew them
// or not. A start from the archive restores every one of them, those its host does not
// name included; a File.Check is then asked only of a file the host does name. Of one
// left out, that start takes the live copy, if it is whole ([NotInSnapshot]).
//
// A store or file that cannot be copied does not keep the others from their backup: the
// snapshot is made, and the error is an [*IncompleteError] that names each. The older copy
// the snapshot that lay there has of one, or of a store or file that was left out, goes into
// the new one, also one that cannot be read now, or is damaged of a store [Begin] refused,
// as it may be the last. A start from the archive decides for it alone: the live file if it is whole
// ([NotInSnapshot]), else the older copy ([RestoredOlder]), else [Refused]. A plain file
// Take is given and that is not there is none.
//
// With any other error there is no new snapshot, and the one that lay there stays, with
// its time: the backup has failed, and an archive that is made all the same brings that one
// back. Such an error is one that is not about a single file: ctx ended, the disk is full,
// the folder cannot be written, the snapshot that lies there cannot be read, or not one
// store could be copied.
//
// Take waits for the Snapshotters, for one that does not heed its context as well, and
// nothing else waits for Take: a second one is [ErrTaking]. The disk needs room for both
// snapshots while it runs. Neither Take nor [Directory.Remove], nor the [Directory.Opened] of
// a later start, belongs between the beginning and the end of the archiver's copy: it
// would read the manifest of one snapshot and files of another.
func (d *Directory) Take(ctx context.Context, stores map[string]Snapshotter, files []File) error {
	t := &taking{dir: d.dir, folder: filepath.Join(d.dir, dirNew), stores: stores, files: map[string]File{}, good: map[string]bool{}, unread: map[string]bool{}, steps: d.steps}
	err := t.add(files)
	if err == nil {
		err = d.beginTake(t)
	}
	if err == nil {
		err = d.run(ctx, t)
	} else if !errors.Is(err, ErrTaking) && !errors.Is(err, ErrNotBegun) {
		d.failed(t)
	}
	if err != nil {
		return fmt.Errorf("backup: take: %w", err)
	}
	if len(t.missed) > 0 {
		return &IncompleteError{Missed: t.missed}
	}
	return nil
}

// run is the Take t from its beginning to its end, which comes also where a Snapshotter
// panics.
func (d *Directory) run(ctx context.Context, t *taking) (err error) {
	err = errors.New("backup: a Snapshotter did not return")
	defer func() { err = d.endTake(ctx, t, err) }()
	err = t.fill(ctx)
	return err
}

// taking is a [Directory.Take] that is under way.
type taking struct {
	dir, folder string
	stores      map[string]Snapshotter
	files       map[string]File
	// refused are the names whose older copy goes along whatever it is.
	refused  map[string]bool
	manifest manifest
	missed   []Missed
	// good are the names there is a copy of, or that need none.
	good map[string]bool
	// unread are the older copies that go along though nobody could read them.
	unread map[string]bool
	steps  steps
	// release gives the lock of the directory back.
	release func()
}

// add checks the names of what is to be taken.
func (t *taking) add(files []File) error {
	for name, write := range t.stores {
		if err := checkName(name); err != nil {
			return err
		}
		if write == nil {
			return fmt.Errorf("backup: %s has no Snapshotter", name)
		}
	}
	for _, f := range files {
		if err := checkName(f.Name); err != nil {
			return err
		}
		_, twice := t.files[f.Name]
		if _, both := t.stores[f.Name]; both || twice {
			return fmt.Errorf("%w: %q is named twice", ErrName, f.Name)
		}
		t.files[f.Name] = f
	}
	return nil
}

// beginTake makes the folder of a new snapshot.
func (d *Directory) beginTake(t *taking) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.taking {
		return ErrTaking
	}
	if err := d.begun(); err != nil {
		return err
	}
	release, err := d.lock()
	if err != nil {
		return err
	}
	if err := d.makeFolder(t); err != nil {
		release()
		return err
	}
	d.taking, d.spoilt, t.refused, t.release = true, nil, maps.Clone(d.refused), release
	for name := range t.files {
		delete(d.lay, name) // no store
	}
	return nil
}

// makeFolder makes the folder t writes to.
func (d *Directory) makeFolder(t *taking) error {
	if last := d.lastCopies(); len(last) > 0 {
		if s, err := readSnapshot(d.dir); err != nil {
			return err
		} else if s != nil && s.err != nil {
			return fmt.Errorf("%w, and the snapshot that lies there, which cannot be read (%w), may be the last copy: %s", ErrRefused, s.err, strings.Join(last, ", "))
		}
	}
	if err := d.markLater(); err != nil {
		return err
	}
	return errors.Join(finishSwap(d.dir), dropNew(d.dir), os.Mkdir(t.folder, 0o700))
}

// failed keeps the snapshot that lies there for the files the Take t, which made none, has
// no good copy of: nothing says that their live ones are whole.
func (d *Directory) failed(t *taking) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.judge(t, true)
}

// judge notes which files t has a good copy of, and of a Take that failed those it has not.
func (d *Directory) judge(t *taking, failed bool) {
	for name := range t.good {
		delete(d.unsure, name)
	}
	if !failed {
		return
	}
	s, err := readSnapshot(d.dir)
	if err == nil && s == nil {
		return // no copy to keep
	}
	var names []string
	if err != nil || s.err != nil { // which it holds is unknown
		names = slices.AppendSeq(slices.Collect(maps.Keys(t.stores)), maps.Keys(t.files))
	} else {
		for _, e := range s.manifest.Files {
			names = append(names, e.Name)
		}
	}
	for _, name := range names {
		if !t.good[name] {
			d.unsure[name] = true
		}
	}
}

// fill writes the files of the snapshot. It calls the host, and holds no lock.
func (t *taking) fill(ctx context.Context) error {
	t.manifest = manifest{Format: manifestFormat, Time: clock.System{}.Now().UTC()}
	for _, name := range slices.Sorted(maps.Keys(t.stores)) {
		err := t.takeStore(ctx, name)
		if err == nil {
			t.good[name] = true
			continue
		}
		if err := t.miss(ctx, name, true, err); err != nil {
			return err
		}
	}
	if len(t.stores) > 0 && len(t.manifest.Files) == 0 {
		return t.nothing("store")
	}
	for _, name := range slices.Sorted(maps.Keys(t.files)) {
		err := t.takeFile(ctx, t.files[name])
		if err == nil {
			t.good[name] = true
			continue
		}
		if err := t.miss(ctx, name, false, err); err != nil {
			return err
		}
	}
	if len(t.missed) > 0 && len(t.manifest.Files) == 0 {
		return t.nothing("file")
	}
	return t.carry(ctx)
}

// nothing is the failure of a Take that copied none of the kind what.
func (t *taking) nothing(what string) error {
	errs := make([]error, len(t.missed))
	for i, m := range t.missed {
		errs[i] = m.Err
	}
	return fmt.Errorf("no %s could be copied: %w", what, errors.Join(errs...))
}

func (t *taking) takeStore(ctx context.Context, name string) error {
	path := filepath.Join(t.folder, name)
	if err := t.stores[name](ctx, path); err != nil {
		return err
	}
	if err := errors.Join(os.Chmod(path, 0o600), syncFile(path, os.O_RDWR)); err != nil {
		return err
	}
	if err := checkCopy(ctx, path); err != nil { // a damage the copying did not meet
		return err
	}
	return t.enter(ctx, manifestEntry{Name: name, Store: true})
}

// takeFile copies a plain file; one that is missing or empty is none, as a start takes it.
func (t *taking) takeFile(ctx context.Context, f File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(t.dir, f.Name)) //nolint:gosec // a checked name in the host's directory
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(data) == 0 {
		return nil
	} else if err != nil {
		return err
	}
	if f.Check != nil {
		if err := f.Check(data); err != nil {
			return err
		}
	}
	if err := atomicfile.WriteFile(filepath.Join(t.folder, f.Name), data); err != nil {
		return err
	}
	return t.enter(ctx, manifestEntry{Name: f.Name})
}

// enter brings the file e names, which lies in the folder, into the manifest.
func (t *taking) enter(ctx context.Context, e manifestEntry) (err error) {
	if e.Size, e.SHA256, err = hashFile(ctx, filepath.Join(t.folder, e.Name)); err == nil {
		t.manifest.Files = append(t.manifest.Files, e)
	}
	return err
}

// miss records that name could not be copied, and removes what there is of the copy. The
// failure of a whole Take it returns.
func (t *taking) miss(ctx context.Context, name string, isStore bool, err error) error {
	err = fmt.Errorf("%s: %w", name, err)
	if ctx.Err() != nil || noRoom(err) {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if removeErr := os.RemoveAll(filepath.Join(t.folder, name+suffix)); removeErr != nil {
			return errors.Join(err, removeErr)
		}
	}
	// Where the folder takes no file the next one fails as well.
	probe := filepath.Join(t.folder, "probe.tmp-") // no name of a store
	if probeErr := errors.Join(atomicfile.WriteFile(probe, []byte("probe\n")), os.Remove(probe)); probeErr != nil {
		return errors.Join(err, probeErr)
	}
	t.missed = append(t.missed, Missed{Name: name, Store: isStore, Err: err})
	return nil
}

// noRoom reports whether err says that the disk, or the share of it the daemon may use,
// is full.
func noRoom(err error) bool {
	const sqliteFull, windowsDiskFull = 13, syscall.Errno(112)
	var db interface{ Code() int }
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) ||
		runtime.GOOS == "windows" && errors.Is(err, windowsDiskFull) ||
		errors.As(err, &db) && db.Code()&0xff == sqliteFull
}

// carry brings the copies the snapshot that lies in the directory has of what the new one
// has not into it. It gives one up only where that is not the file the manifest names. One
// that cannot be read now may be the last: it goes along as it is.
func (t *taking) carry(ctx context.Context) error {
	s, err := readSnapshot(t.dir)
	if err != nil || s == nil {
		return err
	}
	if s.unread {
		return fmt.Errorf("the snapshot that lies there: %w", s.err)
	}
	for _, e := range s.manifest.Files {
		_, fresh := t.manifest.entry(e.Name)
		_, store := t.stores[e.Name]
		_, file := t.files[e.Name]
		if fresh || store && !e.Store || file && e.Store {
			continue
		}
		missed := slices.ContainsFunc(t.missed, func(m Missed) bool { return m.Name == e.Name })
		if file && !missed {
			continue // it is gone, and the host says that it may be
		}
		if !missed {
			t.missed = append(t.missed, Missed{Name: e.Name, Store: e.Store, Err: fmt.Errorf("%s: %w", e.Name, ErrLeftOut)})
		}
		from := filepath.Join(s.dir, e.Name)
		size, sum, err := int64(0), "", t.steps.before("read the older copy of "+e.Name)
		if err == nil {
			size, sum, err = hashFile(ctx, from)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.carryUnread(from, e.Name, err)
			t.keep(e, s.manifest.Time)
			continue
		}
		if err != nil || (size != e.Size || sum != e.SHA256) && !t.refused[e.Name] {
			t.drop(e.Name)
			continue
		}
		if err := linkOrCopy(ctx, from, filepath.Join(t.folder, e.Name)); errors.Is(err, fs.ErrNotExist) {
			t.drop(e.Name) // the store opened meanwhile
			continue
		} else if err != nil {
			return fmt.Errorf("the older copy of %s: %w", e.Name, err)
		}
		t.keep(e, s.manifest.Time)
	}
	return nil
}

// keep brings the older copy e into the manifest; made is the time of the snapshot it is in.
func (t *taking) keep(e manifestEntry, made time.Time) {
	if !e.older() {
		e.Time = made
	}
	t.manifest.Files = append(t.manifest.Files, e)
}

// carryUnread has the older copy of name go along, which could not be read for why. A hard
// link needs no reading; where there is none [swapIn] moves the file.
func (t *taking) carryUnread(from, name string, why error) {
	t.unread[name] = true
	if t.steps.before("link "+name) == nil {
		_ = os.Link(from, filepath.Join(t.folder, name))
	}
	for i := range t.missed {
		if m := &t.missed[i]; m.Name == name {
			m.Err = fmt.Errorf("%w; its older copy cannot be read now: %w", m.Err, why)
		}
	}
}

// drop records that the older copy of name does not go along.
func (t *taking) drop(name string) {
	for i := range t.missed {
		if t.missed[i].Name == name {
			t.missed[i].Dropped = true
		}
	}
}

// endTake gives the snapshot its name, or removes what there is of it.
func (d *Directory) endTake(ctx context.Context, t *taking, failure error) (err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer t.release()
	defer func() {
		if !errors.Is(err, ErrNotBegun) {
			d.judge(t, err != nil)
		}
	}()
	d.taking, err = false, failure
	if err = errors.Join(d.spoilt, d.begun(), err); err == nil {
		err = d.settle(ctx, t)
	}
	if err == nil {
		err = d.steps.before("write the manifest")
	}
	if err == nil {
		err = errors.Join(writeManifest(t.folder, t.manifest), syncFolder(d.dir))
	}
	if err == nil {
		err = swapIn(d.dir, d.steps)
	}
	if errors.Is(err, errInterrupted) {
		return err
	}
	if err != nil {
		if there, thereErr := exists(filepath.Join(d.dir, Dir)); thereErr == nil && !there {
			if old, oldErr := exists(filepath.Join(d.dir, dirOld)); oldErr != nil || old {
				return err // neither has its name: the next start gives it to the new one
			}
		}
		return errors.Join(err, dropNew(d.dir))
	}
	d.found, d.ours, d.left = "", "", false
	if s, err := readSnapshot(d.dir); err == nil && s != nil {
		d.ours = s.id
	}
	_ = d.changeMark(func(m *mark) { // or the next start does
		for _, e := range t.manifest.Files {
			m.Unseen = without(m.Unseen, e.Name)
		}
		for _, missed := range t.missed {
			if !errors.Is(missed.Err, ErrLeftOut) { // it is there, and bad
				m.Unseen = without(m.Unseen, missed.Name)
			}
		}
	})
	return nil
}

// settle brings the manifest up to what has happened since the copies were made: an older
// one that is no longer in the snapshot it came from went because its store opened, and one
// of a store that was sealed meanwhile holds its secrets in clear.
func (d *Directory) settle(ctx context.Context, t *taking) error {
	s, err := readSnapshot(d.dir)
	if err != nil {
		return err
	}
	files, stores := []manifestEntry{}, 0
	for _, e := range t.manifest.Files {
		path := filepath.Join(t.folder, e.Name)
		if e.older() {
			stays := false
			if s != nil {
				from, there := s.manifest.entry(e.Name)
				stays = there && from.SHA256 == e.SHA256
			}
			if !stays {
				if err := removeFile(path); err != nil {
					return err
				}
				t.missed = slices.DeleteFunc(t.missed, func(m Missed) bool { return m.Name == e.Name && errors.Is(m.Err, ErrLeftOut) })
				t.drop(e.Name)
				continue
			}
		}
		if now := d.safe[e.Name]; e.Store && now != nil {
			clearThere, err := inClear(ctx, path, now)
			if err != nil && !t.refused[e.Name] && !t.unread[e.Name] {
				return fmt.Errorf("%s: judge whether it holds secrets in clear: %w", e.Name, err)
			}
			if clearThere {
				if err := os.Remove(path); err != nil {
					return err
				}
				if !slices.ContainsFunc(t.missed, func(m Missed) bool { return m.Name == e.Name }) {
					t.missed = append(t.missed, Missed{Name: e.Name, Store: true, Err: fmt.Errorf("backup: %s was sealed while the backup was made", e.Name)})
				}
				t.drop(e.Name)
				continue
			}
		}
		if e.Store && !e.older() {
			stores++
		}
		files = append(files, e)
	}
	if len(t.stores) > 0 && stores == 0 {
		return t.nothing("store")
	}
	if err := d.leftOut(t); err != nil {
		return err
	}
	slices.SortFunc(t.missed, func(a, b Missed) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(files, func(a, b manifestEntry) int { return strings.Compare(a.Name, b.Name) })
	t.manifest.Files = files
	for i := range t.missed {
		m := &t.missed[i]
		if e, kept := t.manifest.entry(m.Name); kept {
			m.Kept = e.Time
		} else {
			t.manifest.Missed = append(t.manifest.Missed, missedEntry{Name: m.Name, Store: m.Store})
		}
	}
	return nil
}

// leftOut names the files of the marker that are there and that t was not given.
func (d *Directory) leftOut(t *taking) error {
	m, _, err := d.readMarker()
	if err != nil {
		return err
	}
	for _, name := range slices.Concat(m.Taken, m.Owed) {
		_, store := t.stores[name]
		_, file := t.files[name]
		if store || file || slices.ContainsFunc(t.missed, func(m Missed) bool { return m.Name == name }) {
			continue
		}
		if there, err := holdsSomething(filepath.Join(d.dir, name)); err == nil && !there {
			continue
		}
		t.missed = append(t.missed, Missed{Name: name, Store: !slices.Contains(m.Files, name), Err: fmt.Errorf("%s: %w", name, ErrLeftOut)})
	}
	return nil
}

// swapIn gives the whole snapshot in [dirNew] the name [Dir], and the one that has it up.
// Between the two renames none has the name, and [finishSwap] gives it to the new one.
func swapIn(dir string, steps steps) error {
	path := func(name string) string { return filepath.Join(dir, name) }
	if err := os.RemoveAll(path(dirOld)); err != nil {
		return err
	}
	if err := steps.before("put the former snapshot aside"); err != nil {
		return err
	}
	if err := os.Rename(path(Dir), path(dirOld)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	moved, err := moveUnread(dir, steps)
	if errors.Is(err, errInterrupted) {
		return err
	}
	if err == nil {
		if err := steps.before("name the snapshot"); err != nil {
			return err
		}
		err = os.Rename(path(dirNew), path(Dir))
	}
	if err != nil {
		for _, name := range moved {
			if back := os.Rename(filepath.Join(path(dirNew), name), filepath.Join(path(dirOld), name)); back != nil {
				return errors.Join(err, back) // the new one has the copy, and [finishSwap] names it
			}
		}
		if back := os.Rename(path(dirOld), path(Dir)); !errors.Is(back, fs.ErrNotExist) {
			err = errors.Join(err, back)
		}
		return err
	}
	_ = syncFolder(dir) // whichever names a power cut leaves, a start finds the new one
	if err := steps.before("remove the former snapshot"); err != nil {
		return err
	}
	_ = os.RemoveAll(path(dirOld)) // or the next start does
	return nil
}

// moveUnread moves the older copies that could be neither read nor linked from the former
// snapshot, which has given its name up, into the new one, whose manifest names them.
func moveUnread(dir string, steps steps) (moved []string, err error) {
	s, err := readFolder(dir, dirNew)
	if err != nil || s == nil || s.err != nil {
		return nil, err
	}
	for _, e := range s.manifest.Files {
		to := filepath.Join(s.dir, e.Name)
		if there, err := exists(to); err != nil {
			return moved, err
		} else if there || !e.older() {
			continue
		}
		if err := steps.before("move " + e.Name); err != nil {
			return moved, err
		}
		if err := os.Rename(filepath.Join(dir, dirOld, e.Name), to); err != nil {
			return moved, fmt.Errorf("the older copy of %s: %w", e.Name, err)
		}
		moved = append(moved, e.Name)
	}
	if len(moved) > 0 {
		_ = syncFolder(s.dir)
	}
	return moved, nil
}

// finishSwap ends a [swapIn] that was cut between its renames. The manifest is written
// last, so a folder with one is whole.
func finishSwap(dir string) error {
	if there, err := exists(filepath.Join(dir, Dir)); err != nil || there {
		return err
	}
	if whole, err := exists(filepath.Join(dir, dirNew, manifestName)); err != nil || !whole {
		return err
	}
	if _, err := moveUnread(dir, nil); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(dir, dirNew), filepath.Join(dir, Dir)); err != nil {
		return err
	}
	return syncFolder(dir)
}

// dropNew removes a snapshot that is not to get its name, the manifest first: a part of
// it is then nothing [finishSwap] takes.
func dropNew(dir string) error {
	return errors.Join(removeFile(filepath.Join(dir, dirNew, manifestName)), os.RemoveAll(filepath.Join(dir, dirNew)))
}
