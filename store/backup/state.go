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
	"slices"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// state is what this process knows of a data directory. Every [Directory] on it shares
// the one: a host may call [Begin] once for each role, and what one of them does, a
// backup for instance, is the others' as well.
type state struct {
	dir   string
	steps steps // those of a test

	// mu is held through [Begin] and through every method but the copying of a
	// [Directory.Take].
	mu     sync.Mutex
	stores map[string]Store
	// lay are the files that may be stores and were there when a start of this process decided, by
	// name; nil for one that could not be looked at, or that a start could not take over.
	lay map[string]fs.FileInfo
	// waiting are the stores [Directory.Opened] has not been told of.
	waiting map[string]bool
	// refused are the files that could not start; true for one that may have its last
	// copy in the snapshot.
	refused map[string]bool
	// unsure are the files a Take that failed had no good copy of: what the snapshot that
	// lies there has of one may be the last. It ends with a copy, with a start that finds the
	// live file good, or with [Directory.Forget].
	unsure map[string]bool
	// found is the id of the snapshot a start found, "" once it is gone or a backup
	// replaced it; left reports that there is one. ours is the id of the one a Take of
	// this process made: an archiver may be reading it, and it is not [Directory.Opened]'s
	// to change.
	found, ours string
	left        bool
	// unsaved is the marker that could not be written; the calls that follow try again.
	// first says that there is none on the disk.
	unsaved *mark
	first   bool
	// safe are the stores this process has seen, with what each holds of the secrets.
	safe map[string][]storeseam.SecretState
	// kept are the stores whose damaged file a start of this process set aside though it
	// may hold secrets in clear.
	kept map[string]bool
	// taking: a Take runs. spoilt is why it must not end in a snapshot.
	taking bool
	spoilt error
	// held is the lock of the directory, and holders the calls that share it.
	held    *storeseam.Held
	holders int
}

// directories are the states by the resolved path of the directory. They stay until the
// process ends: a daemon has one or a few.
var directories = struct {
	mu sync.Mutex
	by map[string]*state
}{by: map[string]*state{}}

// resolvedDir is the one path of the directory dir.
func resolvedDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// stateOf is the state of the directory dir, which has to be there.
func stateOf(dir string) (*state, error) {
	path, err := resolvedDir(dir)
	if err != nil {
		return nil, err
	}
	directories.mu.Lock()
	defer directories.mu.Unlock()
	s := directories.by[path]
	if s == nil {
		s = &state{dir: path}
		s.reset()
		directories.by[path] = s
	}
	return s, nil
}

// lock keeps the starts and backups of other processes off the directory until release.
// Those of this one share it. Where the lock file cannot be made, on a full disk for
// instance, the call goes on without, as the daemon is to start. The caller holds s.mu, for
// release as well.
func (s *state) lock() (release func(), err error) {
	if s.holders == 0 {
		if s.held, err = storeseam.Hold(filepath.Join(s.dir, Dir)); errors.Is(err, store.ErrLocked) {
			return nil, err
		}
	}
	s.holders++
	return func() {
		s.holders--
		if s.holders == 0 && s.held != nil {
			s.held.Release()
			s.held = nil
		}
	}, nil
}

// reset forgets what was known: the directory is new to the process, or was replaced
// under it. A Take that runs then has nothing to end in.
func (s *state) reset() {
	s.stores, s.waiting, s.refused = map[string]Store{}, map[string]bool{}, map[string]bool{}
	s.safe, s.kept, s.unsure = map[string][]storeseam.SecretState{}, map[string]bool{}, map[string]bool{}
	s.lay, s.found, s.ours, s.left, s.unsaved, s.first = map[string]fs.FileInfo{}, "", "", false, nil, false
	if s.taking {
		s.spoilt = ErrNotBegun
	}
}

// readMarker reads the marker, or the one that could not be written yet; there is false
// for a directory without one.
func (s *state) readMarker() (m mark, there bool, err error) {
	if m, there, err = readMark(filepath.Join(s.dir, Marker)); err != nil {
		return mark{}, false, err
	}
	if s.unsaved != nil && (there || s.first) {
		return s.unsaved.clone(), true, nil
	}
	return m.done(), there, nil
}

