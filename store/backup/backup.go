// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/atomicfile"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// Store names one store of the directory: a SQLite file a node or a controller keeps.
type Store struct {
	// Name is the store's file in the directory.
	Name string
	// Former is the file in which a host kept the store's snapshot before it used this
	// package, "" for none. A start takes it where the store is missing.
	Former string
}

// File names a plain file that belongs to the stores, a host's settings for one. The
// host replaces it by a rename, so that whoever reads it reads one content.
type File struct {
	// Name is the file in the directory.
	Name string
	// Check returns nil for a content the host can start from; nil takes every one that
	// is not empty. It is asked about a snapshot's file, and about the live one only
	// where a snapshot lies beside it.
	Check func(data []byte) error
}

// Set is what belongs together in the directory.
type Set struct {
	Stores []Store
	Files  []File
}

// Source is the file a store or a plain file starts from.
type Source int

// The sources.
const (
	// None: there is no file; the role sets a new store up, or refuses
	// ([store.ErrNoStore]).
	None Source = iota
	// Live is the file that lay in the directory.
	Live
	// Snapshot is the one in [Dir].
	Snapshot
	// FormerSnapshot is [Store].Former.
	FormerSnapshot
)

func (s Source) String() string {
	return [...]string{"none", "live", "snapshot", "former snapshot"}[s]
}

// Reason is why [Begin] decided as it did.
type Reason int

// The reasons.
const (
	// New: nothing there, and no sign that there ever was.
	New Reason = iota
	// Running: the directory is the daemon's own. Whether the live store opens is the
	// role's to say.
	Running
	// AtRest: a directory without the marker and without a snapshot: the archive of a
	// daemon that was not serving, a copied directory, or the first start of a release
	// with this package; or a store that the marker does not list, because no start
	// named it until now. The live store is whole, and its numbers go on as after a
	// restore, for the daemon may have gone on since the archive was made.
	AtRest
	// SnapshotLeft: the directory is the daemon's own, the live file is sound, and the
	// snapshot is one whose backup did not remove it.
	SnapshotLeft
	// Restored: the directory came out of an archive that holds a snapshot.
	Restored
	// NotInSnapshot: as Restored, for a file the snapshot does not hold, one made
	// between the snapshot and the copy. It is whole, and goes on as with AtRest.
	NotInSnapshot
	// RestoredInPlace: the live file is missing or empty in the daemon's own directory,
	// and a snapshot a backup left has it.
	RestoredInPlace
	// RestoredOverDamaged: as RestoredInPlace, for a live file that is damaged. That it
	// was is worth an error in the log.
	RestoredOverDamaged
	// RestoredFormer: the live store is missing and [Store].Former is there.
	RestoredFormer
	// Missing: there is no live file in a directory the daemon ran on, and nothing to
	// take in its place.
	Missing
	// Refused: see [Decision].Err.
	Refused
)

func (r Reason) String() string {
	return [...]string{
		"new", "running", "at rest", "snapshot left", "restored", "not in the snapshot",
		"restored in place", "restored over a damaged file", "restored from a former snapshot", "missing", "refused",
	}[r]
}

// Decision is what [Begin] did with one file of the directory.
type Decision struct {
	// Name is the file; Store tells a store from a plain file.
	Name  string
	Store bool
	// Source is the file it starts from, and Reason why.
	Source Source
	Reason Reason
	// Err is why this file cannot start, with Reason Refused: it is as it was. The
	// others can.
	Err error
	// SetAside reports that the file this one replaced is in [SetAside], under its name.
	SetAside bool
	// SnapshotTime and LiveTime are the times of the snapshot and of the live file before
	// it was replaced; zero where there is none.
	SnapshotTime, LiveTime time.Time
	// NumbersErr is why the numbers of a live store that may be an older copy could not be
	// raised, a full disk for one. The store starts with those it has, and a peer may have
	// seen them: worth an error in the log. Each start tries again.
	NumbersErr error
	// ModeErr is why a file or folder the start took over could not be made its owner's
	// alone: others on the machine may read the keys in it.
	ModeErr error
	// Dropped are the copies of a sealed store that held its secrets in clear, as paths in
	// the directory: they are gone, and with them the way back to a release or a
	// configuration without the sealing. One that could not be read counts as such a
	// copy. DropErr is why one that had to go is still there; each start tries again.
	Dropped []string
	DropErr error
	// Copy is the copy of the store made because its open will migrate the schema, as a
	// path in the directory, "" where none is due. CopyErr is why one that was due could
	// not be made, a disk without the room for one: the migration goes on, and has no way
	// back. A daemon says so in its log.
	Copy    string
	CopyErr error
}

