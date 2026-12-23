// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package docscheck

import (
	"bytes"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// workingNote is one kind of reference that leads nowhere: to a working note
// that is not in the repository, or to a label only such a note explains.
type workingNote struct {
	kind string
	re   *regexp.Regexp
}

// workingNotes are the references a reader cannot follow. An identifier
// that resolves is none of them: a BD row, an ADR, an issue or pull request
// number, a certification case, a finding the open registers hold.
var workingNotes = []workingNote{
	{"path of a working note", regexp.MustCompile(`\b(?:notes/(?:briefs|reviews?|reads|audits|handover|manual-test-plan)|docs/(?:history|concept))[\w./-]*`)},
	{"finding", regexp.MustCompile(`\b(?:R[2-9]-(?:[PC]\d(?:-\w[\w-]*)?|[a-z]+-\d+)|[WN]\d[a-z]?-[a-z]+\d*[a-z]?-\d+|N-[a-z]+\d*-\d+|P\d+[SF]?-[a-z]+-\d+|DR\d[a-z]-[\w-]+|RR\d[a-z]-\d+|F-[0-9a-f]{8}-C?\d+|WC-[A-Z]\w*(?:-\w+)*)\b`)},
	{"review", regexp.MustCompile(`\b[Rr]eview (?:II?|2026-\d+|wave [A-Z]|findings? #?\d+|#\d+|[A-Z]\d* #\d+|W\d [A-Z]\d)\b`)},
	{"decision", regexp.MustCompile(`\b(?:[Oo]wner decisions?|[Cc]oordinator decisions?|[Dd]ecisions? [A-Z]?-?\d+)\b`)},
	{"phase, wave or brief", regexp.MustCompile(`\b(?:review phase \d|[Pp]hase \d+[ab]\b|phase [1-9]\d?\b|wave (?:v?\d|[A-Z]\d*\b)|[Bb]rief [A-Z]{1,2}\d?\b|fact notes?\b|concept v\d)`)},
	{"reader of a working note", regexp.MustCompile(`\b(?:Fable|Sonnet)\b`)},
}

// adrBefore is an ADR, or its page, named before a decision's number: its own decision.
var adrBefore = regexp.MustCompile(`(?:ADR[- ]\d+(?:'s)?,?|docs/adr/[\w-]+\.md)\s*$`)

// adrAfter is an ADR named after it.
var adrAfter = regexp.MustCompile(`^ of ADR[- ]\d+`)

// openRegisterIDs are the findings the open registers define.
func openRegisterIDs(t *testing.T) map[string]bool {
	t.Helper()
	return registerIDs(t, "by_design.md", "matter_behaviour_findings.md")
}

// registerIDs are the findings the named registers of notes/parity define,
// as the first cell of a row, a heading or a list entry.
func registerIDs(t *testing.T, registers ...string) map[string]bool {
	t.Helper()
	def := regexp.MustCompile("(?m)^\\s*(?:\\|\\s*|#+\\s+|[-*]\\s+)(?:\\*\\*|`)*([A-Z]\\w*(?:-\\w+)+)")
	ids := map[string]bool{}
	for _, f := range registers {
		data, err := os.ReadFile(filepath.Join(repoRoot, "notes", "parity", f))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range def.FindAllStringSubmatch(string(data), -1) {
			ids[m[1]] = true
		}
	}
	return ids
}

// workingNoteRefs returns the references text holds, each with its kind.
func workingNoteRefs(text string, open map[string]bool) []string {
	var out []string
	for _, n := range workingNotes {
		for _, m := range n.re.FindAllStringIndex(text, -1) {
			ref := text[m[0]:m[1]]
			if open[ref] {
				continue
			}
			if n.kind == "decision" && (adrBefore.MatchString(text[:m[0]]) || adrAfter.MatchString(text[m[1]:])) {
				continue
			}
			out = append(out, n.kind+" "+ref)
		}
	}
	return out
}

// workingNoteFixtures are the strings that hold such a name on purpose: a
// path a test feeds to the code under test, by file.
var workingNoteFixtures = map[string]string{
	"chiptool_trigger_test.go":                   "notes/audits/matter-threat-model.md",
	"internal/chiptool/workflow_verdict_test.go": "notes/review/decisions.md",
	"script/citecheck/constructrun.go":           "docs/history/",
	"script/docscheck/docscheck_test.go":         "docs/history",
	"script/testparity/register_test.go":         "phase 23",
}

// TestNoWorkingNoteInGo: no tracked Go file refers, in a comment or a
// string, to a working note or to a label only such a note explains. Say
// what holds and why; a divergence is a row of notes/parity/by_design.md.
func TestNoWorkingNoteInGo(t *testing.T) {
	t.Parallel()
	open := openRegisterIDs(t)
	list, err := exec.Command("git", "-C", repoRoot, "ls-files", "-z", "--", "*.go").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	files := 0
	for f := range strings.SplitSeq(string(list), "\x00") {
		if f == "" || f == "script/docscheck/workingnotes_test.go" || strings.HasPrefix(f, "notes/briefs/") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(repoRoot, f))
		if os.IsNotExist(err) {
			continue // deleted in the working tree
		}
		if err != nil {
			t.Fatal(err)
		}
		files++
		for _, p := range goProse(src) {
			if fix, ok := workingNoteFixtures[f]; ok {
				p.text = strings.ReplaceAll(p.text, fix, "")
			}
			for _, ref := range workingNoteRefs(p.text, open) {
				t.Errorf("%s:%d: %s: a reader cannot follow it; say what holds and why", f, p.line, ref)
			}
		}
	}
	if files < 500 {
		t.Fatalf("only %d Go files read; the list is broken", files)
	}
}

