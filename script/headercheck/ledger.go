// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/headercheck/structure"
)

// This file is the ledger: every tracked file with the state of every check.
// It is computed from the tree and the committed records, offline, and stored
// nowhere, so no row of it can be out of date. What a script cannot compute is
// in the records: the measurements that need a clone (overlap.json,
// parallel.tsv) and the reads (reads.tsv, decided.tsv, exempt.tsv).

// state is the state of one check of one file.
type state uint8

const (
	// open: the check found something, or did not look at the file.
	open state = iota
	// measured: a script looked and found nothing.
	measured
	// read: somebody looked, and a committed row says what at.
	read
	// notApplicable: the check has no object in this file.
	notApplicable
	states
)

func (s state) String() string {
	return [states]string{"open", "measured clean", "read clean", "not applicable"}[s]
}

// cell is the state of one check of one file and why.
type cell struct {
	state state
	why   string
}

// check is a column of the ledger.
type check uint8

const (
	classCheck check = iota
	textCheck
	structureCheck
	noticeCheck
	wordingCheck
	specCheck
	checks
)

func (c check) String() string {
	return [checks]string{"class", "carried text", "structure", "notices", "wording", "specification"}[c]
}

// standing is what the ledger is computed from.
type standing struct {
	root      string
	names     []string
	tree      *fileheader.Tree
	record    snapshot
	exempt    []exemption
	parallels map[string][]parallel
	reads     map[string]fileheader.ReadRow
	header    *fileheader.Unchecked
	overlap   *fileheader.Unchecked
	spec      map[string]specRow
	// halfRead are the files whose row says that a part of them was not read,
	// and where it says so.
	halfRead map[string]string
	// pages are the notices of each module of the tree, by its directory.
	pages map[string]string
}

func readStanding(root string) (*standing, error) {
	s := &standing{root: root}
	var err error
	if s.names, err = fileheader.Tracked(root); err != nil {
		return nil, err
	}
	if s.tree, err = fileheader.ReadTracked(root, s.names); err != nil {
		return nil, err
	}
	if s.record, err = readSnapshot(filepath.Join(root, filepath.FromSlash(snapshotFile))); err != nil {
		return nil, err
	}
	if s.exempt, err = readExempt(filepath.Join(root, filepath.FromSlash(exemptFile))); err != nil {
		return nil, err
	}
	if s.parallels, err = readParallels(root); err != nil {
		return nil, err
	}
	if s.reads, err = fileheader.ReadReads(root); err != nil {
		return nil, err
	}
	if s.header, err = fileheader.ReadUnchecked(root, fileheader.HeaderCheck); err != nil {
		return nil, err
	}
	if s.overlap, err = fileheader.ReadUnchecked(root, fileheader.OverlapCheck); err != nil {
		return nil, err
	}
	if s.spec, err = readSpecRecord(root); err != nil {
		return nil, err
	}
	if s.halfRead, err = readHalfRead(root); err != nil {
		return nil, err
	}
	s.pages = map[string]string{}
	for _, name := range s.names {
		if base := path.Base(name); base != "NOTICE" && base != "THIRD-PARTY-NOTICES.md" {
			continue
		}
		page, err := s.source(name)
		if err != nil {
			return nil, err
		}
		s.pages[path.Dir(name)] += string(page)
	}
	return s, nil
}

// notRead is how a reason says that a part was left out of the read.
var notRead = regexp.MustCompile(`(?i)\b(?:not|never)\b(?: \w+){0,2} (?:compared|read|looked at|checked)\b|\bun(?:read|compared)\b`)

// readHalfRead collects the rows of the records of reads whose reason, the last
// column, says that a part was not read. A row stands for the whole file, so
// such a part would count as read.
func readHalfRead(root string) (map[string]string, error) {
	out := map[string]string{}
	for _, file := range []string{fileheader.ReadsFile, fileheader.DecidedFile, fileheader.ComparedFile} {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file))) //nolint:gosec // G304: a file of the checkout
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(raw)) {
			cols := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
			if strings.HasPrefix(line, "#") {
				continue
			}
			if m := notRead.FindString(cols[len(cols)-1]); m != "" {
				out[cols[0]] = fmt.Sprintf("its row of %s says %q: read that part and say what was found", file, m)
			}
		}
	}
	return out, nil
}