// save writes the marker. Where that fails it is kept for the next call.
func (s *state) save(m mark) error {
	m = m.done()
	path := filepath.Join(s.dir, Marker)
	there, err := exists(path)
	if err == nil {
		err = writeMark(path, m)
	}
	if err != nil {
		s.unsaved, s.first = &m, !there
		return err
	}
	_ = os.Remove(filepath.Join(s.dir, begunFile))
	s.unsaved, s.first = nil, false
	return nil
}

// begun returns [ErrNotBegun] where there is no marker: the directory was replaced under the
// process, and what lies there is for the next start to decide on. No method changes it.
func (s *state) begun() error {
	_, there, err := s.readMarker()
	if err == nil && !there {
		err = ErrNotBegun
	}
	return err
}

// changeMark writes what change makes of the marker. Without one it is [ErrNotBegun].
func (s *state) changeMark(change func(*mark)) error {
	m, there, err := s.readMarker()
	if err != nil {
		return err
	} else if !there {
		return ErrNotBegun
	}
	next := m.clone()
	change(&next)
	if s.unsaved == nil && next.equal(m) {
		return nil
	}
	return s.save(next)
}

// markLater writes the marker an earlier call had no room for.
func (s *state) markLater() error {
	if s.unsaved == nil {
		return nil
	}
	return s.changeMark(func(*mark) {})
}

// mayBeLast are the files whose copy in the snapshot may be their last good one.
func (s *state) mayBeLast() map[string]bool {
	last := maps.Clone(s.unsure)
	for name, held := range s.refused {
		last[name] = last[name] || held
	}
	return last
}

// renamed follows a snapshot whose manifest was written anew; now is "" for one that is
// gone.
func (s *state) renamed(former, now string) {
	if s.left && s.found == former {
		s.found, s.left = now, now != ""
	}
	if s.ours == former {
		s.ours = now
	}
}

// takeOver brings the store name onto the marker when the daemon made it since [Begin]:
// the next start then goes on with it as with the others. Whatever lay in the directory
// when Begin decided stays off, whoever opened it, for it may be older than what a peer
// remembers; the start that names it raises its numbers.
func (s *state) takeOver(ctx context.Context, name string) error {
	_ = s.markLater()
	m, _, err := s.readMarker()
	if err != nil {
		return err
	}
	live := filepath.Join(s.dir, name)
	if there, err := storeseam.FileExists(live); err != nil {
		return err
	} else if !there {
		return fmt.Errorf("%w: %s", store.ErrNoStore, name)
	}
	if slices.Contains(m.Taken, name) {
		return nil
	}
	info, err := os.Stat(live)
	if err != nil {
		return err
	}
	if lay, there := s.lay[name]; there && lay == nil {
		return nil
	}
	// Under another name it was renamed, or is a new one with the file number of a store
	// that is gone without a [Directory.Forget]. Nothing tells the two apart once the role has
	// written to it, and a step too many costs less than numbers that go back.
	for _, lay := range s.lay {
		if lay != nil && os.SameFile(lay, info) {
			return nil
		}
	}
	// A name on the marker without a store behind it would answer for whatever file
	// comes to lie there.
	text, err := setUp(ctx, live)
	if err != nil {
		return err
	}
	if text == storeseam.MarkCopy { // somebody put it there
		return nil
	}
	id := ""
	if first, _, _ := strings.Cut(text, " "); first != storeseam.MarkRestored {
		id = first
	}
	if err := syncFolder(s.dir); err != nil {
		return err
	}
	if err := s.steps.before("mark " + name); err != nil {
		return err
	}
	return s.changeMark(func(m *mark) { m.take(name); m.start(name, id); m.Forgetting = without(m.Forgetting, name) })
}

