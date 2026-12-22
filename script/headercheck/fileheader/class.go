// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Class is where a file comes from, by what it says. It is derived at every
// check and stored nowhere.
type Class string

// The classes (docs/reference/provenance.md).
const (
	// ClassOwn: the file states no source, or none beyond a fact.
	ClassOwn Class = "own"
	// ClassMirrors: the file cites the source whose behaviour it has.
	ClassMirrors Class = "mirrors behaviour"
	// ClassParallel: the file declares the source file whose structure it has.
	ClassParallel Class = "parallel structure"
	// ClassPortedTest: a test file that names or registers the test it ports.
	ClassPortedTest Class = "ported test"
	// ClassLayout: only a read finds it. What the file has in common with a
	// source file is the protocol's: the fields of a message in their order, the
	// steps of a derivation. The row names the section of the specification.
	ClassLayout Class = "protocol layout"
	// ClassWritten: a program writes the file.
	ClassWritten Class = "generated"
	// ClassData: a file without a head, by a row of [UncheckedFile]: test data,
	// a list, a page of configuration. The row says what it is.
	ClassData Class = "data"
	// ClassThirdParty: a text of someone else kept verbatim, by a row of
	// [UncheckedFile].
	ClassThirdParty Class = "third party"
)

// Declaration is the statement of a file that it has the structure of a
// source file, one comment of its own:
//
//	Structure: parallel to <path> (<project>) — <reason>.
type Declaration struct {
	Line   int
	Source Source
	File   string
	Reason string
}

var (
	declaring   = regexp.MustCompile(`^Structure:`)
	declaration = regexp.MustCompile(`^Structure: parallel to (\S+) \(([^()]+)\) — (.+)\.$`)

	// reasons are why a file keeps the structure of a source file.
	reasons = []*regexp.Regexp{
		regexp.MustCompile(`^pin lifts are followed function by function$`),
		regexp.MustCompile(`^the order of its steps is the behaviour, held by (Test\w+)$`),
		regexp.MustCompile(`^the protocol fixes its steps$`),
	}
)

// declarations reads the declarations among blocks; wrong is what is wrong
// with them, "" for nothing.
func declarations(blocks []Block) (out []Declaration, wrong string) {
	for _, b := range blocks {
		text := plain(b.Text)
		if !declaring.MatchString(text) {
			continue
		}
		m := declaration.FindStringSubmatch(text)
		if m == nil {
			return nil, fmt.Sprintf("line %d: a declaration reads \"Structure: parallel to <path> (<project>) — <reason>.\", in a comment of its own", b.Line)
		}
		src, ok := parseSource(m[2])
		if !ok {
			return nil, fmt.Sprintf("line %d: %q is no source", b.Line, m[2])
		}
		if !slices.ContainsFunc(reasons, func(re *regexp.Regexp) bool { return re.MatchString(m[3]) }) {
			return nil, fmt.Sprintf("line %d: %q is none of the reasons of docs/reference/provenance.md", b.Line, m[3])
		}
		out = append(out, Declaration{b.Line, src, m[1], m[3]})
	}
	return out, ""
}

// Declarations are the source files the file called name declares.
func (t *Tree) Declarations(name string) []Declaration { return t.files[name].declared }

// HeldBy is the test the declaration's reason names, "" for none.
func (d Declaration) HeldBy() string {
	if m := reasons[1].FindStringSubmatch(d.Reason); m != nil {
		return m[1]
	}
	return ""
}

// HasTest reports whether a test file of the tree has a test called test.
func (t *Tree) HasTest(test string) bool {
	for _, f := range t.files {
		if slices.Contains(f.tests, test) {
			return true
		}
	}
	return false
}

// NamesFile reports whether a rule gives the file called name a portion of
// file, a path of the project called source.
func (t *Tree) NamesFile(name, source, file string) bool {
	src, ok := parseSource(source)
	return ok && slices.ContainsFunc(t.Verdict(name).named[src], func(f string) bool {
		return f == file || f != "" && path.Base(f) == path.Base(file)
	})
}

// StatesPort reports whether name says in words that it is a port of a
// source, and declares no structure.
func (t *Tree) StatesPort(name string) bool {
	return !isTest(name) && t.Verdict(name).By[Port].Any() && len(t.Declarations(name)) == 0
}

// mirroring is a citation of a source's behaviour.
var mirroring = regexp.MustCompile(citedFile + `|(?i)\bmatter\.js\b|\bmatterjs-server\b|\bconnectedhomeip\b|\bchip's\b`)

// Class is the class of the file called name, one the tree read.
func (t *Tree) Class(name string) Class {
	f, v := t.files[name], t.Verdict(name)
	switch {
	case v.Generated || f.written:
		return ClassWritten
	case len(f.declared) > 0:
		return ClassParallel
	case isTest(name) && (v.By[NamesTest].Any() || v.By[Registered].Any() || v.By[Port].Any()):
		return ClassPortedTest
	case v.Sources().Any() || slices.ContainsFunc(f.blocks, func(b Block) bool { return mirroring.MatchString(b.Text) }):
		return ClassMirrors
	}
	return ClassOwn
}