// module is the directory of the notices that go with name: those of the
// module it stands in, which is distributed by itself.
func (s *standing) module(name string) string {
	dir := path.Dir(name)
	for ; dir != "."; dir = path.Dir(dir) {
		if _, ok := s.pages[dir]; ok {
			break
		}
	}
	return dir
}

func (s *standing) source(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.root, filepath.FromSlash(name))) //nolint:gosec // G304: a tracked file
}

// current is the read of name whose code is still the file's; stale is set for
// one of other code.
func (s *standing) current(name string) (row fileheader.ReadRow, ok, stale bool, err error) {
	row, ok = s.reads[name]
	if !ok {
		return row, false, false, nil
	}
	src, err := s.source(name)
	if err != nil {
		return row, false, false, err
	}
	stale = fileheader.CodeHash(name, src) != row.Hash
	return row, !stale, stale, nil
}

// class is the class of name.
func (s *standing) class(name string) fileheader.Class {
	if s.tree.Has(name) {
		return s.tree.Class(name)
	}
	return s.header.Class(name)
}

// classCell holds what a file says of its origin to what a read found.
func (s *standing) classCell(name string) (cell, error) {
	if why, ok := s.halfRead[name]; ok {
		return cell{open, why}, nil
	}
	class := s.class(name)
	if class == "" {
		return cell{open, "no head and no row of unchecked.tsv gives it a class"}, nil
	}
	row, ok, _, err := s.current(name)
	if err != nil || !ok {
		return cell{measured, string(class)}, err
	}
	taken := row.Class == fileheader.ClassParallel || row.Class == fileheader.ClassPortedTest
	rows := s.tree.Compared().HasPortion(name)
	switch {
	case s.tree.StatesPort(name) && !taken && !rows && len(s.parallels[name]) == 0:
		return cell{open, "it says that it is a port, and the read found it to be " + string(row.Class)}, nil
	case class == fileheader.ClassPortedTest && !taken && !rows && row.Reason == "":
		return cell{open, "it is attributed as a ported test, and the read found it to be " + string(row.Class)}, nil
	case row.Class == fileheader.ClassPortedTest && class != fileheader.ClassPortedTest && class != fileheader.ClassParallel && row.Reason == "":
		return cell{open, "the read found cases of " + row.File + ", which it does not name"}, nil
	}
	return cell{read, string(class)}, nil
}

// text is the state of the carried text of name.
func (s *standing) text(name string) cell {
	if s.overlap.Excludes(name) {
		return cell{notApplicable, "left out by a row of unchecked.tsv"}
	}
	if !s.tree.Has(name) {
		return cell{open, "a file of no known form"}
	}
	quoted, runs := 0, 0
	for _, held := range []map[string][]recorded{s.record.CarriedRuns, s.record.CarriedShort} {
		for _, r := range held[name] {
			if slices.Contains(s.exempt, exemption{name, r.Source, r.File, r.Hash}) {
				quoted++
			} else {
				runs++
			}
		}
	}
	switch {
	case runs > 0:
		return cell{open, fmt.Sprintf("%d carried runs", runs)}
	case quoted > 0:
		return cell{read, "quotations and common words, by exempt.tsv"}
	}
	return cell{measured, "no carried run"}
}

// undeclared are the source files a measure finds name closely parallel to, by
// place, without those whose functions in common somebody compared and found to
// be no portion; compared is set when there are some.
func (s *standing) undeclared(name string) (left map[string]string, compared bool) {
	left = map[string]string{}
	for _, p := range s.parallels[name] {
		if src, ok := fileheader.ParseSource(p.Source); ok {
			if rows := s.tree.Compared().Of(name, src, p.File); len(rows) > 0 && !slices.ContainsFunc(rows, isPortion) {
				compared = true
				continue
			}
		}
		left[p.place()] = "measured by " + p.By
	}
	return left, compared
}

