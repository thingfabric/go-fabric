// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// NoticesFile holds the copyright notices of the source files, as their own
// headers state them at the commit the module follows: for matter.js and
// matterjs-server the notice nearly every file carries ("*") and each file
// that carries another, for connectedhomeip, whose notices differ by file,
// each file [CHIPFile] names, for a project without notices in its files the
// one of its licence text. `make header-check` holds it to the sources,
// `make header-report` writes it.
const NoticesFile = "script/headercheck/notices.tsv"

// CHIPFile lists, for every file with portions of connectedhomeip, the
// source files.
const CHIPFile = "script/headercheck/chip.tsv"

// Notice is one copyright notice: a holder and the years, 0 for none, and
// the licence stated with it when it is another than the project's.
type Notice struct {
	Holder      string
	First, Last int
	Licence     string
}

// String is the notice as a header states it.
func (n Notice) String() string {
	holder := n.Holder
	if n.Licence != "" {
		holder += " (" + n.Licence + ")"
	}
	switch n.First {
	case 0:
		return holder
	case n.Last:
		return fmt.Sprintf("%d %s", n.First, holder)
	}
	return fmt.Sprintf("%d-%d %s", n.First, n.Last, holder)
}

var (
	noticeText = regexp.MustCompile(`(?i:copyright) (?:\([cC]\) )?((?:\d{4}[-, ]+)*\d{4}),? (\S[^\n*]*)`)
	noticeCell = regexp.MustCompile(`^(?:(\d{4})(?:-(\d{4}))? )?(\D.*?)(?: \((BSD-3-Clause)\))?$`)
	// bsd is the text of the BSD licence, whose third clause bars the use of
	// a name.
	bsd  = regexp.MustCompile(`(?s)Redistribution and use in source and binary forms.*Neither the name`)
	year = regexp.MustCompile(`\d{4}`)
)

// HeadBytes is how much of a source file its header is looked for in: two
// notices with a licence text stand in that.
const HeadBytes = 2600

// HeadNotices are the notices in the head of a source file, "All rights
// reserved" and the like left out.
func HeadNotices(text string) []Notice {
	text = text[:min(len(text), HeadBytes)]
	at := noticeText.FindAllStringSubmatchIndex(text, -1)
	out := make([]Notice, 0, len(at))
	for i, m := range noticeText.FindAllStringSubmatch(text, -1) {
		n := Notice{Holder: strings.TrimSuffix(strings.TrimSpace(m[2]), ".")}
		end := len(text)
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		if bsd.MatchString(text[at[i][1]:end]) {
			n.Licence = "BSD-3-Clause"
		}
		for _, y := range year.FindAllString(m[1], -1) {
			v, err := strconv.Atoi(y)
			if err != nil {
				continue
			}
			if n.First == 0 || v < n.First {
				n.First = v
			}
			n.Last = max(n.Last, v)
		}
		out = append(out, n)
	}
	return mergeNotices(out)
}

// mergeNotices states each holder once, with the span of its years; the
// holders keep the order they first stand in.
func mergeNotices(in []Notice) []Notice {
	out := make([]Notice, 0, len(in))
	for _, n := range in {
		at := slices.IndexFunc(out, func(o Notice) bool { return o.Holder == n.Holder && o.Licence == n.Licence })
		switch {
		case at < 0:
			out = append(out, n)
		case n.First != 0:
			if o := &out[at]; o.First == 0 {
				*o = n
			} else {
				o.First, o.Last = min(o.First, n.First), max(o.Last, n.Last)
			}
		}
	}
	return out
}

// Notices is the read [NoticesFile]: the notices of a source file by its
// path, those of the project's other files under "*".
type Notices [SourceCount]map[string][]Notice

const everyOther = "*"

// noNotice stands for a file whose header states none.
const noNotice = "none"