// setUp returns the mark of a store ([storeseam.StartMark]), and [store.ErrNoStore] for a
// database no role has set one up in.
func setUp(ctx context.Context, file string) (mark string, err error) {
	db, err := store.OpenSQLite(file)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	st, err := store.Inspect(ctx, db)
	if err == nil && !st.Initialized {
		err = fmt.Errorf("%w: %s", store.ErrNoStore, filepath.Base(file))
	}
	if err != nil {
		return "", err
	}
	mark, _, err = storeseam.StartMark(ctx, db)
	return mark, err
}

// forget takes name off the marker, and then removes its copies. The marker says that
// they are about to go, so that a start ends what was cut short.
func (s *state) forget(name string) error {
	delete(s.waiting, name)
	delete(s.refused, name)
	delete(s.safe, name)
	delete(s.kept, name)
	delete(s.unsure, name)
	if s.taking {
		s.spoilt = fmt.Errorf("backup: %s was forgotten meanwhile", name)
	}
	if err := s.steps.before("unmark " + name); err != nil {
		return err
	}
	m, _, err := s.readMarker()
	errs := []error{err}
	change := func(f func(*mark)) {
		if err := s.changeMark(f); err != nil && !errors.Is(err, ErrNotBegun) {
			errs = append(errs, err)
		}
	}
	// What was the daemon's own stays so where it goes on with the file after a reset, and
	// what is gone is not what comes to lie there.
	if there, err := exists(filepath.Join(s.dir, name)); err == nil && !there || slices.Contains(m.Taken, name) {
		delete(s.lay, name)
	}
	change(func(m *mark) { m.drop(name); m.Forgetting = with(m.Forgetting, name) })
	if err := s.steps.before("remove the copies of " + name); err != nil {
		return err
	}
	if err := s.removeCopies(name, s.stores[name].Former); err != nil {
		errs = append(errs, err)
	} else {
		change(func(m *mark) { m.Forgetting = without(m.Forgetting, name) })
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("backup: forget %s: %w", name, err)
	}
	return nil
}

// removeCopies removes every copy of name the package keeps.
func (s *state) removeCopies(name, former string) error {
	inTheMaking := dirNew
	if s.taking {
		inTheMaking = filepath.Join(dirNew, name) // the rest goes as the Take ends
	}
	errs := []error{
		removeFile(filepath.Join(s.dir, BeforeMigration, name)),
		removeFile(filepath.Join(s.dir, inTheMaking)),
		removeFile(filepath.Join(s.dir, dirOld)),
		removeFile(filepath.Join(s.dir, asideOld)),
	}
	for _, aside := range []string{SetAside, asideNew} {
		errs = append(errs, removeFile(filepath.Join(s.dir, aside, name)), removeFile(filepath.Join(s.dir, aside, asidePart+name)))
	}
	if former != "" {
		errs = append(errs, s.dropFormer(former))
	}
	snap, err := readSnapshot(s.dir)
	if err != nil || snap == nil {
		return errors.Join(append(errs, err)...)
	}
	if snap.err == nil {
		id, err := snap.drop(s.mayBeLast(), func(e manifestEntry) bool { return e.Name == name })
		s.renamed(snap.id, id)
		errs = append(errs, err)
	}
	// Also one the manifest does not name, or whose manifest cannot be read.
	return errors.Join(append(errs, removeFile(filepath.Join(snap.dir, name)))...)
}

// dropFormer removes the former snapshot name. A store made later may get the number its
// file had, and is none that lay there.
func (s *state) dropFormer(name string) error {
	err := removeFile(filepath.Join(s.dir, name))
	if err == nil {
		delete(s.lay, name)
	}
	return err
}

// whatLies are the files of the folder dir that may be stores, by name, nil for one that
// cannot be looked at. The package's own and the companions of a store are none: they come
// and go, and a file system gives the number of one that is gone to the next that is made.
func whatLies(dir string) (map[string]fs.FileInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	lie := map[string]fs.FileInfo{}
	for _, e := range entries {
		if checkName(e.Name()) != nil {
			continue
		}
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