// workingNotesAllowed are the references that resolve in the file, or the
// directory, named: the kind and the pattern of what it may hold.
var workingNotesAllowed = []struct {
	path, kind string
	re         *regexp.Regexp
	why        string
}{
	{"docs/roadmap.md", "phase, wave or brief", regexp.MustCompile(`^[Pp]hase \d+[a-z]?$`), "its own tables define the phases"},
	{"docs/concept-v13-roadmap-extension.md", "phase, wave or brief", regexp.MustCompile(`^[Pp]hase \d+[a-z]?$`), "its own tables define the phases"},
	{"docs/roadmap.md", "path of a working note", regexp.MustCompile(`^docs/concept-v13-roadmap-extension\.md$`), "the page is in the repository"},
	{"docs/roadmap.md", "phase, wave or brief", regexp.MustCompile(`^concept v1$`), "the page linked beside it"},
	{"docs/adr/", "decision", regexp.MustCompile(`^(?:[Oo]wner decisions?|[Dd]ecisions? \d+)$`), "an ADR names who decided, and its own decisions"},
	{"docs/adr/", "path of a working note", regexp.MustCompile(`^notes/audits/architecture-(?:re)?(?:analysis|assessment)-2026-06-15\.md$`), "a page of OpenCCU-Loom's repository, linked"},
	{"AGENTS.md", "", regexp.MustCompile(``), "the rules of the working process"},
	{"notes/reference/read-matterjs-delta-862ad75f.md", "phase, wave or brief", regexp.MustCompile(`^phase 1$`), "a title of a matter.js test, quoted"},
	{"CLAUDE.md", "", regexp.MustCompile(``), "the rules of the working process"},
}

// pageFixtures are the tracked files that are no text of this repository:
// data a test feeds, records a generator writes from other files, texts of
// others.
var pageFixtures = regexp.MustCompile(`(?:^|/)testdata/|^script/(?:headercheck/.*\.tsv|reachability/inventory\.json|citecheck/.*\.json)$|(?:^|/)licenses/|(?:^|/)LICENSE$|(?:^|/)go\.sum$|^parity/`)

// TestNoWorkingNoteInPages: no other tracked text file — page, register,
// workflow, SQL, script, Makefile, changelog — refers to a working note or
// to a label only such a note explains. They may name the findings
// the parity registers define, the closed ones among them.
func TestNoWorkingNoteInPages(t *testing.T) {
	t.Parallel()
	ids := registerIDs(t, "by_design.md", "matter_behaviour_findings.md", "matter_behaviour_findings_closed.md")
	list, err := exec.Command("git", "-C", repoRoot, "ls-files", "-z").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	files := 0
	for f := range strings.SplitSeq(string(list), "\x00") {
		if f == "" || strings.HasSuffix(f, ".go") || pageFixtures.MatchString(f) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(repoRoot, f))
		if os.IsNotExist(err) {
			continue // deleted in the working tree
		}
		if err != nil {
			t.Fatal(err)
		}
		if !utf8.Valid(src) || bytes.IndexByte(src, 0) >= 0 {
			continue
		}
		files++
		for _, p := range pageProse(string(src), strings.HasSuffix(f, ".json")) {
		refs:
			for _, ref := range workingNoteRefs(p.text, ids) {
				for _, a := range workingNotesAllowed {
					if strings.HasPrefix(f, a.path) && (a.kind == "" || strings.HasPrefix(ref, a.kind+" ") && a.re.MatchString(ref[len(a.kind)+1:])) {
						continue refs
					}
				}
				t.Errorf("%s:%d: %s: a reader cannot follow it; say what holds and why", f, p.line, ref)
			}
		}
	}
	if files < 150 {
		t.Fatalf("only %d text files read; the list is broken", files)
	}
}