// ParseNotices reads rows of source, file and notices (separated by "; "),
// separated by tabs.
func ParseNotices(text string) (Notices, error) {
	var out Notices
	for i := range out {
		out[i] = map[string][]Notice{}
	}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 || cols[1] == "" || cols[2] == "" {
			return out, fmt.Errorf("%s:%d: want source, file and notices, separated by tabs", NoticesFile, i+1)
		}
		src, ok := ParseSource(cols[0])
		if !ok {
			return out, fmt.Errorf("%s:%d: %q is no source", NoticesFile, i+1, cols[0])
		}
		if _, ok := out[src][cols[1]]; ok {
			return out, fmt.Errorf("%s:%d: %s is there twice", NoticesFile, i+1, cols[1])
		}
		list := []Notice{}
		for _, cell := range strings.Split(cols[2], "; ") {
			if cell == noNotice {
				continue
			}
			m := noticeCell.FindStringSubmatch(cell)
			if m == nil {
				return out, fmt.Errorf("%s:%d: %q is no notice", NoticesFile, i+1, cell)
			}
			n := Notice{Holder: m[3], Licence: m[4]}
			n.First, _ = strconv.Atoi(m[1]) // empty is 0, the pattern admits digits only
			n.Last, _ = strconv.Atoi(m[2])
			if n.Last == 0 {
				n.Last = n.First
			}
			list = append(list, n)
		}
		out[src][cols[1]] = list
	}
	return out, nil
}

// ReadNotices reads the notices of the module at root.
func ReadNotices(root string) (Notices, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(NoticesFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return Notices{}, err
	}
	return ParseNotices(string(raw))
}

// Text is the content of [NoticesFile].
func (n Notices) Text() string {
	var b strings.Builder
	b.WriteString("# source\tfile, * for every other one\tcopyright notices of its header\n")
	for s, files := range n {
		for _, f := range slices.Sorted(maps.Keys(files)) {
			cells := make([]string, len(files[f]))
			for i, notice := range files[f] {
				cells[i] = notice.String()
			}
			fmt.Fprintf(&b, "%s\t%s\t%s\n", Source(s), f, cmp.Or(strings.Join(cells, "; "), noNotice))
		}
	}
	return b.String()
}

// CollectNotices reads the notices from the heads of the source files, by
// path. chip are the connectedhomeip files wanted; one that is not there is
// in the error.
func CollectNotices(heads [SourceCount]map[string]string, chip []string) (Notices, error) {
	var out Notices
	for s := range out {
		out[s] = map[string][]Notice{}
	}
	for _, s := range []Source{MatterJS, MatterJSServer} {
		counts := map[string]int{}
		read := map[string][]Notice{}
		for f, text := range heads[s] {
			if list := HeadNotices(text); len(list) > 0 {
				read[f] = list
				counts[fmt.Sprint(list)]++
			}
		}
		usual := ""
		for _, k := range slices.Sorted(maps.Keys(counts)) {
			if counts[k] > counts[usual] {
				usual = k
			}
		}
		for f, list := range read {
			if fmt.Sprint(list) == usual {
				out[s][everyOther] = list
			} else {
				out[s][f] = list
			}
		}
	}
	for s := range out {
		src := Source(s) //nolint:gosec // G115: an index of the array of sources
		if file := src.LicenceFile(); file != "" {
			out[s][everyOther] = HeadNotices(heads[s][file])
		}
	}
	out[CHIP][everyOther] = usualCHIP(heads[CHIP])
	var gone []error
	for _, f := range chip {
		text, ok := heads[CHIP][f]
		if !ok {
			gone = append(gone, fmt.Errorf("%s: connectedhomeip has no %s at the harness commit", CHIPFile, f))
			continue
		}
		out[CHIP][f] = HeadNotices(text)
	}
	return out, errors.Join(gone...)
}

// usualCHIP is the notice of connectedhomeip as a project: its authors, with
// the years from the first to the last a file states.
func usualCHIP(heads map[string]string) []Notice {
	var all []Notice
	for _, f := range slices.Sorted(maps.Keys(heads)) {
		for _, n := range HeadNotices(heads[f]) {
			if n.Holder == chipAuthors && n.Licence == "" {
				all = append(all, n)
			}
		}
	}
	if len(all) == 0 {
		return []Notice{{Holder: chipAuthors}}
	}
	return mergeNotices(all)
}

// chipAuthors is the holder nearly every file of connectedhomeip states.
const chipAuthors = "Project CHIP Authors"

// CHIPSources is the read [CHIPFile]: the connectedhomeip files by the path
// of the file with portions of them.
type CHIPSources map[string][]string

func (c CHIPSources) paths() []string { return slices.Sorted(maps.Keys(c)) }

