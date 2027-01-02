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
	"time"

	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// Store names one store of the directory: a SQLite file a node or a controller keeps.
type Store struct {
	// Name is the store's file in the directory.
	Name string
	// Former is the file in which a host kept the store's snapshot before it used this
	// package, "" for none. A start takes it, if it is whole, where the store is missing
	// or damaged.
	Former string
}

// File names a plain file that belongs to the stores, a host's settings for one. The
// host replaces it by a rename, so that whoever reads it reads one content.
type File struct {
	// Name is the file in the directory.
	Name string
	// Check returns nil for a content the host can start from; nil takes every one that
	// is not empty. It is asked about a snapshot's file, and about the live one only
	// where a snapshot lies beside it. It calls neither [Begin] nor a method of
	// [Directory]: Begin asks it while it holds the directory, and both would wait forever.
	Check func(data []byte) error
}

// Set is what a start decides on. What a backup takes is given to [Directory.Take].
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
	// PutBack: the directory is the daemon's own, and the store is not the one its last
	// start left, but an older copy somebody put there. It is checked whole, and its
	// numbers are raised, as after a restore: worth a warning in the log, for what was
	// written since the copy is gone.
	PutBack
	// SnapshotLeft: the directory is the daemon's own, the live file is sound, and the
	// snapshot is one whose backup did not remove it.
	SnapshotLeft
	// Restored: the directory came out of an archive that holds a snapshot.
	Restored
	// RestoredOlder: as Restored, for a file the backup could not copy and whose live one
	// is missing or damaged. It starts from the copy of an earlier backup that the
	// snapshot carries, of [Decision].SnapshotTime: worth an error in the log.
	RestoredOlder
	// NotInSnapshot: as Restored, for a file the snapshot has no copy of its own moment
	// of: one made between the snapshot and the copy, or one the backup could not copy.
	// The live one is whole, and goes on as with AtRest.
	NotInSnapshot
	// RestoredInPlace: the live file is missing or empty in the daemon's own directory,
	// and a snapshot a backup left has it.
	RestoredInPlace
	// RestoredOverDamaged: as RestoredInPlace, for a live file that is damaged. That it
	// was is worth an error in the log.
	RestoredOverDamaged
	// RestoredFormer: the live store is missing and [Store].Former is there.
	RestoredFormer
	// RestoredFormerOverDamaged: as RestoredFormer, for a live store that is damaged. What
	// was written since the former snapshot was made is in the damaged file alone: worth
	// an error in the log.
	RestoredFormerOverDamaged
	// Missing: there is no live file, though a start or a backup has seen one, in a directory the daemon ran on, or the backup it
	// comes from could not copy it, and there is nothing to take in its place.
	Missing
	// Refused: see [Decision].Err.
	Refused
)

