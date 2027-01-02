// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
		if !slices.Equal(b.mark.Taken, before) {
			_ = writeMark(b.path(Marker), b.mark) // or the next start finds them done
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
	if err := writeMark(filepath.Join(d.dir, Marker), *d.unmarked); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(d.dir, begunFile))
	d.unmarked = nil
	return nil
}