// Files are all the connectedhomeip files named, sorted.
func (c CHIPSources) Files() []string {
	var out []string
	for _, files := range c {
		out = append(out, files...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// NoticesPage is the page that lists the production files with portions of
// connectedhomeip, between these two lines.
const (
	NoticesPage = "THIRD-PARTY-NOTICES.md"
	tableBegin  = "<!-- files with portions of connectedhomeip: written by `make headers` -->"
	tableEnd    = "<!-- end of the files with portions of connectedhomeip -->"
)

// chipTable are the rows of the page: each production file, the source files
// it has portions of and their copyright notices.
func (t *Tree) chipTable() (string, error) {
	var b strings.Builder
	b.WriteString("| File | Source | Copyright |\n| --- | --- | --- |\n")
	for _, name := range t.chip.paths() {
		if isTest(name) {
			continue
		}
		shown := "`" + name + "`"
		for _, file := range slices.Sorted(slices.Values(t.chip[name])) {
			notices, err := t.notices.ofCHIP([]string{file})
			if err != nil {
				return "", err
			}
			texts := make([]string, len(notices))
			for i, n := range notices {
				texts[i] = n.String()
			}
			fmt.Fprintf(&b, "| %s | `%s` | %s |\n", shown, file, cmp.Or(strings.Join(texts, "; "), "none in its header"))
			shown = ""
		}
	}
	return b.String(), nil
}

// SetTable sets the table of page and reports a change.
func (t *Tree) SetTable(page string) (set string, changed bool, err error) {
	before, rest, ok := strings.Cut(page, tableBegin+"\n")
	_, after, closed := strings.Cut(rest, tableEnd)
	if !ok || !closed {
		return page, false, fmt.Errorf("%s has no lines %q and %q", NoticesPage, tableBegin, tableEnd)
	}
	table, err := t.chipTable()
	if err != nil {
		return page, false, err
	}
	set = before + tableBegin + "\n\n" + table + "\n" + tableEnd + after
	return set, set != page, nil
}

// ReadCHIPSources reads the list of the module at root.
func ReadCHIPSources(root string) (CHIPSources, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(CHIPFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	out, err := ParseCHIPSources(string(raw))
	if err != nil {
		return nil, err
	}
	compared, err := ReadCompared(root)
	if err != nil {
		return nil, err
	}
	for _, r := range compared.Rows {
		if r.Source == CHIP && r.Class == ClassPortion && !slices.Contains(out[r.Path], r.File) {
			out[r.Path] = append(out[r.Path], r.File)
		}
	}
	return out, nil
}

// ParseCHIPSources reads rows of path and source files; the two are
// separated by a tab, the files by commas.
func ParseCHIPSources(text string) (CHIPSources, error) {
	out := CHIPSources{}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 2 || cols[0] == "" || cols[1] == "" {
			return nil, fmt.Errorf("%s:%d: want path and source files, separated by a tab", CHIPFile, i+1)
		}
		if _, ok := out[cols[0]]; ok {
			return nil, fmt.Errorf("%s:%d: %s is there twice", CHIPFile, i+1, cols[0])
		}
		out[cols[0]] = strings.Split(cols[1], ",")
	}
	return out, nil
}

// of are the notices of the source files named, by path, base name or, with
// a "/" at the end, directory. A name that matches no file with a notice of
// its own stands for the project's other files, as "" does.
func (n Notices) of(s Source, named []string) []Notice {
	var own []Notice
	others := len(named) == 0
	for _, name := range named {
		dir, isDir := strings.CutSuffix(name, "/")
		found := false
		for _, f := range slices.Sorted(maps.Keys(n[s])) {
			switch {
			case f == everyOther:
			case isDir && strings.HasPrefix(f, dir+"/"),
				!isDir && name != "" && (f == name || strings.HasSuffix(f, "/"+name) || path.Base(name) == name && path.Base(f) == name):
				own, found = append(own, n[s][f]...), true
			}
		}
		others = others || !found || isDir
	}
	if others {
		own = append(slices.Clone(n[s][everyOther]), own...)
	}
	return mergeNotices(own)
}

// ofCHIP are the notices of the connectedhomeip files; the holder alone
// when no header states one.
func (n Notices) ofCHIP(files []string) ([]Notice, error) {
	var out []Notice
	for _, f := range files {
		list, ok := n[CHIP][f]
		if !ok {
			return nil, fmt.Errorf("%s has no row of connectedhomeip's %s; `make header-report` writes it", NoticesFile, f)
		}
		out = append(out, list...)
	}
	if len(out) == 0 {
		return []Notice{{Holder: chipAuthors}}, nil
	}
	return mergeNotices(out), nil
}
