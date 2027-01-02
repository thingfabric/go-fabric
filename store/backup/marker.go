// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/internal/atomicfile"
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
	// Snapshot is the id of the snapshot the decision was made on.
	Snapshot string `json:"snapshot,omitempty"`
	// Taken are the files the daemon has taken over: checked whole, a store's numbers
	// raised, or begun by the daemon itself. A store is among them only while there is
	// one: the name alone would answer for whatever file comes to lie under it. A start
	// owes the taking over to every file that is not among them, one of a role that was
	// switched off until now for instance.
	Taken []string `json:"taken,omitempty"`
	// Files are those of Taken and Owed that are plain files, not stores.
	Files []string `json:"files,omitempty"`
	// Unseen are those of Files that no start and no backup has found a file of.
	Unseen []string `json:"unseen,omitempty"`
	// Owed are the stores and files that were here and that a start has still to take over:
	// one was missing or damaged, or the numbers of a store could not be raised.
	Owed []string `json:"owed,omitempty"`
	// Started are the names the last start drew for the stores of Taken, which carry them
	// too; none for a store the daemon made since, until the next start.
	Started map[string]string `json:"started,omitempty"`
	// InFile are the stores whose file carries the name without its log: what lies there
	// with another one, whatever the log says, is a copy.
	InFile []string `json:"inFile,omitempty"`
	// Restored are the marks by which the starts took a store for one that [store.Restore]
	// put in place. Each holds once: a file that says so again is a copy of that one.
	Restored map[string][]string `json:"restored,omitempty"`
	// Changing are the files a start is about to replace or to raise. One of a file in
	// Taken is done with, but for [begunFile], where Taken is what the marker is to say.
	Changing map[string]change `json:"changing,omitempty"`
	// Untold are the files a start has put another in the place of, until
	// [Directory.Opened] tells that the host got as far as to open the store: a start may end
	// before the host has its decisions. The next one tells them again.
	Untold map[string]untold `json:"untold,omitempty"`
	// Forgetting are the names whose copies are about to go, see [Directory.Forget].
	Forgetting []string `json:"forgetting,omitempty"`
}

// change is what a start is about to do to a file, so that the one after it, when that one
// is cut short, neither does it twice nor takes its result for something else.
type change struct {
	// Decision is a name drawn for this one change. The store carries it from the
	// transaction on that raises its numbers. It is never used for a second one: a copy
	// made of the store carries it as well.
	Decision string `json:"decision"`
	// Reason is the [Reason] of it, as its text.
	Reason string `json:"reason"`
}

// untold is what a start did to a file and its host may not have heard.
type untold struct {
	// Reason is the [Reason] of it, as its text.
	Reason string `json:"reason"`
	// Aside is the id in the folder of what was set aside for it, see [asideID].
	Aside string `json:"aside,omitempty"`
}

func (m mark) clone() mark {
	m.Taken, m.Files, m.Unseen = slices.Clone(m.Taken), slices.Clone(m.Files), slices.Clone(m.Unseen)
	m.Owed, m.Forgetting, m.InFile = slices.Clone(m.Owed), slices.Clone(m.Forgetting), slices.Clone(m.InFile)
	m.Changing, m.Untold, m.Started = maps.Clone(m.Changing), maps.Clone(m.Untold), maps.Clone(m.Started)
	m.Restored = maps.Clone(m.Restored) // its lists are never changed in place
	return m
}

// had reports whether there was a file of the name.
func (m *mark) had(name string) bool {
	return (slices.Contains(m.Taken, name) || slices.Contains(m.Owed, name)) && !slices.Contains(m.Unseen, name)
}

// take lists the store name as taken over.
func (m *mark) take(name string) {
	m.Taken, m.Owed, m.Files = with(m.Taken, name), without(m.Owed, name), without(m.Files, name)
	m.Unseen = without(m.Unseen, name)
}

// start has the store name carry the name id of a start, "" for none.
func (m *mark) start(name, id string) {
	if id == "" {
		delete(m.Started, name)
		return
	}
	if m.Started == nil {
		m.Started = map[string]string{}
	}
	m.Started[name] = id
}

// takeFile lists the plain file name as taken over.
func (m *mark) takeFile(name string) {
	m.take(name)
	m.Files = with(m.Files, name)
}

// owe takes name off the list, and keeps that there was a file of it.
func (m *mark) owe(name string) {
	m.Taken, m.Owed = without(m.Taken, name), with(m.Owed, name)
	delete(m.Untold, name)
	delete(m.Started, name)
	m.InFile = without(m.InFile, name)
}