func (r Reason) String() string {
	return [...]string{
		"new", "running", "at rest", "put back", "snapshot left", "restored", "restored from an older snapshot", "not in the snapshot",
		"restored in place", "restored over a damaged file", "restored from a former snapshot",
		"restored from a former snapshot over a damaged file", "missing", "refused",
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
	// SetAside reports that the file this one replaced is in [SetAside], under its name. It
	// stays there until a later restore of the same one.
	SetAside bool
	// AsideInClear reports that a damaged file which is in [SetAside] may hold in clear
	// what the store that starts has sealed: its secrets, or the root key a signer keeps
	// now. It stays for this run of the process all the same, as what was written last is
	// in it alone. Whoever wants it copies it elsewhere: once the store has opened
	// ([Directory.Opened]) the next one drops it.
	AsideInClear bool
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
// runs, and only a [Begin] on the directory holds them up. Every Directory of a process
// on one data directory is the same one: it does not matter which of them is asked.
type Directory struct{ *state }

// Begin decides, before any store of dir is opened, which file each of set starts from,
// restores those a snapshot wins for, sets aside what they replace, copies a store whose
// schema the open will migrate, and writes [Marker]. A live store it starts from without
// the marker may be that of an older archive: it is checked whole, and its numbers go on
// above those a peer remembers, by the step of [store.Restore], once for the decision. The
// copies of a store whose factory reset was begun go: the next start of the role ends it.
// The decisions are for the host to
// log; their order is that of set. A file this or an earlier start restored has the Reason
// of that until [Directory.Opened] is called, for a plain file that of any store: a process
// may end before its host has logged them.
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
// [*store.LockError] while one is open, or while another process starts on the directory or
// makes its backup. A store whose lock cannot be had for another reason, a symbolic link that
// leads nowhere for one, is [Refused], and the others start; only where a snapshot is to
// restore it that is an error of Begin, for the next start would take the live file. Between those calls nothing keeps a second process off: one alone
// uses the package on a directory. In a directory of the daemon's own without a
// snapshot it writes one setting into each store and [Marker], by which the next start
// knows the store again ([PutBack]), and nothing else that an open of the stores would not.
func Begin(ctx context.Context, dir string, set Set) (*Directory, []Decision, error) {
	return begin(ctx, dir, set, nil)
}

// errInterrupted ends a call at a step a test named, as the end of the process there
// would.
var errInterrupted = errors.New("backup: interrupted")

// steps is told each step of a start, a take or a change of the marker before it runs,
// those of each [store.Restore] included; an answer of true ends the call there. nil, outside the tests, ends none.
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
	d      *Directory
	steps  steps
	cut    bool // steps ended the start
	checks map[string]func([]byte) error
	held   map[string]*storeseam.Held
	// lockless is why a store that is not in held could not be locked.
	lockless map[string]error
	snap     *snapshot
	lay      map[string]fs.FileInfo
	// marked: the marker is there. mark is its content, or that of the decision under
	// way, and onDisk what the disk has of it: again says that a start that was cut short
	// made it, named that it is there, and unnamed why what is about to change is not.
	marked, again, named bool
	mark, onDisk         mark
	unnamed              error
	// was are the files the daemon had taken over before this start.
	was []string
	// resumed is what a start that was cut short had begun to change.
	resumed map[string]change
	// started are the names this start draws for the stores, see started.go.
	started map[string]string
	// startedOnDisk is [mark].Started of the marker on the disk, where a later one of this
	// process could not be written.
	startedOnDisk map[string]string
	// inLog are those whose file does not carry it without the log.
	inLog map[string]bool
	// modeErr is why the snapshot is not its owner's alone.
	modeErr error
}

// item is one file under decision.
type item struct {
	Decision
	former string
	// from is the file that replaces the live one, "" for none.
	from string
	// unread: the live file could not be looked at, or is not to be opened.
	unread bool
	// putBack: the live store is not the one the last start left.
	putBack bool
	// restored is the mark by which the live store says that [store.Restore] put it there.
	restored string
	// again: an earlier start did it, see [mark].Untold.
	again bool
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
	known, err := stateOf(dir)
	if err != nil {
		return nil, nil, err
	}
	known.mu.Lock()
	defer known.mu.Unlock()
	release, err := known.lock()
	if err != nil {
		return nil, nil, err
	}
	defer release()
	d = &Directory{known}
	b := &beginning{dir: dir, d: d, checks: map[string]func([]byte) error{}, held: map[string]*storeseam.Held{}, lockless: map[string]error{}}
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
	b.drawStarts(items)
	if err := b.announce(items); err != nil {
		return nil, nil, err
	}
	if err := b.replace(ctx, items); err != nil {
		return nil, nil, err
	}
	if err := b.raise(ctx, items); err != nil {
		return nil, nil, err
	}
	if err := b.markStarts(ctx, items); err != nil {
		return nil, nil, err
	}
	if b.lay, err = whatLies(b.dir); err != nil { // without what the start took away
		return nil, nil, err
	}
	if err := b.write(items); err != nil {
		return nil, nil, err
	}
	b.tell(set, items)
	if err := b.steps.before("keep what is set aside"); err != nil {
		return nil, nil, err
	}
	b.keepAside(ctx, items)
	out = make([]Decision, len(items))
	for i, it := range items {
		if it.Store && it.Source != None {
			b.beforeOpen(ctx, it)
		}
		if it.Reason == Refused { // also by the reset that beforeOpen saw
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

// tryHold is hold for a store the others can start without. Only one that is open fails.
func (b *beginning) tryHold(name string) error {
	err := b.hold(name)
	if err == nil || errors.Is(err, store.ErrLocked) {
		return err
	}
	b.lockless[name] = err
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
			if err := b.tryHold(it.Name); err != nil {
				return err
			}
		}
	}
	if err := b.readMarks(); err != nil {
		return err
	}
	if !b.marked {
		b.d.reset()
	}
	// What a take or a removal that was cut short left has no name a start reads; the
	// folder of a take that runs is its own.
	left := []string{dirOld, asideOld}
	if !b.d.taking {
		if err := finishSwap(b.dir); err != nil {
			return err
		}
		left = append(left, dirNew)
	}
	for _, name := range left {
		_ = os.RemoveAll(b.path(name))
	}
	b.endForgets(items)
	if b.snap, err = readSnapshot(b.dir); err != nil {
		return err
	}
	b.nameSnapshot()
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
	for _, e := range b.snap.manifest.Missed {
		if e.Store {
			if err := b.tryHold(e.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// endForgets removes the copies of names a [Directory.Forget] that was cut short had
// given up, before one of them is restored. What cannot be removed stays on the marker.
func (b *beginning) endForgets(items []*item) {
	if !b.marked {
		return
	}
	for _, name := range b.mark.Forgetting {
		former := ""
		if i := slices.IndexFunc(items, func(it *item) bool { return it.Name == name }); i >= 0 {
			former = items[i].former
		}
		if b.d.removeCopies(name, former) == nil {
			b.mark.Forgetting = without(b.mark.Forgetting, name)
		}
	}
}

// tell brings what the process knows of the directory up to this start.
func (b *beginning) tell(set Set, items []*item) {
	d := b.d
	for _, s := range set.Stores {
		d.stores[s.Name], d.waiting[s.Name] = s, true
	}
	m, _, _ := d.readMarker() // one that cannot be read names none
	for name, info := range b.lay {
		if slices.Contains(m.Files, name) {
			continue // the host replaces it, and the number of the former one is free
		}
		if before, there := d.lay[name]; !there || before != nil {
			d.lay[name] = info
		}
	}
	for _, it := range items {
		delete(d.refused, it.Name)
		if it.Reason != Refused && it.Source != None {
			delete(d.unsure, it.Name)
		}
		if it.Reason == Refused {
			d.refused[it.Name] = b.snap.mayHold(it.Name)
		}
		switch {
		case !it.Store || it.Reason == Refused:
		case it.Source == None:
			delete(d.lay, it.Name) // empty at most: what comes to lie there is made since
		case it.NumbersErr != nil:
			d.lay[it.Name] = nil
		}
	}
	if b.snap == nil {
		d.found, d.ours, d.left = "", "", false
	} else if b.snap.id == "" || b.snap.id != d.ours {
		d.found, d.left = b.snap.id, true
	}
}

// decide fills each item in, and adds those a winning snapshot holds, or misses, and the
// host did not name. It changes nothing.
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
		for _, e := range b.snap.manifest.Missed {
			if !named[e.Name] {
				items = append(items, &item{Decision: Decision{Name: e.Name, Store: e.Store}})
			}
		}
	}
	for _, it := range items {
		it.LiveTime = b.liveTime(it.Name)
		if err := b.lockless[it.Name]; err != nil { // the role's open would fail on the same
			it.unread, it.Reason, it.Err = true, Refused, fmt.Errorf("backup: %s: %w", it.Name, err)
			continue
		}
		if err := b.lookForPutBack(ctx, it); err != nil {
			return nil, err
		}
		if it.Reason == Refused {
			continue
		}
		if err := b.decideOne(ctx, it); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (b *beginning) decideOne(ctx context.Context, it *item) error {
	inSnapshot, older := false, false
	if b.snap != nil {
		if e, ok := b.snap.manifest.entry(it.Name); ok {
			inSnapshot, older, it.SnapshotTime = true, e.older(), b.snap.manifest.Time
			if older {
				it.SnapshotTime = e.Time
			}
		}
	}
	if inSnapshot && !older && !b.marked {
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
		it.Reason, it.Err, it.unread = Refused, fmt.Errorf("backup: %s: %w", it.Name, err), true
	case state == sound:
		return b.fromLive(ctx, it, beside)
	case formerThere:
		return b.fromFormer(ctx, it, state)
	case state == damaged && b.snap == nil:
		it.Reason, it.Err = Refused, fmt.Errorf("backup: %s is damaged, and the directory holds no snapshot of it", it.Name)
	case state == damaged && !b.marked && !older: // the snapshot does not hold it
		it.Reason, it.Err = Refused, b.snap.refuse(it.Name)
	case state == missing && b.marked && !inSnapshot && (!it.Store || !b.mark.had(it.Name) && !b.snap.mayHold(it.Name)):
		// A plain file there was none of when the snapshot was made, or nothing says that
		// there was; or a store nobody has seen here.
		it.Reason = b.whyMissing(it.Name)
	case older || b.snap != nil && b.marked:
		b.fromSnapshot(it, state)
	default:
		it.Reason = b.whyMissing(it.Name)
	}
	return nil
}

// fromLive has it go on with its live file; beside reports that a snapshot lies there.
func (b *beginning) fromLive(ctx context.Context, it *item, beside bool) error {
	if done, err := b.wasReplaced(ctx, it); err != nil || done || b.tellAgain(it) {
		return err
	}
	it.Source, it.Reason = Live, b.whyLive(it, beside)
	return nil
}

// wasReplaced reports that the live file of it, which is sound, is the one a start that
// was cut short has put there: it tells it as that one would have.
func (b *beginning) wasReplaced(ctx context.Context, it *item) (done bool, err error) {
	why := b.resumed[it.Name].Reason
	for _, r := range []Reason{RestoredOlder, RestoredInPlace, RestoredOverDamaged, RestoredFormer, RestoredFormerOverDamaged} {
		if r.String() != why {
			continue
		}
		if done, err = b.isReplaced(ctx, it, b.live(it)); err != nil || !done {
			return false, err
		}
		it.Source, it.Reason, it.from = Snapshot, r, filepath.Join(b.path(Dir), it.Name)
		if r == RestoredFormer || r == RestoredFormerOverDamaged {
			it.Source, it.from = FormerSnapshot, b.path(it.former)
		}
		return true, nil
	}
	return false, nil
}

// tellAgain reports that an earlier start put the live file of it there and the host may
// not have heard: it is told as that start would have told it.
func (b *beginning) tellAgain(it *item) bool {
	before, there := b.mark.Untold[it.Name]
	if !there || !b.taken(it.Name) {
		return false
	}
	for _, r := range []Reason{Restored, RestoredOlder, RestoredInPlace, RestoredOverDamaged, RestoredFormer, RestoredFormerOverDamaged} {
		if r.String() != before.Reason {
			continue
		}
		it.Source, it.Reason, it.again = Snapshot, r, true
		if r == RestoredFormer || r == RestoredFormerOverDamaged {
			it.Source = FormerSnapshot
		}
		if r != RestoredInPlace && r != RestoredFormer { // those had nothing to set aside
			it.SetAside = b.isAside(it.Name, before.Aside)
		}
		return true
	}
	return false
}

// live is the path of the live file of it, with its symbolic links resolved.
func (b *beginning) live(it *item) string {
	if it.Store {
		return b.held[it.Name].Path
	}
	return resolved(b.path(it.Name))
}

// fromSnapshot has it start from its copy in the snapshot in the place of a live file that
// is missing or damaged, or refuses it where there is no copy a start can take.
func (b *beginning) fromSnapshot(it *item, live liveness) {
	if err := b.snap.refuse(it.Name); err != nil {
		it.Reason, it.Err = Refused, err
		return
	}
	it.Source, it.Reason, it.from = Snapshot, RestoredInPlace, filepath.Join(b.snap.dir, it.Name)
	switch {
	case !b.marked:
		it.Reason = RestoredOlder
	case live == damaged:
		it.Reason = RestoredOverDamaged
	}
}

// fromFormer has it start from its former snapshot in the place of a live store that is
// missing or damaged, or refuses it where a start cannot take that one.
func (b *beginning) fromFormer(ctx context.Context, it *item, live liveness) error {
	if err := checkCopy(ctx, b.path(it.former)); ctx.Err() != nil {
		return ctx.Err()
	} else if err != nil {
		it.Reason, it.Err = Refused, fmt.Errorf("backup: %s is %v, and %s, the snapshot of an earlier release beside it, cannot take its place: %w", it.Name, live, it.former, err)
		return nil
	}
	it.Source, it.Reason, it.from = FormerSnapshot, RestoredFormer, b.path(it.former)
	if live == damaged {
		it.Reason = RestoredFormerOverDamaged
	}
	return nil
}

// whyMissing is the reason of a file that is not there and has nothing to come from.
func (b *beginning) whyMissing(name string) Reason {
	if b.mark.had(name) || b.snap != nil && !b.marked && b.snap.manifest.missed(name) {
		return Missing
	}
	return New
}

// ownersAlone takes the access of others from the stores a start takes over, before the
// first of them is linked into the folder of what is set aside.
func (b *beginning) ownersAlone(items []*item) {
	for _, it := range items {
		if it.Store && !b.taken(it.Name) && b.held[it.Name] != nil {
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
	case it.putBack:
		return PutBack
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

func (l liveness) String() string { return [...]string{"missing", "damaged", "sound"}[l] }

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
	if b.unnamed != nil {
		return b.unnamed
	}
	path := b.live(it)
	if _, begun := b.resumed[it.Name]; begun {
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
	return b.held[it.Name].Restore(ctx, it.from, b.mark.Changing[it.Name].Decision, b.steps)
}

// isReplaced reports whether a start that was cut short has put the file in place: its
// numbers are not raised again, and it is not what is to be set aside.
func (b *beginning) isReplaced(ctx context.Context, it *item, path string) (done bool, err error) {
	if it.Store {
		done, err = b.held[it.Name].RestoredFor(ctx, b.resumed[it.Name].Decision)
	} else if b.snap == nil {
		return false, nil
	} else if e, ok := b.snap.manifest.entry(it.Name); ok {
		size, sum, hashErr := hashFile(ctx, path)
		done = hashErr == nil && size == e.Size && sum == e.SHA256
		err = ctx.Err()
	}
	if err != nil || !done {
		return false, err
	}
	// A start of another role may have brought it into [SetAside] since. One that had nothing
	// to set aside finds at most that of an earlier restore.
	if why := b.resumed[it.Name].Reason; why != RestoredInPlace.String() && why != RestoredFormer.String() {
		it.SetAside = b.isAside(it.Name, b.asideID(it))
	}
	return true, nil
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
	return errors.Join(storeseam.Raise(ctx, db, b.mark.Changing[name].Decision), db.Close())
}

// Opened tells that the store name opened and its schema is current. What a start
// restores it from goes: its part of the snapshot [Begin] found, with the plain files,
// and its [Store].Former. The snapshot of a backup that runs stays.
//
// A store the daemon made itself since Begin, one Begin was not told of, is the daemon's
// own from here on: the next start that names it finds it [Running]. Where the process
// ends before that is on the disk, and for a store that lay there already and that Begin
// was not told of, the next start takes it for one that may be older ([AtRest]), and its
// numbers rise once. A name without a store behind it is [store.ErrNoStore]. A file that
// somebody put there while the daemon ran is not one it made: leave it to the next start. One
// that a further Begin of this process saw and was not told of is taken for such a file, and
// so may be one made after a store was deleted without [Directory.Forget].
//
// When the role sealed the store, or a signer took the root key of its certificate
// authority, the copies that hold the secrets in clear go too: dropped names them, as
// [Decision].Dropped does for a start that finds such copies.
//
// A host calls it for each store it opens, once the role is built, whether Begin knew the
// store or not. For one [Begin] refused it is [ErrRefused]; with that or another error
// about the store itself nothing goes.
func (d *Directory) Opened(ctx context.Context, name string) (dropped []string, err error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.begun(); err != nil {
		return nil, fmt.Errorf("backup: %s opened: %w", name, err)
	}
	if _, refused := d.refused[name]; refused {
		return nil, fmt.Errorf("%w: %s", ErrRefused, name)
	}
	if err := d.takeOver(ctx, name); err != nil {
		return nil, fmt.Errorf("backup: %s opened: %w", name, err)
	}
	delete(d.waiting, name)
	_ = d.changeMark(func(m *mark) { m.told(name) }) // or a later call writes it
	var errs []error
	if former := d.stores[name].Former; former != "" {
		errs = append(errs, d.dropFormer(former))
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
		if len(d.waiting) > 0 || len(d.lastCopies()) > 0 || len(d.unsure) > 0 {
			return nil
		}
		d.left = false
		return dropFolder(d.dir, Dir, dirOld)
	}
	last := d.mayBeLast()
	id, err := s.drop(last, func(e manifestEntry) bool { return !e.Store && !last[e.Name] || e.Name == name })
	d.renamed(s.id, id)
	return err
}

// drop takes the entries match names out of the snapshot, the manifest first, and the
// whole folder with the last store or file that keep holds. id is that of what is left,
// "" for nothing.
func (s *snapshot) drop(keep map[string]bool, match func(manifestEntry) bool) (id string, err error) {
	rest := s.manifest
	rest.Files = nil
	rest.Missed = slices.DeleteFunc(slices.Clone(rest.Missed), func(m missedEntry) bool { return match(manifestEntry{Name: m.Name, Store: m.Store}) })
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
	if !s.changed && len(gone) == 0 && len(rest.Missed) == len(s.manifest.Missed) {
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
// Whoever deletes the store deletes its file first: Forget then gives the name up as
// well, and a file that comes to lie under it later, from an old copy for one, is not
// taken for the daemon's own. A store made again under the name is told with
// [Directory.Opened].
//
// A [Directory.Take] that runs fails for it.
func (d *Directory) Forget(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.begun(); err != nil {
		return fmt.Errorf("backup: forget %s: %w", name, err)
	}
	return d.forget(name)
}

// Remove removes the snapshot: the hook after the copy, and the end of a daemon once
// its stores are closed. A [Directory.Take] that runs fails for it, and what lay there
// before stays for the next Remove. What may be the last
// copy of a store stays, and [Dir] with it: of one [Begin] refused, until a start takes it;
// of one the backup could not copy ([Missed].Kept), or a Take that failed missed or did not
// come to, until a later Take copies it or a start opens it. [Directory.Forget] gives up either. So does the sealing of the store for a copy
// in clear.
func (d *Directory) Remove() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.taking {
		// What lies there may have the last copy of a store the Take has not come to.
		d.spoilt = errors.New("backup: the snapshot was removed meanwhile")
		return nil
	}
	err := d.begun()
	if err == nil {
		err = d.remove()
	}
	if err != nil {
		return fmt.Errorf("backup: remove the snapshot: %w", err)
	}
	return nil
}

func (d *Directory) remove() error {
	release, err := d.lock()
	if err != nil {
		return err
	}
	defer release()
	if err := errors.Join(finishSwap(d.dir), dropNew(d.dir)); err != nil {
		return err
	}
	s, err := readSnapshot(d.dir)
	if err != nil {
		return err
	}
	if s == nil || s.err != nil {
		if s != nil && (len(d.lastCopies()) > 0 || len(d.unsure) > 0) {
			return nil // which of its files they are is unknown
		}
		d.found, d.ours, d.left = "", "", false
		return dropFolder(d.dir, Dir, dirOld)
	}
	keep := d.mayBeLast()
	for i := range s.manifest.Files {
		e := &s.manifest.Files[i]
		keep[e.Name] = keep[e.Name] || e.older()
		if !keep[e.Name] || e.older() {
			continue
		}
		if now := d.safe[e.Name]; e.Store && now != nil {
			if clearThere, err := inClear(context.Background(), filepath.Join(s.dir, e.Name), now); err == nil && clearThere {
				keep[e.Name] = false
				continue
			}
		}
		e.Time, s.changed = s.manifest.Time, true // what it was made with goes
	}
	id, err := s.drop(keep, func(e manifestEntry) bool { return !keep[e.Name] })
	d.renamed(s.id, id)
	d.ours = "" // the archiver is through with it
	return err
}

// Entry is a store or plain file the directory knows, see [Directory.Entries].
type Entry struct {
	// Name is the file; Store tells a store from a plain file.
	Name  string
	Store bool
	// There reports that a file of the name lies in the directory.
	There bool
}

// Entries are the stores and plain files the directory knows, by name: those a start or
// [Directory.Opened] took over or still has to, and those the snapshot that lies there has
// a copy of. A plain file nobody has seen yet is not among them. One that is not There was
// deleted without a [Directory.Forget], or lost: a host that knows it to be gone for good
// gives it up with that, and [Directory.Take] no longer names it ([ErrLeftOut]).
func (d *Directory) Entries() ([]Entry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, there, err := d.readMarker()
	if err == nil && !there {
		err = ErrNotBegun
	}
	var s *snapshot
	if err == nil {
		s, err = readSnapshot(d.dir)
	}
	if err != nil {
		return nil, fmt.Errorf("backup: entries: %w", err)
	}
	stores := map[string]bool{}
	if s != nil && s.err == nil {
		for _, e := range s.manifest.Files {
			stores[e.Name] = e.Store
		}
	}
	for _, name := range slices.Concat(m.Taken, m.Owed) {
		if m.had(name) {
			stores[name] = !slices.Contains(m.Files, name)
		}
	}
	entries := make([]Entry, 0, len(stores))
	for _, name := range slices.Sorted(maps.Keys(stores)) {
		// What cannot be looked at is there.
		lies, err := exists(filepath.Join(d.dir, name))
		entries = append(entries, Entry{Name: name, Store: stores[name], There: lies || err != nil})
	}
	return entries, nil
}

// Standing reports whether a snapshot lies in dir: a backup is under way, the hook
// after it did not run, or [Directory.Remove] left a store's last copy.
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

// ErrNotBegun is a call of a [Directory] whose marker is gone: the directory was replaced
// under the daemon, by an archive for instance. It changed nothing there; the next start
// decides on what lies in it.
var ErrNotBegun = errors.New("backup: the directory has not been started on since it was restored")

// ErrRefused is a call about a store or file [Begin] refused ([Decision].Err): a
// [Directory.Opened] for it, and a [Directory.Take] while there is a snapshot whose
// manifest cannot be read, for it may hold the last copy of such a store, and nobody can
// tell. The next start that takes the store, or [Directory.Forget], ends that.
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