// Directory is a data directory a start has decided on. Its methods may be called from
// any goroutine, also from a callback of a role: none waits for a [Directory.Take] that
// runs.
type Directory struct {
	dir string

	mu     sync.Mutex
	stores map[string]Store
	files  []File
	// waiting are the stores [Directory.Opened] has not been told of.
	waiting map[string]bool
	// refused are the files that could not start; true for one that may have its last
	// copy in the snapshot Begin found.
	refused map[string]bool
	// found is the id of the snapshot [Begin] found, "" once it is gone or a backup
	// replaced it: the snapshot of a backup that runs is not [Directory.Opened]'s to
	// remove. left reports that there is one.
	found string
	left  bool
	// unmarked is the marker that could not be written, which the next [Directory.Take]
	// has to; nil once it is there.
	unmarked *mark
	// taking: a Take runs. spoilt is why it must not end in a snapshot.
	taking bool
	spoilt error
}

// Begin decides, before any store of dir is opened, which file each of set starts from,
// restores those a snapshot wins for, sets aside what they replace, copies a store whose
// schema the open will migrate, and writes [Marker]. A live store it starts from without
// the marker may be that of an older archive: it is checked whole, and its numbers go on
// above those a peer remembers, by the step of [store.Restore], once for the decision. The
// copies of a store whose factory reset was begun go: the next start of the role ends it.
// The decisions are for the host to
// log; their order is that of set.
//
// A directory without the marker whose snapshot does not hold what its manifest says, or
// holds a plain file its check refuses, is [ErrMismatch]: nothing is changed, and neither
// the snapshot nor the live files beside it, which may be torn, are taken for the store. Whoever knows that the live ones are
// whole removes [Dir] and starts again. Any other error says that the decision is not
// through; the next Begin makes it again.
//
// A snapshot that wins does so for every file it holds, those that set does not name
// included: a host whose settings say which stores it has names, after a restore, those
// of the restored settings. A store that lies there and is named nowhere is not looked
// at.
//
// Begin holds the instance lock of every store it decides on and refuses with a
// [*store.LockError] while one is open. In a directory of the daemon's own without a
// snapshot it reads, and writes nothing that an open of the stores would not.
func Begin(ctx context.Context, dir string, set Set) (*Directory, []Decision, error) {
	return begin(ctx, dir, set, nil)
}

// errInterrupted ends a start at a step a test named, as the end of the process there
// would.
var errInterrupted = errors.New("backup: interrupted")

// steps is told each step of a start before it runs, those of each [store.Restore]
// included; an answer of true ends the start there. nil, outside the tests, ends none.
type steps func(step string) (interrupt bool)

func (s steps) before(step string) error {
	if s != nil && s(step) {
		return fmt.Errorf("%w before %s", errInterrupted, step)
	}
	return nil
}

// beginning is a [Begin] that is under way.
type beginning struct {
	dir    string
	steps  steps
	cut    bool // steps ended the start
	checks map[string]func([]byte) error
	held   map[string]*storeseam.Held
	snap   *snapshot
	// marked: the marker is there. mark is its content, or that of the decision under
	// way: again says that a start that was cut short made it, named that its name is on
	// the disk, and unnamed why it is not.
	marked, again, named bool
	mark                 mark
	unnamed              error
	// took are the files the daemon has taken over ([mark].Taken).
	took map[string]bool
	// modeErr is why the snapshot is not its owner's alone.
	modeErr error
}

// item is one file under decision.
type item struct {
	Decision
	former string
	// from is the file that replaces the live one, "" for none.
	from string
}