// pagePrefix is what a line of a page, a script or a workflow may open with
// before its words: a comment sign, a quote sign.
var pagePrefix = regexp.MustCompile(`^\s*(?:(?:@?#+|//+|--|>|\*)\s+)?`)

// pageProse returns the paragraphs of a text, each on one line, so a
// reference broken over two lines is found. With lines set every line is
// one of its own: a record.
func pageProse(text string, lines bool) []prose {
	var out []prose
	open := false
	for i, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l[len(pagePrefix.FindString(l)):])
		switch {
		case l == "":
			open = false
		case open && !lines:
			out[len(out)-1].text += " " + l
		default:
			out = append(out, prose{i + 1, l})
			open = true
		}
	}
	return out
}

// prose is a run of line comments, a block comment or a string.
type prose struct {
	line int
	text string
}

// goProse returns the comments and strings of src. Line comments on
// consecutive lines are one text, so a reference broken over two lines is
// found.
func goProse(src []byte) []prose {
	fset := token.NewFileSet()
	file := fset.AddFile("", -1, len(src))
	var s scanner.Scanner
	s.Init(file, src, nil, scanner.ScanComments)
	var out []prose
	last := -1 // the line of the line comment before
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		line := file.Line(pos)
		switch {
		case tok == token.COMMENT && strings.HasPrefix(lit, "//"):
			lit = strings.TrimSpace(strings.TrimPrefix(lit, "//"))
			if last == line-1 {
				out[len(out)-1].text += " " + lit
			} else {
				out = append(out, prose{line, lit})
			}
			last = line
		case tok == token.COMMENT, tok == token.STRING:
			out = append(out, prose{line, strings.Join(strings.Fields(lit), " ")})
			last = -1
		}
	}
}

// TestWorkingNoteRefs holds the patterns on both sides.
func TestWorkingNoteRefs(t *testing.T) {
	t.Parallel()
	open := map[string]bool{"F-effbe215-3": true, "R2-P6-fsm-1412": true}
	for _, text := range []string{
		"see notes/briefs/x.md", "the plan in docs/history/a.md", "(review II, x)", "(R2-P6-doc-0703)", "(W4-ctlint-07)",
		"(F-db021da0-7)", "(owner decision 173)", "since decision 282", "phase 6a", "phase 37", "wave v0.36.0", "brief CK-2", "concept v14 §H",
		"review finding #26", "P10-err-6603", "N4-read-1", "DR5a-ci-13",
	} {
		if len(workingNoteRefs(text, open)) == 0 {
			t.Errorf("%q passes", text)
		}
	}
	for _, text := range []string{
		"ADR 0024 decision 5", "docs/adr/0030-x.md decision 5", "decision 2 of ADR 0027", "BD-Matter-OTARequestor-HTTPS", "TC-IDM-3.1", "issue #595",
		"F-effbe215-3", "R2-P6-fsm-1412", "PQC Phase 1", "microwave 3", "a review diff", "the owner's session", "P-256",
	} {
		if got := workingNoteRefs(text, open); len(got) != 0 {
			t.Errorf("%q: %v", text, got)
		}
	}
	two := goProse([]byte("package x\n\n// a rule (review\n// II)\nvar _ = `s`\n"))
	if len(two) != 2 || len(workingNoteRefs(two[0].text, nil)) != 1 {
		t.Errorf("a reference over two lines: %v", two)
	}
	page := pageProse("# head\n\n# a rule (review\n#   II)\non: x\n", false)
	if len(page) != 2 || page[1].line != 3 || len(workingNoteRefs(page[1].text, nil)) != 1 {
		t.Errorf("a reference over two lines of a page: %v", page)
	}
}