// structure is the state of the structure of name: closely parallel files say
// so, or a read says why they are not.
func (s *standing) structure(name string) (cell, error) {
	if !structure.Readable(name) {
		if path.Ext(name) == ".sh" {
			return s.shellStructure(name)
		}

		return cell{notApplicable, "no functions"}, nil
	}
	if !s.tree.Has(name) || s.class(name) == fileheader.ClassWritten {
		return cell{notApplicable, "its generator is measured"}, nil
	}
	row, ok, stale, err := s.current(name)
	if err != nil {
		return cell{}, err
	}
	left, compared := s.undeclared(name)
	if row.Class == fileheader.ClassParallel && (ok || stale) {
		why := "by a read"
		if stale {
			src, err := s.source(name)
			if err != nil {
				return cell{}, err
			}
			why = "by a read of earlier code: read it again, the code has the hash " + fileheader.CodeHash(name, src) + " now"
		}
		left[row.Source+" "+row.File] = why
	}
	declared := s.tree.Declarations(name)
	for _, d := range declared {
		at := d.Source.String() + " " + d.File
		_, found := left[at]
		found = found || slices.ContainsFunc(s.parallels[name], func(p parallel) bool { return p.place() == at })
		if !found && !slices.ContainsFunc(s.tree.Compared().Of(name, d.Source, d.File), isPortion) {
			return cell{open, fmt.Sprintf("line %d declares the structure of %s, and neither a measure nor a read finds it", d.Line, d.File)}, nil
		}
		if test := d.HeldBy(); test != "" && !s.tree.HasTest(test) {
			return cell{open, fmt.Sprintf("line %d names %s, which is no test", d.Line, test)}, nil
		}
		delete(left, at)
	}
	s.dropSaid(name, left, row, ok)
	switch {
	case len(left) == 0 && len(declared) > 0:
		return cell{measured, "declared"}, nil
	case len(left) == 0 && compared:
		return cell{read, "its functions in common with a source were compared, compared.tsv"}, nil
	case len(left) == 0 && ok:
		return cell{read, "read as " + string(row.Class)}, nil
	case len(left) == 0:
		return cell{measured, "below the thresholds, not read"}, nil
	case ok && row.Class != fileheader.ClassParallel && row.Reason != "" && !slices.ContainsFunc(sortedKeys(left), func(at string) bool { return strings.Contains(left[at], byOrder) }):
		return cell{read, row.Reason}, nil
	}
	at := sortedKeys(left)[0]
	return cell{open, fmt.Sprintf("it follows %s, %s, and does not say so. %s", at, left[at], ruleFour(at))}, nil
}

// dropSaid takes out of left what name says of itself: a test names the test
// file whose cases it has, and the row of its read, when it is current, says of a
// source file why name does not follow it.
func (s *standing) dropSaid(name string, left map[string]string, row fileheader.ReadRow, current bool) {
	ported := s.class(name) == fileheader.ClassPortedTest
	for at, by := range left {
		src, file, _ := strings.Cut(at, " ")
		order := strings.Contains(by, byOrder)
		if (ported && !order || isTestFile(name) && isTestSource(file)) && s.tree.NamesFile(name, src, file) ||
			order && current && strings.Contains(row.Reason, path.Base(file)) {
			delete(left, at)
		}
	}
}

// isTestFile reports whether a file of the module is a test, isTestSource
// whether one of a source is.
func isTestFile(name string) bool {
	return strings.HasSuffix(name, "_test.go") || strings.Contains(name, "/testdata/")
}

func isTestSource(name string) bool {
	return isSourceTest(name) || strings.Contains(name, ".test.")
}

// shellStructure is the state of a shell script: only a read closes it.
func (s *standing) shellStructure(name string) (cell, error) {
	row, ok, _, err := s.current(name)
	if err != nil || ok {
		return cell{read, "read as " + string(row.Class)}, err
	}
	src, err := s.source(name)
	return cell{open, "the functions of a shell script are not measured: read it and give reads.tsv its row, for the code with the hash " + fileheader.CodeHash(name, src)}, err
}

// ruleFour says what to do with a file that follows the source file at, a
// project and a path.
func ruleFour(at string) string {
	project, file, _ := strings.Cut(at, " ")
	return "Rule 4 of docs/reference/provenance.md: declare it, `// Structure: parallel to " + file + " (" + project + ") — <reason>.`, " +
		"or read it and give script/headercheck/reads.tsv the reason why it is not"
}

func isPortion(r fileheader.ComparedRow) bool { return r.Class == fileheader.ClassPortion }