// drop takes name off for good.
func (m *mark) drop(name string) {
	m.Taken, m.Owed, m.Files = without(m.Taken, name), without(m.Owed, name), without(m.Files, name)
	m.Unseen = without(m.Unseen, name)
	delete(m.Changing, name)
	delete(m.Untold, name)
	delete(m.Started, name)
	delete(m.Restored, name)
	m.InFile = without(m.InFile, name)
}

// told takes off what the host has heard once the store name opened: of that store, and of
// the plain files, which no call is made for.
func (m *mark) told(name string) {
	delete(m.Untold, name)
	for _, file := range m.Files {
		delete(m.Untold, file)
	}
}

// with and without give a sorted list with the name, or without it.
func with(names []string, name string) []string {
	i, there := slices.BinarySearch(names, name)
	if there {
		return names
	}
	return slices.Insert(slices.Clone(names), i, name)
}

func without(names []string, name string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == name })
}

// equal reports whether m and o say the same.
func (m mark) equal(o mark) bool {
	norm := func(m mark) mark {
		m = m.clone()
		for _, list := range []*[]string{&m.Taken, &m.Files, &m.Unseen, &m.Owed, &m.Forgetting, &m.InFile} {
			if len(*list) == 0 {
				*list = nil
			}
		}
		if len(m.Changing) == 0 {
			m.Changing = nil
		}
		if len(m.Untold) == 0 {
			m.Untold = nil
		}
		if len(m.Started) == 0 {
			m.Started = nil
		}
		if len(m.Restored) == 0 {
			m.Restored = nil
		}
		return m
	}
	return reflect.DeepEqual(norm(m), norm(o))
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
	slices.Sort(m.Taken)
	slices.Sort(m.Files)
	slices.Sort(m.Unseen)
	slices.Sort(m.Owed)
	slices.Sort(m.InFile)
	return m, true, nil
}

// done is m without what was to change of the files that are taken over by now.
func (m mark) done() mark {
	m = m.clone()
	for _, name := range m.Taken {
		delete(m.Changing, name)
	}
	return m
}

func writeMark(path string, m mark) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, []byte(markerText+string(line)+"\n"))
}

// readMarks reads the marker, or what a start that did not get through left of it.
func (b *beginning) readMarks() (err error) {
	if b.mark, b.marked, err = b.d.readMarker(); err != nil {
		return err
	}
	b.startedOnDisk = b.mark.Started
	if b.marked && b.d.unsaved != nil {
		onDisk, _, err := readMark(b.path(Marker))
		if err != nil {
			return err
		}
		b.startedOnDisk = onDisk.Started
	}
	if b.marked {
		_ = os.Remove(b.path(begunFile))
	} else if b.mark, b.again, err = readMark(b.path(begunFile)); err != nil {
		return err
	}
	b.onDisk = b.mark
	return nil
}

// nameSnapshot says which snapshot the decision is made on. What a start that was cut
// short on the same one was about to change goes on.
func (b *beginning) nameSnapshot() {
	id := ""
	if b.snap != nil {
		id = b.snap.id
	}
	if !b.marked {
		if !b.again || b.mark.Snapshot != id {
			b.mark, b.again = mark{}, false
		}
		b.mark = mark{Snapshot: id, Changing: b.mark.Changing, Started: b.mark.Started}
	}
	b.was, b.resumed = b.mark.Taken, b.mark.clone().Changing
}

// taken reports whether the daemon had taken the live file name over before this start.
func (b *beginning) taken(name string) bool { return slices.Contains(b.was, name) }