// CodeHash is the hash of a file without its comments: what a read of its
// structure judged. Another comment leaves it as it is, any change of the code
// does not. A file that is not Go is hashed without its header lines.
func CodeHash(name string, src []byte) string {
	h := sha256.New()
	if isGo(name) {
		fset := token.NewFileSet()
		file := fset.AddFile("", fset.Base(), len(src))
		var sc scanner.Scanner
		sc.Init(file, src, func(token.Position, string) {}, 0)
		for {
			_, tok, lit := sc.Scan()
			if tok == token.EOF {
				break
			}
			_, _ = fmt.Fprintf(h, "%s %s\n", tok, cmp.Or(strings.TrimSpace(lit), tok.String()))
		}
	} else {
		lines := strings.Split(string(src), "\n")
		if at, _, _, ok := Head(lines); ok {
			lines = slices.Delete(lines, at, at+1)
		}
		_, _ = h.Write([]byte(strings.Join(lines, "\n")))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// FollowedFile lists the functions a read found to follow one of a source
// that their file does not name: path, source, source file and its lines, at
// the commit the module follows the source at. The file names the source for
// them.
const FollowedFile = "script/headercheck/followed.tsv"

// ReadsFile lists the files somebody read against the sources: path; the
// [CodeHash] of what was read; the class it was found to have; the source and
// its file, or "-" twice; "whole" or "passages"; and why, "-" where no measure
// says otherwise. A row holds as long as the code is the one that was read.
const ReadsFile = "script/headercheck/reads.tsv"

// ReadRow is one row of [ReadsFile].
type ReadRow struct {
	Path, Hash   string
	Class        Class
	Source, File string
	Whole        bool
	Reason       string
}

// ReadReads reads the list of the module at root.
func ReadReads(root string) (map[string]ReadRow, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ReadsFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseReads(string(raw))
}

// ParseReads reads the list from its text.
func ParseReads(text string) (map[string]ReadRow, error) {
	out := map[string]ReadRow{}
	classes := []Class{ClassOwn, ClassMirrors, ClassParallel, ClassPortedTest, ClassLayout}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 7 || slices.Contains(cols, "") || !slices.Contains(classes, Class(cols[2])) || cols[5] != "whole" && cols[5] != "passages" {
			return nil, fmt.Errorf("%s:%d: want path, hash, class, source, source file, whole or passages, and reason, separated by tabs", ReadsFile, i+1)
		}
		if _, ok := out[cols[0]]; ok {
			return nil, fmt.Errorf("%s:%d: %s is there twice", ReadsFile, i+1, cols[0])
		}
		r := ReadRow{Path: cols[0], Hash: cols[1], Class: Class(cols[2]), Source: cols[3], File: cols[4], Whole: cols[5] == "whole", Reason: cols[6]}
		if r.Reason == "-" {
			r.Reason = ""
		}
		if r.Class == ClassLayout && !section.MatchString(r.Reason) {
			return nil, fmt.Errorf("%s:%d: a protocol layout names its section of the specification, as §4.13.2", ReadsFile, i+1)
		}
		out[r.Path] = r
	}
	return out, nil
}

// section is a section number of the specification.
var section = regexp.MustCompile(`§\d+(?:\.\d+)+`)

// Followed is the read [FollowedFile].
type Followed struct {
	byPath map[string]origins
	rows   []Row
}

// ReadFollowed reads the list of the module at root.
func ReadFollowed(root string) (*Followed, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(FollowedFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseFollowed(string(raw))
}

var lineRanges = regexp.MustCompile(`^\d+(?:-\d+)?(?:, \d+(?:-\d+)?)*$`)

// ParseFollowed reads the list from its text.
func ParseFollowed(text string) (*Followed, error) {
	f := &Followed{byPath: map[string]origins{}}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 4 || cols[0] == "" || cols[2] == "" || !lineRanges.MatchString(cols[3]) {
			return nil, fmt.Errorf("%s:%d: want path, source, source file and its lines, separated by tabs", FollowedFile, i+1)
		}
		src, ok := parseSource(cols[1])
		if !ok {
			return nil, fmt.Errorf("%s:%d: %q is no source", FollowedFile, i+1, cols[1])
		}
		r := Row{Path: cols[0], Source: src, File: cols[2]}
		if n := len(f.rows); n > 0 && compareRows(f.rows[n-1], r) >= 0 {
			return nil, fmt.Errorf("%s:%d: %s is not in order, or is there twice", FollowedFile, i+1, r.Path)
		}
		f.rows = append(f.rows, r)
		o := f.byPath[r.Path]
		o[src] = append(o[src], r.File)
		f.byPath[r.Path] = o
	}
	return f, nil
}

// Rows are the rows of the list, sorted.
func (f *Followed) Rows() []Row { return f.rows }

// Followed is the list of the functions that follow one of a source.
func (t *Tree) Followed() *Followed { return t.followed }