// notices is the state of the notices of name.
func (s *standing) notices(name string) cell {
	if !s.tree.Has(name) || strings.HasSuffix(name, ".md") || !s.tree.Verdict(name).Sources().Any() {
		return cell{notApplicable, "no portion of another project"}
	}
	if _, err := s.tree.Want(name); err != nil {
		return cell{open, err.Error()}
	}
	for _, src := range s.tree.Verdict(name).Sources().List() {
		if page := s.pages[s.module(name)]; !strings.Contains(page, src.String()) {
			return cell{open, "the notices of its module do not name " + src.String()}
		}
	}
	return cell{measured, "its head and the notices of its module name every source"}
}

// wording is the state of what name says of other projects.
func (s *standing) wording(name string) cell {
	switch {
	case !s.tree.Has(name):
		return cell{notApplicable, "no comments and no prose"}
	case len(s.tree.Judging(name)) > 0:
		return cell{open, "a word that judges stands beside a project"}
	case s.tree.WordingDecided(name):
		return cell{read, "by decided.tsv"}
	}
	return cell{measured, "no word of judging.tsv beside a project"}
}

// specification is the state of the comparison with the specification's text,
// which the record holds for the words the file has.
func (s *standing) specification(name string) (cell, error) {
	raw, err := s.source(name)
	if err != nil {
		return cell{}, err
	}
	texts, ok, err := textOf(s.tree, s.header, name, raw)
	if err != nil {
		return cell{open, err.Error()}, nil //nolint:nilerr // a file that cannot be read is an open cell
	}
	held, compared := s.spec[name]
	switch {
	case !ok:
		return cell{notApplicable, "no text of the module"}, nil
	case len(capitals(texts)) > 0:
		return cell{open, fmt.Sprintf("line %d has a keyword in capitals: %s", capitals(texts)[0], inLowerCase)}, nil
	case !compared || held.hash != specHash(texts):
		return cell{open, "its words were not compared: run `make spectext-report`"}, nil
	case held.runs > 0:
		return cell{open, fmt.Sprintf("%d runs of the specification's words", held.runs)}, nil
	case slices.ContainsFunc(s.exempt, func(e exemption) bool { return e.file == name && e.source == specSource }):
		return cell{read, "by exempt.tsv"}, nil
	}
	return cell{measured, "no run of the specification's words"}, nil
}

// row is a line of the ledger.
type row struct {
	name  string
	cells [checks]cell
}

func (s *standing) ledger() ([]row, error) {
	out, errs := make([]row, len(s.names)), make([]error, len(s.names))
	fileheader.Each(len(s.names), func(i int) {
		r := row{name: s.names[i]}
		var err [3]error
		r.cells[classCheck], err[0] = s.classCell(r.name)
		r.cells[textCheck] = s.text(r.name)
		r.cells[structureCheck], err[1] = s.structure(r.name)
		r.cells[noticeCheck] = s.notices(r.name)
		r.cells[wordingCheck] = s.wording(r.name)
		r.cells[specCheck], err[2] = s.specification(r.name)
		out[i], errs[i] = r, cmpErr(err[:])
	})
	return out, cmpErr(errs)
}

func cmpErr(errs []error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// count is the number of files in each state, by check.
func count(rows []row) (out [checks][states]int) {
	for i := range rows {
		for c, cell := range rows[i].cells {
			out[c][cell.state]++
		}
	}
	return out
}

// runLedger prints the totals, and with all the cells every one that is not
// clean by a measure.
func runLedger(w *bytes.Buffer, root string, all bool) error {
	s, err := readStanding(root)
	if err != nil {
		return err
	}
	rows, err := s.ledger()
	if err != nil {
		return err
	}
	for i := range rows {
		for c, cell := range rows[i].cells {
			if all || cell.state == open {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", rows[i].name, check(c), cell.state, cell.why) //nolint:gosec // G115: an index of the checks
			}
		}
	}
	for c, n := range count(rows) {
		fmt.Fprintf(w, "ledger: %-14s", check(c)) //nolint:gosec // G115: an index of the checks
		for st, k := range n {
			fmt.Fprintf(w, " %5d %s,", k, state(st)) //nolint:gosec // G115: an index of the states
		}
		fmt.Fprintf(w, " %d files\n", len(rows))
	}
	unread := 0
	for _, name := range s.names {
		if strings.HasSuffix(name, ".go") && s.class(name) != fileheader.ClassWritten {
			if _, ok, _, err := s.current(name); err != nil {
				return err
			} else if !ok {
				unread++
			}
		}
	}
	fmt.Fprintf(w, "ledger: %d Go files have a class by what they say and by measures only\n", unread)
	return nil
}
