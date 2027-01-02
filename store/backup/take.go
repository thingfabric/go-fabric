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

// Missed is a store or plain file a [Directory.Take] could not copy.
type Missed struct {
	// Name is the file; Store tells a store from a plain file.
	Name  string
	Store bool
	// Err is why: the store is damaged or cannot be read, or the plain file is not one a
	// start can take.
	Err error
	// Kept is the time of the older copy the new snapshot carries instead, one of the
	// snapshot that lay there; zero where that had none a start could take.
	Kept time.Time
}

// Take writes the snapshot of a backup: the hook before the copy. Each of stores is
// written by its Snapshotter and checked, and each of files that is there and not empty
// is copied and checked ([File].Check), so that a start can take it. The snapshot appears
// as a whole, in the place of one an earlier backup left.
//
// stores and files are those the directory has at the moment, whether [Begin] knew them
// or not. A start from the archive restores every one of them, those its host does not
// name included; a File.Check is then asked only of a file the host does name. One
// left out is not in the snapshot, and that start takes its live copy, if it is whole
// ([NotInSnapshot]).
//
// A store or file that cannot be copied does not keep the others from their backup:
// missed names each, for the host to say. The older copy the snapshot that lay there has
// of it, or of a store or file that was left out and is still in the directory, goes
// into the new one. A start from the archive decides for it alone: the live file if it
// is whole ([NotInSnapshot]), else the older copy ([RestoredOlder]), else [Refused].
//
// With an error there is no new snapshot, and the one that lay there stays, with its
// time: the backup has failed, and an archive that is made all the same brings that one
// back. Such an error is one that is not about a single file: ctx ended, the disk is full, the
// folder cannot be written, or not one store could be copied. missed then holds
// what had failed until there.
//
// Take waits for the Snapshotters, and nothing else waits for Take: a second one is
// [ErrTaking]. The disk needs room for both snapshots while it runs.
func (d *Directory) Take(ctx context.Context, stores map[string]Snapshotter, files []File) (missed []Missed, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("backup: take: %w", err)
		}
	}()
	t := &taking{dir: d.dir, folder: filepath.Join(d.dir, dirNew), stores: stores, files: map[string]File{}}
	if err := t.add(files); err != nil {
		return nil, err
	}
	if err := d.beginTake(); err != nil {
		return nil, err
	}
	err = t.fill(ctx)
	err = d.endTake(t, err)
	return t.missed, err
}

// taking is a [Directory.Take] that is under way.
type taking struct {
	dir, folder string
	stores      map[string]Snapshotter
	files       map[string]File
	manifest    manifest
	missed      []Missed
}

// add checks the names of what is to be taken.
func (t *taking) add(files []File) error {
	for name, write := range t.stores {
		if err := checkName(name); err != nil {
			return err
		}
		if write == nil {
			return fmt.Errorf("%s has no Snapshotter", name)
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
func (d *Directory) beginTake() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.taking {
		return ErrTaking
	}
	if last := d.lastCopies(); len(last) > 0 {
		return fmt.Errorf("%w, and the snapshot that lies there may be the last copy: %s", ErrRefused, strings.Join(last, ", "))
	}
	if err := d.markLater(); err != nil {
		return err
	}
	if marked, err := exists(filepath.Join(d.dir, Marker)); err != nil {
		return err
	} else if !marked {
		return ErrNotBegun
	}
	if err := errors.Join(finishSwap(d.dir), dropNew(d.dir), os.Mkdir(filepath.Join(d.dir, dirNew), 0o700)); err != nil {
		return err
	}
	d.taking, d.spoilt = true, nil
	return nil
}

// fill writes the files of the snapshot. It calls the host, and holds no lock.
func (t *taking) fill(ctx context.Context) error {
	t.manifest = manifest{Format: manifestFormat, Time: clock.System{}.Now().UTC()}
	for _, name := range slices.Sorted(maps.Keys(t.stores)) {
		err := t.takeStore(ctx, name)
		if err == nil {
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

// carry brings the older copies of what was missed, or left out though it is there, from
// the snapshot that lies in the directory into the new one.
func (t *taking) carry(ctx context.Context) error {
	s, err := readSnapshot(t.dir)
	if err != nil || s == nil || s.err != nil {
		return err
	}
	for _, e := range s.manifest.Files {
		_, fresh := t.manifest.entry(e.Name)
		_, store := t.stores[e.Name]
		if _, file := t.files[e.Name]; fresh || store && !e.Store || file && e.Store {
			continue
		}
		missed := slices.ContainsFunc(t.missed, func(m Missed) bool { return m.Name == e.Name })
		if !missed {
			if there, err := holdsSomething(filepath.Join(t.dir, e.Name)); err != nil || !there {
				continue // a copy of what is gone serves nobody
			}
		}
		if err := s.verifyEntry(ctx, e, t.files[e.Name].Check); ctx.Err() != nil {
			return ctx.Err()
		} else if err != nil {
			continue
		}
		if err := linkOrCopy(ctx, filepath.Join(s.dir, e.Name), filepath.Join(t.folder, e.Name)); errors.Is(err, fs.ErrNotExist) {
			continue // the store opened meanwhile
		} else if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		if !e.older() {
			e.Time = s.manifest.Time
		}
		t.manifest.Files = append(t.manifest.Files, e)
	}
	return nil
}

// endTake gives the snapshot its name, or removes what there is of it.
func (d *Directory) endTake(t *taking, err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.taking = false
	if err = errors.Join(d.spoilt, err); err == nil {
		err = d.settle(t)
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
	d.found, d.left = "", false
	return nil
}

// settle brings the manifest up to what has happened since the older copies were carried
// over: one that is no longer in the snapshot they came from went because its store
// opened.
func (d *Directory) settle(t *taking) error {
	s, err := readSnapshot(d.dir)
	if err != nil {
		return err
	}
	var files []manifestEntry
	for _, e := range t.manifest.Files {
		if e.older() {
			stays := false
			if s != nil {
				from, there := s.manifest.entry(e.Name)
				stays = there && from.SHA256 == e.SHA256
			}
			if !stays {
				if err := os.Remove(filepath.Join(t.folder, e.Name)); err != nil {
					return err
				}
				continue
			}
		}
		files = append(files, e)
	}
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
	if err := steps.before("name the snapshot"); err != nil {
		return err
	}
	if err := os.Rename(path(dirNew), path(Dir)); err != nil {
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

// finishSwap ends a [swapIn] that was cut between its renames. The manifest is written
// last, so a folder with one is whole.
func finishSwap(dir string) error {
	if there, err := exists(filepath.Join(dir, Dir)); err != nil || there {
		return err
	}
	if whole, err := exists(filepath.Join(dir, dirNew, manifestName)); err != nil || !whole {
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