func begin(ctx context.Context, dir string, set Set, steps steps) (d *Directory, out []Decision, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("backup: begin: %w", err)
		}
	}()
	items, err := itemsOf(set)
	if err != nil {
		return nil, nil, err
	}
	b := &beginning{dir: dir, checks: map[string]func([]byte) error{}, held: map[string]*storeseam.Held{}, took: map[string]bool{}}
	if steps != nil {
		b.steps = func(step string) bool {
			b.cut = b.cut || steps(step)
			return b.cut
		}
	}
	defer b.release()
	for _, f := range set.Files {
		b.checks[f.Name] = f.Check
	}
	if err := b.look(ctx, items); err != nil {
		return nil, nil, err
	}
	if items, err = b.decide(ctx, items); err != nil {
		return nil, nil, err
	}
	b.ownersAlone(items)
	if err := b.announce(items); err != nil {
		return nil, nil, err
	}
	if err := b.replace(ctx, items); err != nil {
		return nil, nil, err
	}
	if err := b.raise(ctx, items); err != nil {
		return nil, nil, err
	}
	d = &Directory{dir: dir, stores: map[string]Store{}, files: slices.Clone(set.Files), waiting: map[string]bool{}, refused: map[string]bool{}, left: b.snap != nil}
	for _, s := range set.Stores {
		d.stores[s.Name], d.waiting[s.Name] = s, true
	}
	if b.snap != nil {
		d.found = b.snap.id
	}
	if err := b.write(d, items); err != nil {
		return nil, nil, err
	}
	if err := b.steps.before("keep what is set aside"); err != nil {
		return nil, nil, err
	}
	b.keepAside(items)
	out = make([]Decision, len(items))
	for i, it := range items {
		if it.Store && it.Source != None {
			b.beforeOpen(ctx, d, it)
		}
		if it.Reason == Refused {
			d.refused[it.Name] = b.snap.mayHold(it.Name)
		}
		out[i] = it.Decision
	}
	return d, out, nil
}