// settle brings m up to what this start made of items.
func (b *beginning) settle(m mark, items []*item) mark {
	m = m.clone()
	named := map[string]bool{}
	for _, it := range items {
		named[it.Name] = true
		switch {
		case !it.Store:
			// A plain file has no numbers, so its name may stand without one.
			switch {
			case it.Reason != Refused:
				m.takeFile(it.Name)
			case slices.Contains(m.Taken, it.Name):
				m.Unseen = without(m.Unseen, it.Name)
			default:
				m.Owed, m.Files = with(m.Owed, it.Name), with(m.Files, it.Name)
			}
			if it.Reason == New {
				m.Unseen = with(m.Unseen, it.Name)
			}
		case it.Source != None && it.NumbersErr == nil:
			m.take(it.Name)
			if id := b.started[it.Name]; id != "" || !b.marked {
				m.start(it.Name, id)
			}
			if b.inLog[it.Name] {
				m.InFile = without(m.InFile, it.Name)
			} else if b.started[it.Name] != "" {
				m.InFile = with(m.InFile, it.Name)
			}
			if b.started[it.Name] != "" && it.restored != "" { // the store has another mark now
				if m.Restored == nil {
					m.Restored = map[string][]string{}
				}
				m.Restored[it.Name] = with(m.Restored[it.Name], it.restored)
			}
		case it.Source != None:
			m.owe(it.Name)
			delete(m.Changing, it.Name) // it runs as it is, and is raised under a new name
		case it.Reason == New:
			m.drop(it.Name)
		case it.unread && b.taken(it.Name): // nothing says that it is another one
		case b.lockless[it.Name] != nil && !m.had(it.Name) && !b.isThere(it.Name): // it never was
		default:
			m.owe(it.Name)
		}
		b.noteUntold(&m, it)
	}
	for _, name := range m.Taken {
		if !named[name] && !b.lies(name) {
			m.owe(name)
		}
	}
	return m
}

// noteUntold keeps what this start did to it for the next one.
func (b *beginning) noteUntold(m *mark, it *item) {
	switch {
	case it.again || it.unread:
	case it.Source == Snapshot || it.Source == FormerSnapshot:
		if m.Untold == nil {
			m.Untold = map[string]untold{}
		}
		m.Untold[it.Name] = untold{Reason: it.Reason.String(), Aside: b.asideID(it)}
	default:
		delete(m.Untold, it.Name)
	}
}

// isThere reports whether the directory has the name, be it of a symbolic link that leads
// nowhere.
func (b *beginning) isThere(name string) bool {
	there, err := exists(b.path(name))
	return there || err != nil
}

// lies reports whether the directory has a file of the name, or is about to.
func (b *beginning) lies(name string) bool {
	there, err := holdsSomething(b.path(name))
	pending, pendingErr := exists(b.path(name + ".restore-pending"))
	return there || pending || err != nil || pendingErr != nil
}

// announce writes what is about to change to the disk before the first file does.
func (b *beginning) announce(items []*item) error {
	replaces, changes := false, false
	next := b.mark.clone()
	if !b.marked {
		next = b.settle(next, items)
	}
	if next.Changing == nil {
		next.Changing = map[string]change{}
	}
	for _, it := range items {
		if it.from == "" && (!it.Store || it.Source != Live || b.taken(it.Name)) {
			continue
		}
		replaces, changes = replaces || it.from != "", true
		c := next.Changing[it.Name]
		if c.Decision == "" {
			c.Decision = rand.Text()
		}
		c.Reason = it.Reason.String()
		next.Changing[it.Name] = c
		if b.marked && it.Store {
			next.owe(it.Name) // until it is through
		}
	}
	b.mark = next
	if !changes || (b.marked || b.again) && next.equal(b.onDisk) {
		b.named = b.again
		return nil
	}
	if err := b.steps.before("name the decision"); err != nil {
		return err
	}
	path := b.path(begunFile)
	if b.marked {
		path = b.path(Marker)
	}
	if err := writeMark(path, next); err != nil {
		if replaces && !b.marked {
			return err
		}
		b.unnamed = err
		return nil
	}
	b.onDisk, b.named = next, true
	if b.marked {
		b.d.unsaved = nil
	}
	return nil
}

// write writes the marker, and with it the decision is through.
func (b *beginning) write(items []*item) error {
	next := b.settle(b.mark, items)
	if b.marked && next.done().equal(b.onDisk) && b.d.unsaved == nil {
		return nil
	}
	if err := b.steps.before("mark"); err != nil {
		return err
	}
	if b.marked {
		_ = b.d.save(next) // or a later call, and the next start goes on with it
		return nil
	}
	var err error
	if b.named && next.equal(b.onDisk) { // which needs no room on the disk
		if err = os.Rename(b.path(begunFile), b.path(Marker)); err == nil {
			err = syncFolder(b.dir)
		}
	} else {
		err = b.d.save(next)
	}
	if err == nil {
		return nil
	}
	if slices.ContainsFunc(items, func(it *item) bool { return it.from != "" }) {
		b.d.unsaved = nil
		return err // the next start must not take the live stores for the snapshot's
	}
	// Nothing was replaced, and the next start decides the same. A full disk does not
	// keep the daemon down.
	next = next.done()
	b.d.unsaved, b.d.first = &next, true
	return nil
}