// itemsOf are the files of set, each name once.
func itemsOf(set Set) ([]*item, error) {
	var items []*item
	seen := map[string]bool{}
	add := func(it *item) error {
		for _, name := range []string{it.Name, it.former} {
			if name == "" && it.Name != "" {
				continue
			}
			if err := checkName(name); err != nil {
				return err
			}
			if seen[name] {
				return fmt.Errorf("%w: %q is named twice", ErrName, name)
			}
			seen[name] = true
		}
		items = append(items, it)
		return nil
	}
	for _, s := range set.Stores {
		if err := add(&item{Decision: Decision{Name: s.Name, Store: true}, former: s.Former}); err != nil {
			return nil, err
		}
	}
	for _, f := range set.Files {
		if err := add(&item{Decision: Decision{Name: f.Name}}); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (b *beginning) path(name string) string { return filepath.Join(b.dir, name) }

// hold takes the instance lock of the store name.
func (b *beginning) hold(name string) error {
	if b.held[name] != nil {
		return nil
	}
	h, err := storeseam.Hold(b.path(name))
	if err != nil {
		return err
	}
	b.held[name] = h
	return nil
}

func (b *beginning) release() {
	for _, h := range b.held {
		h.Release()
	}
}

// look takes the locks and reads what lies in the directory.
func (b *beginning) look(ctx context.Context, items []*item) (err error) {
	if info, err := os.Stat(b.dir); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("backup: %s is no directory", b.dir)
	}
	for _, it := range items {
		if it.Store {
			if err := b.hold(it.Name); err != nil {
				return err
			}
		}
	}
	if err := b.readMarks(); err != nil {
		return err
	}
	// What a take or a removal that was cut short left has no name a start reads.
	for _, name := range []string{dirNew, dirOld, asideOld} {
		_ = os.RemoveAll(b.path(name))
	}
	if b.snap, err = readSnapshot(b.dir); err != nil {
		return err
	}
	b.nameDecision()
	if b.snap == nil {
		return nil
	}
	b.modeErr = b.snap.ownersAlone(b.dir)
	if err := b.snap.verify(ctx, b.checks); err != nil {
		return err
	}
	if b.marked {
		return nil
	}
	if err := b.snap.mismatch(); err != nil {
		return err
	}
	for _, e := range b.snap.manifest.Files {
		if e.Store {
			if err := b.hold(e.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// decide fills each item in, and adds those a winning snapshot holds and the host did
// not name. It changes nothing.
func (b *beginning) decide(ctx context.Context, items []*item) ([]*item, error) {
	wins := b.snap != nil && !b.marked
	named := map[string]bool{}
	for _, it := range items {
		named[it.Name] = true
		if wins {
			if e, ok := b.snap.manifest.entry(it.Name); ok && e.Store != it.Store {
				return nil, refusal(it.Name, errors.New("backup: the manifest has it as a file of the other kind"))
			}
		}
	}
	if wins {
		for _, e := range b.snap.manifest.Files {
			if !named[e.Name] {
				items = append(items, &item{Decision: Decision{Name: e.Name, Store: e.Store}})
			}
		}
	}
	for _, it := range items {
		if err := b.decideOne(ctx, it); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (b *beginning) decideOne(ctx context.Context, it *item) error {
	it.LiveTime = b.liveTime(it.Name)
	inSnapshot := false
	if b.snap != nil {
		if _, ok := b.snap.manifest.entry(it.Name); ok {
			inSnapshot, it.SnapshotTime = true, b.snap.manifest.Time
		}
	}
	if inSnapshot && !b.marked {
		it.Source, it.Reason, it.from = Snapshot, Restored, filepath.Join(b.snap.dir, it.Name)
		return nil
	}
	formerThere := false
	if !inSnapshot {
		var err error
		if formerThere, err = b.lookAtFormer(it); err != nil {
			return err
		}
	}
	beside := formerThere || b.snap != nil
	state, err := b.liveState(ctx, it, beside || !b.taken(it.Name))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case err != nil: // nobody knows what the live file is, so it is not replaced
		it.Reason, it.Err = Refused, fmt.Errorf("backup: %s: %w", it.Name, err)
	case state == sound:
		it.Source, it.Reason = Live, b.whyLive(it, beside)
	case formerThere && state == missing:
		it.Source, it.Reason, it.from = FormerSnapshot, RestoredFormer, b.path(it.former)
	case formerThere:
		it.Reason, it.Err = Refused, fmt.Errorf("backup: %s is damaged; %s is the snapshot of an earlier release beside it", it.Name, it.former)
	case state == damaged && b.snap == nil:
		it.Reason, it.Err = Refused, fmt.Errorf("backup: %s is damaged, and the directory holds no snapshot of it", it.Name)
	case state == damaged && !b.marked: // the snapshot does not hold it
		it.Reason, it.Err = Refused, b.snap.refuse(it.Name)
	case state == missing && b.marked && !inSnapshot && (!it.Store || !b.taken(it.Name) && !b.snap.mayHold(it.Name)):
		// A plain file there was none of when the snapshot was made, or nothing says that
		// there was; or a store nobody has seen here.
		it.Reason = b.whyMissing(it.Name)
	case b.snap != nil && b.marked:
		if err := b.snap.refuse(it.Name); err != nil {
			it.Reason, it.Err = Refused, err
			break
		}
		it.Source, it.Reason, it.from = Snapshot, RestoredInPlace, filepath.Join(b.snap.dir, it.Name)
		if state == damaged {
			it.Reason = RestoredOverDamaged
		}
	default:
		it.Reason = b.whyMissing(it.Name)
	}
	return nil
}

// whyMissing is the reason of a file that is not there and has nothing to come from.
func (b *beginning) whyMissing(name string) Reason {
	if b.taken(name) {
		return Missing
	}
	return New
}

// ownersAlone takes the access of others from the stores a start takes over, before the
// first of them is linked into the folder of what is set aside.
func (b *beginning) ownersAlone(items []*item) {
	for _, it := range items {
		if it.Store && !b.taken(it.Name) {
			path := b.held[it.Name].Path
			for _, p := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
				it.ModeErr = errors.Join(it.ModeErr, ownersAlone(b.dir, p))
			}
			if it.former != "" {
				it.ModeErr = errors.Join(it.ModeErr, ownersAlone(b.dir, b.path(it.former)))
			}
		}
		if b.snap.mayHold(it.Name) {
			it.ModeErr = errors.Join(it.ModeErr, b.modeErr)
		}
		if it.ModeErr != nil {
			it.ModeErr = fmt.Errorf("backup: take the access of others from %s: %w", it.Name, it.ModeErr)
		}
	}
}

// lookAtFormer reports whether the former snapshot of it is there, and takes its time.
func (b *beginning) lookAtFormer(it *item) (there bool, err error) {
	if it.former == "" {
		return false, nil
	}
	if there, err = holdsSomething(b.path(it.former)); there {
		it.SnapshotTime = modTime(b.path(it.former))
	}
	return there, err
}

// whyLive is the reason of a store that goes on with its live file; beside reports
// that a snapshot lies there.
func (b *beginning) whyLive(it *item, beside bool) Reason {
	switch {
	case b.snap != nil && !b.marked:
		return NotInSnapshot
	case beside:
		return SnapshotLeft
	case b.taken(it.Name):
		return Running
	}
	return AtRest
}

// liveness is what a live file is good for.
type liveness int

const (
	missing liveness = iota // or empty
	damaged
	sound
)

// liveState judges the live file, whole where a snapshot lies beside it or the daemon has
// not taken it over. Of its own one it looks at the size: there is nothing to take in its
// place, and the role's own open judges it.
func (b *beginning) liveState(ctx context.Context, it *item, whole bool) (liveness, error) {
	path := b.path(it.Name)
	if there, err := holdsSomething(path); err != nil || !there {
		return missing, err
	}
	if !whole {
		return sound, nil
	}
	if !it.Store {
		data, err := os.ReadFile(path) //nolint:gosec // a checked name in the host's directory
		if err != nil {
			return missing, err
		}
		if check := b.checks[it.Name]; check != nil && check(data) != nil {
			return damaged, nil //nolint:nilerr // the answer, not a failure
		}
		return sound, nil
	}
	db, err := b.held[it.Name].Open()
	if err != nil {
		return missing, err
	}
	intact, empty, err := storeseam.CheckStore(ctx, db)
	err = errors.Join(err, db.Close())
	switch {
	case err != nil:
		return missing, err
	case !intact:
		return damaged, nil
	case empty: // begun, and never set up
		return missing, nil
	}
	return sound, nil
}

// liveTime is the time of the latest change of the live file name: for a store, of the
// file a symbolic link leads to, beside which its log lies.
func (b *beginning) liveTime(name string) time.Time {
	live := b.path(name)
	if h := b.held[name]; h != nil {
		live = h.Path
	}
	return modTime(live, live+"-wal")
}

// modTime is the time of the latest change of the files that are there.
func modTime(paths ...string) (t time.Time) {
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && info.ModTime().After(t) {
			t = info.ModTime()
		}
	}
	return t
}

// replace puts the files that win in the place of the live ones, which it sets aside
// first. In the daemon's own directory a file that cannot be replaced is refused, and
// the others start; in one without the marker the next start goes on.
func (b *beginning) replace(ctx context.Context, items []*item) error {
	for _, it := range items {
		if it.from == "" {
			continue
		}
		err := b.replaceOne(ctx, it)
		switch {
		case err == nil:
		case ctx.Err() != nil || b.cut || !b.marked:
			return err
		default:
			it.Source, it.Reason, it.Err = None, Refused, fmt.Errorf("backup: %s: %w", it.Name, err)
		}
	}
	return nil
}

func (b *beginning) replaceOne(ctx context.Context, it *item) error {
	path := b.path(it.Name)
	if it.Store {
		path = b.held[it.Name].Path
	} else {
		path = resolved(path)
	}
	if b.again {
		if done, err := b.isReplaced(ctx, it, path); err != nil || done {
			return err
		}
	}
	if err := b.setAside(ctx, it, path); err != nil {
		return fmt.Errorf("set aside: %w", err)
	}
	if err := b.steps.before("replace " + it.Name); err != nil {
		return err
	}
	if !it.Store {
		return copyFile(ctx, it.from, path)
	}
	return b.held[it.Name].Restore(ctx, it.from, b.mark.Decision, b.steps)
}

// isReplaced reports whether a start that was cut short has put the file in place: its
// numbers are not raised again, and it is not what is to be set aside.
func (b *beginning) isReplaced(ctx context.Context, it *item, path string) (done bool, err error) {
	if it.Store {
		done, err = b.held[it.Name].RestoredFor(ctx, b.mark.Decision)
	} else if e, ok := b.snap.manifest.entry(it.Name); ok {
		size, sum, hashErr := hashFile(ctx, path)
		done = hashErr == nil && size == e.Size && sum == e.SHA256
		err = ctx.Err()
	}
	if err != nil || !done {
		return false, err
	}
	it.SetAside, err = exists(filepath.Join(b.path(asideNew), it.Name))
	return true, err
}

// raise raises the numbers of the live stores the daemon has not taken over.
func (b *beginning) raise(ctx context.Context, items []*item) error {
	for _, it := range items {
		if !it.Store || it.Source != Live || b.taken(it.Name) {
			continue
		}
		if err := b.steps.before("raise the numbers of " + it.Name); err != nil {
			return err
		}
		err := b.unnamed
		if err == nil {
			err = b.raiseOne(ctx, it.Name)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			it.NumbersErr = fmt.Errorf("backup: raise the numbers of %s: %w", it.Name, err)
		}
	}
	return nil
}

func (b *beginning) raiseOne(ctx context.Context, name string) error {
	db, err := b.held[name].Open()
	if err != nil {
		return err
	}
	return errors.Join(storeseam.Raise(ctx, db, b.mark.Decision), db.Close())
}

// Opened tells that the store name opened and its schema is current. What a start
// restores it from goes: its part of the snapshot [Begin] found, with the plain files,
// and its [Store].Former. The snapshot of a backup that runs stays.
//
// When the role sealed the store, or a signer took the root key of its certificate
// authority, the copies that hold the secrets in clear go too: dropped names them, as
// [Decision].Dropped does for a start that finds such copies.
//
// A host calls it for each store it opens, once the role is built. For one [Begin] refused
// it is [ErrRefused], and nothing goes.
func (d *Directory) Opened(ctx context.Context, name string) (dropped []string, err error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, refused := d.refused[name]; refused {
		return nil, fmt.Errorf("%w: %s", ErrRefused, name)
	}
	delete(d.waiting, name)
	var errs []error
	if former := d.stores[name].Former; former != "" {
		errs = append(errs, removeFile(filepath.Join(d.dir, former)))
	}
	errs = append(errs, removeFile(filepath.Join(d.dir, BeforeMigration, name, migrating)))
	if d.left {
		errs = append(errs, d.openedLeft(name))
	}
	dropped, err = d.dropClearOpened(ctx, name)
	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		return dropped, fmt.Errorf("backup: %s opened: %w", name, err)
	}
	return dropped, nil
}

// openedLeft takes name out of the snapshot Begin found.
func (d *Directory) openedLeft(name string) error {
	s, err := readSnapshot(d.dir)
	if err != nil {
		return err
	}
	if s == nil || s.id != d.found {
		d.left = false
		return nil
	}
	if s.err != nil { // what it holds is unknown: it goes once every store has opened
		if len(d.waiting) > 0 || len(d.lastCopies()) > 0 {
			return nil
		}
		d.left = false
		return dropFolder(d.dir, Dir, dirOld)
	}
	id, err := s.drop(d.refused, func(e manifestEntry) bool { return !e.Store && !d.refused[e.Name] || e.Name == name })
	d.found, d.left = id, id != ""
	return err
}

// drop takes the entries match names out of the snapshot, the manifest first, and the
// whole folder with the last store or file that keep holds. id is that of what is left,
// "" for nothing.
func (s *snapshot) drop(keep map[string]bool, match func(manifestEntry) bool) (id string, err error) {
	rest := s.manifest
	rest.Files = nil
	var gone []string
	stores := 0
	for _, e := range s.manifest.Files {
		switch {
		case match(e):
			gone = append(gone, e.Name)
			continue
		case e.Store || keep[e.Name]:
			stores++
		}
		rest.Files = append(rest.Files, e)
	}
	if stores == 0 {
		return "", dropFolder(filepath.Dir(s.dir), Dir, dirOld)
	}
	if len(gone) == 0 {
		return s.id, nil
	}
	if err := writeManifest(s.dir, rest); err != nil {
		return s.id, err
	}
	var errs []error
	for _, name := range gone {
		errs = append(errs, removeFile(filepath.Join(s.dir, name)))
	}
	now, err := readSnapshot(filepath.Dir(s.dir))
	if err != nil || now == nil {
		return "", errors.Join(append(errs, err)...)
	}
	return now.id, errors.Join(errs...)
}

// Forget removes every copy of the file name the package keeps, which hold a store's
// keys: in the snapshot, in [SetAside] and [BeforeMigration], and [Store].Former. For a
// store that was reset or whose node is deleted; the file itself is the caller's. The
// blocks the copies were on are the file system's, and are not overwritten.
//
// A [Directory.Take] that runs fails for it, and leaves nothing.
func (d *Directory) Forget(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.forget(name)
}

func (d *Directory) forget(name string) error {
	delete(d.waiting, name)
	delete(d.refused, name)
	inTheMaking := dirNew
	if d.taking {
		d.spoilt = fmt.Errorf("backup: %s was forgotten meanwhile", name)
		inTheMaking = filepath.Join(dirNew, name) // the rest goes as the Take ends
	}
	errs := []error{
		removeFile(filepath.Join(d.dir, BeforeMigration, name)),
		removeFile(filepath.Join(d.dir, inTheMaking)),
		removeFile(filepath.Join(d.dir, dirOld)),
		removeFile(filepath.Join(d.dir, asideOld)),
	}
	for _, aside := range []string{SetAside, asideNew} {
		errs = append(errs, removeFile(filepath.Join(d.dir, aside, name)), removeFile(filepath.Join(d.dir, aside, asidePart+name)))
	}
	if former := d.stores[name].Former; former != "" {
		errs = append(errs, removeFile(filepath.Join(d.dir, former)))
	}
	if s, err := readSnapshot(d.dir); err != nil {
		errs = append(errs, err)
	} else if s != nil {
		if s.err == nil {
			id, err := s.drop(d.refused, func(e manifestEntry) bool { return e.Name == name })
			errs = append(errs, err)
			if d.found == s.id {
				d.found, d.left = id, id != ""
			}
		}
		// Also one the manifest does not name, or whose manifest cannot be read.
		errs = append(errs, removeFile(filepath.Join(s.dir, name)))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("backup: forget %s: %w", name, err)
	}
	return nil
}

// Remove removes the snapshot: the hook after the copy, and the end of a daemon once
// its stores are closed. A [Directory.Take] that runs fails for it. What the snapshot
// holds of a store [Begin] refused stays, for it may be the last copy, until a start takes it or [Directory.Forget] gives it up.
func (d *Directory) Remove() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.taking {
		d.spoilt = errors.New("backup: the snapshot was removed meanwhile")
	}
	if len(d.lastCopies()) > 0 {
		return d.removeOthers()
	}
	d.found, d.left = "", false
	if err := dropFolder(d.dir, Dir, dirOld); err != nil {
		return fmt.Errorf("backup: remove the snapshot: %w", err)
	}
	return nil
}

// removeOthers takes all but the refused stores out of the snapshot.
func (d *Directory) removeOthers() error {
	s, err := readSnapshot(d.dir)
	if err == nil && s != nil && s.err == nil {
		d.found, err = s.drop(d.refused, func(e manifestEntry) bool { return !d.refused[e.Name] })
		d.left = d.found != ""
	}
	if err != nil {
		return fmt.Errorf("backup: remove the snapshot: %w", err)
	}
	return nil
}

// Standing reports whether a snapshot lies in dir: a backup is under way, or the hook
// after it did not run.
func Standing(dir string) (bool, error) { return exists(filepath.Join(dir, Dir)) }

// removeFile removes the file or folder at path, which need not be there, and brings
// that to the disk.
func removeFile(path string) error {
	if there, err := exists(path); err != nil || !there {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	if err := syncFolder(filepath.Dir(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Snapshotter writes a consistent copy of one store to path. The SnapshotStore methods
// of a node and of a controller are one.
type Snapshotter func(ctx context.Context, path string) error

// Closed is the Snapshotter of a store no role has open. It opens the file, which plays
// back what a kill left, and copies it with [store.Snapshot]. A store that is missing or
// empty is [store.ErrNoStore].
func (d *Directory) Closed(name string) Snapshotter {
	return func(ctx context.Context, path string) (err error) {
		if err := checkName(name); err != nil {
			return err
		}
		live := filepath.Join(d.dir, name)
		if there, err := storeseam.FileExists(live); err != nil {
			return err
		} else if !there {
			return fmt.Errorf("%w: %s", store.ErrNoStore, name)
		}
		db, err := store.OpenSQLite(live, "journal_mode(WAL)")
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, db.Close()) }()
		return store.Snapshot(ctx, db, path)
	}
}

// ErrNotBegun is a [Directory.Take] in a directory whose marker is gone: it was replaced
// under the daemon, and is to be started on first.
var ErrNotBegun = errors.New("backup: the directory has not been started on since it was restored")

// ErrRefused is a call about a store or file [Begin] refused ([Decision].Err): a
// [Directory.Opened] for it, and a [Directory.Take] while the snapshot Begin found holds
// what may be its last copy, which the new one would replace. The next start that takes
// it, or [Directory.Forget], ends that.
var ErrRefused = errors.New("backup: the start refused it")

// ErrTaking is a [Directory.Take] while another one runs.
var ErrTaking = errors.New("backup: a snapshot is being made")

// lastCopies names the refused files the snapshot may hold the last copy of.
func (d *Directory) lastCopies() (names []string) {
	for name, held := range d.refused {
		if held {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// Take writes the snapshot of a backup: the hook before the copy. Each of stores is
// written by its Snapshotter, and the plain files of the set that are there are copied,
// each checked ([File].Check) so that a start can take it. The snapshot appears as a
// whole. One an earlier backup left goes first, so an error leaves none: an archive that
// is made all the same is that of a daemon without a hook, and does not bring an old
// snapshot back.
//
// stores are those the directory has at the moment, whether [Begin] knew them or not. A
// store left out is not in the snapshot, and a start from the archive takes its live
// copy, if that is whole ([NotInSnapshot]).
//
// Take waits for the Snapshotters, and nothing else waits for Take: a second one is
// [ErrTaking].
func (d *Directory) Take(ctx context.Context, stores map[string]Snapshotter) (err error) {
	for name, write := range stores {
		if err := checkName(name); err != nil {
			return fmt.Errorf("backup: take: %w", err)
		}
		if write == nil {
			return fmt.Errorf("backup: take: %s has no Snapshotter", name)
		}
	}
	if err := d.beginTake(stores); err != nil {
		return fmt.Errorf("backup: take: %w", err)
	}
	m, err := d.fillTake(ctx, stores)
	if err := d.endTake(m, err); err != nil {
		return fmt.Errorf("backup: take: %w", err)
	}
	return nil
}

// beginTake makes the folder of a new snapshot, and removes the one that lies there.
func (d *Directory) beginTake(stores map[string]Snapshotter) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.taking {
		return ErrTaking
	}
	for _, f := range d.files {
		if _, both := stores[f.Name]; both {
			return fmt.Errorf("%w: %q is a store and a plain file", ErrName, f.Name)
		}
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
	d.found, d.left = "", false
	folder := filepath.Join(d.dir, dirNew)
	if err := errors.Join(dropFolder(d.dir, Dir, dirOld), os.RemoveAll(folder), os.Mkdir(folder, 0o700)); err != nil {
		return err
	}
	d.taking, d.spoilt = true, nil
	return nil
}

// fillTake writes the files of the snapshot. It calls the host, and holds no lock.
func (d *Directory) fillTake(ctx context.Context, stores map[string]Snapshotter) (manifest, error) {
	folder := filepath.Join(d.dir, dirNew)
	m := manifest{Format: manifestFormat, Time: clock.System{}.Now().UTC()}
	add := func(name string, isStore bool) error {
		size, sum, err := hashFile(ctx, filepath.Join(folder, name))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		m.Files = append(m.Files, manifestEntry{Name: name, Store: isStore, Size: size, SHA256: sum})
		return nil
	}
	for name, write := range stores {
		path := filepath.Join(folder, name)
		if err := write(ctx, path); err != nil {
			return m, fmt.Errorf("%s: %w", name, err)
		}
		if err := errors.Join(os.Chmod(path, 0o600), syncFile(path, os.O_RDWR)); err != nil {
			return m, fmt.Errorf("%s: %w", name, err)
		}
		if err := add(name, true); err != nil {
			return m, err
		}
	}
	for _, f := range d.files {
		if err := d.takeFile(ctx, f, folder); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return m, fmt.Errorf("%s: %w", f.Name, err)
		}
		if err := add(f.Name, false); err != nil {
			return m, err
		}
	}
	slices.SortFunc(m.Files, func(a, b manifestEntry) int { return strings.Compare(a.Name, b.Name) })
	return m, nil
}

// endTake gives the snapshot its name, or removes what there is of it.
func (d *Directory) endTake(m manifest, err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.taking = false
	folder := filepath.Join(d.dir, dirNew)
	if err = errors.Join(d.spoilt, err); err == nil {
		err = writeManifest(folder, m)
	}
	if err == nil {
		err = replaceFolder(d.dir, dirNew, Dir, dirOld)
	}
	if err != nil {
		return errors.Join(err, os.RemoveAll(folder))
	}
	return nil
}

// takeFile copies the plain file f into folder; [fs.ErrNotExist] for none.
func (d *Directory) takeFile(ctx context.Context, f File, folder string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(d.dir, f.Name)) //nolint:gosec // a checked name in the host's directory
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fs.ErrNotExist // as a start takes it
	}
	if f.Check != nil {
		if err := f.Check(data); err != nil {
			return err
		}
	}
	return atomicfile.WriteFile(filepath.Join(folder, f.Name), data)
}
