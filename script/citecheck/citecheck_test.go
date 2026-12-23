// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// The ratchet tests in this file check the COMMITTED drift.json and
// summary.md: that they parse, agree with each other, and that the number of
// drifted citations sits exactly on its ratchet. Like the reachability
// inventory's tests they do not re-run the check — that needs the matter.js
// clone; `make cite-check` and the cite-check CI job regenerate the
// artefacts and fail when they moved. The other tests run the collector and
// the checker against testdata/sample.go.txt and an in-memory tree.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// citecheckDriftRatchet is the number of citations the committed drift.json
// is allowed to list as drifted.
//
// It is an exact ratchet, checked in both directions on purpose, as
// reachabilityUnreachedRatchet is: growth has to be justified in the commit
// that raises it, and a drop has to be locked in by lowering it.
const citecheckDriftRatchet = 124

// citecheckOffPinRatchet is the number of line citations checked at a
// matter.js commit other than the pin: their sentence names that commit
// (`at <sha>`, a sha opening or closing a parenthesis, "matter.js <sha>",
// "pin <sha>", "HEAD <sha>"), so they are
// measured there and not at the pin. The committed summary.md carries the
// count and the rows per commit; exact in both directions, as
// citecheckDriftRatchet: a new off-pin citation needs its justification in
// the commit that raises it, and a citation re-read and re-labelled at the
// pin lowers it in the same commit. The goal is 0. File-only mentions,
// bare line parts and chip citations at a commit other than the harness
// commit are counted in summary.md beside it, not held.
//
// What stays off the pin says where a test port was taken from, compares
// commits, or waits for a change of the code.
const citecheckOffPinRatchet = 9

// offPinRowRE reads the off-pin row of summary.md.
var offPinRowRE = regexp.MustCompile(`(?m)^\| ` + regexp.QuoteMeta(offPinRow) + ` \| (\d+) \|$`)

func TestCitecheckOffPinOnRatchet(t *testing.T) {
	data, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatalf("read the committed summary.md: %v", err)
	}
	m := offPinRowRE.FindSubmatch(data)
	if m == nil {
		t.Fatal("summary.md carries no off-pin row (regenerate with make cite-report)")
	}
	n, _ := strconv.Atoi(string(m[1]))
	if n != citecheckOffPinRatchet {
		t.Errorf("summary.md counts %d line citations checked at a matter.js commit other than the pin, the ratchet is %d: a rise needs its justification in the commit, a drop lowers citecheckOffPinRatchet in the same commit", n, citecheckOffPinRatchet)
	}
	// The rows per commit add up to the count.
	sum := 0
	for _, row := range regexp.MustCompile("(?m)^\\| `([0-9a-f]+)` \\| (\\d+) \\| (\\d+) \\|$").FindAllSubmatch(data, -1) {
		k, _ := strconv.Atoi(string(row[2]))
		sum += k
	}
	if sum != n {
		t.Errorf("the off-pin rows per commit add up to %d, the count is %d", sum, n)
	}
}

func readDrift(t *testing.T) []driftEntry {
	t.Helper()
	data, err := os.ReadFile("drift.json")
	if err != nil {
		t.Fatalf("read the committed drift.json: %v (regenerate with make cite-report)", err)
	}
	var drift []driftEntry
	if err := json.Unmarshal(data, &drift); err != nil {
		t.Fatalf("drift.json does not parse: %v", err)
	}
	return drift
}

func TestCitecheckDriftOnRatchet(t *testing.T) {
	drift := readDrift(t)
	if got := len(drift); got != citecheckDriftRatchet {
		t.Errorf("drift.json lists %d drifted citations, the ratchet is %d: a rise needs its justification in the commit, a drop lowers citecheckDriftRatchet in the same commit", got, citecheckDriftRatchet)
	}
	sorted := sort.SliceIsSorted(drift, func(i, j int) bool {
		a, b := drift[i], drift[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Citation < b.Citation
	})
	if !sorted {
		t.Error("drift.json is not sorted by file, line and citation")
	}
	for _, d := range drift {
		if d.File == "" || d.Line < 1 || d.Citation == "" || d.Resolved == "" || d.Identifier == "" || d.Nearest < 1 {
			t.Errorf("incomplete drift entry %+v", d)
		}
	}
}

func TestCitecheckSummaryAgreesWithDrift(t *testing.T) {
	data, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatalf("read the committed summary.md: %v", err)
	}
	m := regexp.MustCompile(`\| \*\*Drift\*\* \| (\d+) \|`).FindSubmatch(data)
	if m == nil {
		t.Fatal("summary.md carries no Drift row")
	}
	n, _ := strconv.Atoi(string(m[1]))
	if got := len(readDrift(t)); n != got {
		t.Errorf("summary.md says %d drifted, drift.json lists %d", n, got)
	}
	pin, err := readPin(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "`"+pin+"`") {
		t.Errorf("summary.md was not measured at the pin %s", pin)
	}
}

// fakeTree is an in-memory matter.js tree.
type fakeTree map[string][]string

func (f fakeTree) files() []string {
	out := make([]string, 0, len(f))
	for p := range f {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (f fakeTree) content(p string) ([]string, error) {
	lines, ok := f[p]
	if !ok {
		return nil, fmt.Errorf("%s: missing", p)
	}
	return lines, nil
}

// file returns n filler lines with the given lines set (1-based).
func file(n int, set map[int]string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "  // filler"
	}
	for l, s := range set {
		out[l-1] = s
	}
	return out
}

func sampleTree() fakeTree {
	return fakeTree{
		"packages/core/src/Widget.ts":  file(70, map[int]string{1: "export class Widget {", 2: "  run() {}", 3: "  stop() {}", 60: "  runFast() {}"}),
		"packages/core/src/Gadget.ts":  file(40, map[int]string{1: "// knot", 2: "export class Gadget {", 30: "  #tie() {}"}),
		"packages/other/lib/Gadget.ts": file(5, nil),
		"packages/a/index.ts":          file(3, nil),
		"packages/b/index.ts":          file(3, nil),
		"packages/protocol/src/certificate/DeviceAttestationValidator.ts": file(40, map[int]string{30: "function idHex() {}"}),
	}
}

func sampleCitations(t *testing.T) []citation {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "sample.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	cites, _ := collectFile("sample.go", string(src))
	return cites
}

// expectation is testdata/expect.json: what sample.go.txt yields against
// sampleTree. The citation texts live there, not here, so the guard does
// not read them as the module's own.
type expectation struct {
	Citations []struct {
		Line     int      `json:"line"`
		Text     string   `json:"text"`
		Path     string   `json:"path"` // compared when set
		Bare     bool     `json:"bare"`
		Idents   []string `json:"idents"`
		Attached []string `json:"attached"`
		Shas     []string `json:"shas"`
	} `json:"citations"`
	Results map[string]string `json:"results"`
	Fixes   map[string]string `json:"fixes"`
	Owner   []string          `json:"owner"`
}

func readExpectation(t *testing.T) expectation {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "expect.json"))
	if err != nil {
		t.Fatal(err)
	}
	var e expectation
	if err := json.Unmarshal(data, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestCollect(t *testing.T) {
	wants := readExpectation(t).Citations
	got := sampleCitations(t)
	if len(got) != len(wants) {
		for _, c := range got {
			t.Logf("%d %s %v", c.Line, c.Text, c.Idents)
		}
		t.Fatalf("collected %d citations, want %d", len(got), len(wants))
	}
	for i, w := range wants {
		c := got[i]
		if c.Line != w.Line || c.Text != w.Text || c.Bare != w.Bare || w.Path != "" && c.Path != w.Path ||
			!slices.Equal(c.Idents, w.Idents) || !slices.Equal(c.Attached, w.Attached) || !slices.Equal(c.Shas, w.Shas) {
			t.Errorf("citation %d = line %d %q path %q bare %v idents %v attached %v shas %v, want %+v", i, c.Line, c.Text, c.Path, c.Bare, c.Idents, c.Attached, c.Shas, w)
		}
	}
}

func TestCheckAndDerive(t *testing.T) {
	e := readExpectation(t)
	tr := sampleTree()
	cites := sampleCitations(t)
	results := make([]result, 0, len(cites))
	for _, c := range cites {
		results = append(results, check(tr, c))
	}
	by := func(kind string) result {
		for _, r := range results {
			if fmt.Sprintf("%d %s", r.cite.Line, r.cite.Text) == e.Results[kind] {
				return r
			}
		}
		t.Fatalf("no result for %s (%s)", kind, e.Results[kind])
		return result{}
	}
	if r := by("basename"); r.rule != ruleBasename || r.drift == nil || r.drift.Nearest != 60 || r.drift.Occurrences != 1 || !r.attached {
		t.Errorf("basename: %+v, want attached drift to 60", r)
	}
	if r := by("exact"); r.rule != ruleExact || r.drift != nil || r.hard != "" || !r.checked {
		t.Errorf("exact: %+v", r)
	}
	if r := by("suffix"); r.rule != ruleSuffix || r.drift == nil || r.attached {
		t.Errorf("suffix: %+v, want unattached drift", r)
	}
	if r := by("ambiguous"); r.hard != errAmbiguous || len(r.candidates) != 2 {
		t.Errorf("ambiguous: %+v, want two candidates", r)
	}
	if r := by("beyond"); r.hard != errLine || r.length != 70 {
		t.Errorf("beyond: %+v, want beyond 70 lines", r)
	}
	if r := by("unnamed"); r.checked || r.hard != "" {
		t.Errorf("a citation without names is checked hard only: %+v", r)
	}
	// An alias resolves to the file it stands for, and its fix keeps the
	// alias (expect.json, "fixes").
	if r := by("alias"); r.rule != ruleExact || r.drift == nil || r.drift.Nearest != 30 || !r.attached {
		t.Errorf("alias: %+v, want an exact path with attached drift to 30", r)
	}

	sum := summarise("pin", results)
	if sum.citations != 21 || sum.files != 1 || len(sum.hard) != 4 || len(sum.drift) != 3 {
		t.Errorf("summary: %d citations, %d files, %d hard, %d drift; want 21, 1, 4, 3", sum.citations, sum.files, len(sum.hard), len(sum.drift))
	}
	// The two bare parts are checked and counted on their own: never a
	// citation, a hard error or a drift of the run.
	if sum.bare != 2 || sum.bareHard != 0 {
		t.Errorf("summary: %d bare parts, %d with a hard error; want 2, 0", sum.bare, sum.bareHard)
	}
	dir := t.TempDir()
	if err := writeArtefacts(dir, sum); err != nil {
		t.Fatal(err)
	}
	md, _ := os.ReadFile(filepath.Join(dir, "summary.md"))
	if !strings.Contains(string(md), "| **Drift** | 3 |") || !strings.Contains(string(md), "## Hard errors") {
		t.Errorf("summary.md:\n%s", md)
	}

	fixes, owner, err := derive(tr, results)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixes) != len(e.Fixes) {
		t.Errorf("fixes = %+v, want %v", fixes, e.Fixes)
	}
	for _, f := range fixes {
		if want := e.Fixes[fmt.Sprintf("%d %s", f.Line, f.Old)]; f.New != want {
			t.Errorf("fix %+v, want new %q", f, want)
		}
	}
	problems := make([]string, 0, len(owner))
	for _, o := range owner {
		problems = append(problems, fmt.Sprintf("%d %s %s", o.Line, o.Citation, o.Problem))
	}
	sort.Strings(problems)
	if !slices.Equal(problems, e.Owner) {
		t.Errorf("owner = %v, want %v", problems, e.Owner)
	}
	if err := writeFixes(filepath.Join(dir, "fixes.json"), tr, results); err != nil {
		t.Fatal(err)
	}
}

func TestResolveAndSuffix(t *testing.T) {
	tr := sampleTree()
	for _, tc := range []struct{ cited, resolved, rule string }{
		{"../matter.js/packages/core/src/Widget.ts", "packages/core/src/Widget.ts", ruleExact},
		{"matter.js/packages/core/src/Widget.ts", "packages/core/src/Widget.ts", ruleExact},
		{"core/src/Widget.ts", "packages/core/src/Widget.ts", ruleSuffix},
		{"Widget.ts", "packages/core/src/Widget.ts", ruleBasename},
		{"packages/core/Widget.ts", "", ruleExact},
		{"re/src/Widget.ts", "", ruleSuffix}, // suffixes end on a path element
	} {
		got, rule, _ := resolve(tr, tc.cited)
		if got != tc.resolved || rule != tc.rule {
			t.Errorf("resolve(%q) = %q, %s; want %q, %s", tc.cited, got, rule, tc.resolved, tc.rule)
		}
	}
	if got := uniqueSuffix(tr.files(), "packages/a/index.ts"); got != "a/index.ts" {
		t.Errorf("uniqueSuffix = %q", got)
	}
}

func TestOccurrencesLooseAndStrict(t *testing.T) {
	lines := []string{"interface BdxReceiveAccept {", "class ReceiveAcceptSchema {}", "  #tie = 1;", "  tie2"}
	if got := occurrences(lines, "ReceiveAccept", true); !slices.Equal(got, []int{1}) {
		t.Errorf("loose = %v, want the prefixed type", got)
	}
	if got := occurrences(lines, "ReceiveAccept", false); len(got) != 0 {
		t.Errorf("strict = %v, want none", got)
	}
	if got := occurrences(lines, "#tie", false); !slices.Equal(got, []int{3}) {
		t.Errorf("#tie = %v", got)
	}
	// Go's exported name is matter.js's lower-camel one: lowerCamel finds
	// "addNoc" and icacValue for AddNoc and IcacValue
	// (controller/commissioner/wire.go's citation of the addNoc invoke);
	// occurrences, which decides whether a citation is drift-checked, does not.
	invoke := []string{`command: "addNoc",`, "icacValue: this.ca.icacCert,", "readdNocx"}
	if got := lowerCamel(invoke, "AddNoc"); !slices.Equal(got, []int{1}) {
		t.Errorf("lowerCamel AddNoc = %v, want the invoke", got)
	}
	if got := lowerCamel(invoke, "IcacValue"); !slices.Equal(got, []int{2}) {
		t.Errorf("lowerCamel IcacValue = %v", got)
	}
	if got := occurrences(invoke, "AddNoc", true); len(got) != 0 {
		t.Errorf("loose AddNoc = %v, want none", got)
	}
}

func TestRunWithoutTheClone(t *testing.T) {
	code, err := run(filepath.Join("..", ".."), filepath.Join(t.TempDir(), "none"), filepath.Join(t.TempDir(), "none"), "", t.TempDir(), "")
	if code != 2 || err == nil {
		t.Errorf("run without a clone = %d, %v; want exit 2", code, err)
	}
	if code, _ := run(t.TempDir(), t.TempDir(), t.TempDir(), "", t.TempDir(), ""); code != 2 {
		t.Errorf("run without parity/schema.json = %d, want 2", code)
	}
}

// gitInit makes a one-commit repository in a temporary directory holding
// files and returns it with the commit id.
func gitInit(t *testing.T, files map[string]string) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &gitRepo{dir: dir}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "fixture"},
	} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	out, err := r.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return dir, strings.TrimSpace(string(out))
}

// TestCitecheckSecondTree pins the routing to the second clone: a sentence
// naming matterjs-server is checked against the second clone at its own
// `at <sha>` (a file absent from matter.js resolves), never at the
// matter.js pin; one naming no commit of it is a hard error; and without
// the clone the run is exit 2, as without matter.js.
func TestCitecheckSecondTree(t *testing.T) {
	// The fixture's citations are spelt in pieces: written whole, this
	// file's literals would be citations of the module itself.
	const ts = ".t" + "s"
	body := strings.Repeat("// line\n", 20)
	matter, pin := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: body})
	server, sha := gitInit(t, map[string]string{"packages/ws-controller/src/Foo" + ts: body})

	module := func(src string) string {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "parity"), 0o750); err != nil {
			t.Fatal(err)
		}
		schema := fmt.Sprintf(`{"matter": {"sourceCommit": %q}}`, pin)
		if err := os.WriteFile(filepath.Join(root, "parity", "schema.json"), []byte(schema), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		return root
	}
	good := fmt.Sprintf("package a\n\n// Mirrors matter.js Bar"+ts+":3.\n\n// After matterjs-server at %s, packages/ws-controller/src/Foo"+ts+":5.\n", sha[:8])
	root := module(good)
	out := t.TempDir()
	if code, err := run(root, matter, server, "", out, ""); code != 0 {
		t.Fatalf("run = %d, %v; want 0", code, err)
	}
	sum, err := os.ReadFile(filepath.Join(out, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Citations | 2 |", "| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 1 |", "| **Hard errors** | 0 |"} {
		if !strings.Contains(string(sum), want) {
			t.Errorf("summary.md lacks %q:\n%s", want, sum)
		}
	}

	if code, err := run(root, matter, filepath.Join(t.TempDir(), "none"), "", t.TempDir(), ""); code != 2 || err == nil {
		t.Errorf("run without the matterjs-server clone = %d, %v; want exit 2", code, err)
	}

	noSha := module("package a\n\n// After matterjs-server, packages/ws-controller/src/Foo" + ts + ":5.\n")
	out = t.TempDir()
	if code, _ := run(noSha, matter, server, "", out, ""); code != 1 {
		t.Errorf("run with a matterjs-server citation naming no commit = %d, want 1", code)
	}
	if sum, _ := os.ReadFile(filepath.Join(out, "summary.md")); !strings.Contains(string(sum), errNoServerCommit) {
		t.Errorf("summary.md does not name %q:\n%s", errNoServerCommit, sum)
	}

	wrongTree := module(fmt.Sprintf("package a\n\n// After matterjs-server at %s, packages/a/src/Bar"+ts+":3.\n", sha[:8]))
	if code, _ := run(wrongTree, matter, server, "", t.TempDir(), ""); code != 1 {
		t.Errorf("a matter.js path cited as matterjs-server's = %d, want 1 (not found in the second tree)", code)
	}
}

// TestCitecheckOffPinCounts runs the tool over a module whose citations
// name a matter.js commit other than the pin in each form that counts:
// the line citation at the older commit is the one off-pin row of
// summary.md, under its commit; one naming the pin counts at the pin; the
// bare parts after a file named without a line are checked at that commit
// and counted beside it — one beyond the end of the file is no hard error
// of the run; and a chip citation at a commit other than the Makefile's
// harness commit is counted under its commit.
func TestCitecheckOffPinCounts(t *testing.T) {
	// Spelt in pieces, as in TestCitecheckSecondTree.
	const ts = ".t" + "s"
	matter, old := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: strings.Repeat("// line\n", 20)})
	r := &gitRepo{dir: matter}
	if err := os.WriteFile(filepath.Join(matter, "packages/a/src/Bar"+ts), []byte(strings.Repeat("// line\n", 21)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "pin"},
	} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	out, err := r.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	pin := strings.TrimSpace(string(out))
	const harness = "6170af8461b10b1766044122ac83332c6d00ab20"

	module := func(makefile bool) string {
		root := t.TempDir()
		files := map[string]string{
			"parity/schema.json": fmt.Sprintf(`{"matter": {"sourceCommit": %q}}`, pin),
			"a.go": "package a\n\n" +
				"// At the pin: Bar" + ts + ":3.\n\n" +
				"// Named: Bar" + ts + ":5 at " + pin[:8] + ".\n\n" +
				"// Older: Bar" + ts + ":4 at " + old[:8] + ".\n\n" +
				"// Parts: Bar" + ts + " at " + old[:8] + ": :6, :7 and :99.\n\n" +
				"// chip at 645b267a: Foo.cpp:12. chip at 6170af84: Foo.cpp:13.\n",
		}
		if makefile {
			files["Makefile"] = "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n"
		}
		for name, body := range files {
			p := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	dir := t.TempDir()
	if code, err := run(module(true), matter, filepath.Join(t.TempDir(), "none"), "", dir, ""); code != 0 {
		t.Fatalf("run = %d, %v; want 0: a bare part beyond the file is no hard error", code, err)
	}
	sum, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| Citations | 3 |",
		"| Checked at their own `at <sha>`, the pin | 1 |",
		"| " + offPinRow + " | 1 |",
		"| `" + old[:8] + "` | 1 | 3 |",
		"| A .ts file named without a line part | 1 |",
		"| … whose sentence names another matter.js commit | 1 |",
		"| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 3 |",
		"| … checked at another matter.js commit | 3 |",
		"| … with a hard error at the commit it was checked at | 1 |",
		"| A chip citation (a chip source named in a Go file whose sentence beside one names chip or connectedhomeip; a file of this repository excepted) | 2 |",
		"| … at a commit other than the harness commit `6170af84` (Makefile CHIP_TEST_IMAGE_COMMIT) | 1 |",
		"| `645b267a` | 1 |",
		"| **Hard errors** | 0 |",
	} {
		if !strings.Contains(string(sum), want) {
			t.Errorf("summary.md lacks %q:\n%s", want, sum)
		}
	}
	if m := offPinRowRE.FindSubmatch(sum); len(m) < 2 || string(m[1]) != "1" {
		t.Errorf("offPinRowRE does not read the off-pin row of a written summary.md: %q", m)
	}

	dir = t.TempDir()
	if code, err := run(module(false), matter, filepath.Join(t.TempDir(), "none"), "", dir, ""); code != 0 {
		t.Fatalf("run without a Makefile = %d, %v", code, err)
	}
	if sum, _ := os.ReadFile(filepath.Join(dir, "summary.md")); !strings.Contains(string(sum), "not measured: the Makefile names no CHIP_TEST_IMAGE_COMMIT") {
		t.Errorf("summary.md without a harness commit:\n%s", sum)
	}
}

// citecheckRegisterRatchet is the number of citations in the parity
// registers (notes/parity/*.md) that do not resolve: the cited file is not
// in the tree at the commit the sentence is checked at, or lacks the cited
// lines (registers.json, written by `make cite-report`). Exact in both
// directions, as citecheckDriftRatchet is: a new one fails, and a
// corrected one fails until the constant is lowered in the same commit.
// The goal is 0.
const citecheckRegisterRatchet = 15

func TestCitecheckRegistersOnRatchet(t *testing.T) {
	data, err := os.ReadFile("registers.json")
	if err != nil {
		t.Fatalf("read the committed registers.json: %v (regenerate with make cite-report)", err)
	}
	var entries []registerEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("registers.json does not parse: %v", err)
	}
	if got := len(entries); got != citecheckRegisterRatchet {
		t.Errorf("registers.json lists %d citations of the parity registers that do not resolve, the ratchet is %d: a new one is corrected in the register, a drop lowers citecheckRegisterRatchet in the same commit", got, citecheckRegisterRatchet)
	}
	sorted := sort.SliceIsSorted(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Citation < b.Citation
	})
	if !sorted {
		t.Error("registers.json is not sorted by file, line and citation")
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.File, registerDir+"/") || e.Line < 1 || e.Citation == "" || e.Error == "" {
			t.Errorf("incomplete register entry %+v", e)
		}
	}
}

// TestCitecheckRegisters runs the tool over a module with one register:
// a citation that resolves leaves no row, one beyond the file's end and
// one of a file the tree lacks are rows of registers.json — in a
// paragraph that wraps, a table row, a list item and a fenced block —
// and none of them is a hard error of the run or a citation of summary.md.
func TestCitecheckRegisters(t *testing.T) {
	// Spelt in pieces, as in TestCitecheckSecondTree.
	const ts = ".t" + "s"
	matter, pin := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: strings.Repeat("// line\n", 20)})
	root := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("parity/schema.json", fmt.Sprintf(`{"matter": {"sourceCommit": %q}}`, pin))
	write("a.go", "package a\n")
	write(registerDir+"/reg.md", strings.Join([]string{
		"# Register",
		"",
		"A paragraph that cites Bar" + ts + ":3 and wraps packages/a/",
		"src/Bar" + ts + ":4 over two lines.",
		"",
		"| ID | where |",
		"| --- | --- |",
		"| X | `Bar" + ts + ":99` |",
		"",
		"- an item citing Gone" + ts + ":1",
		"  and continuing",
		"",
		"```",
		"Bar" + ts + ":21",
		"```",
		"",
	}, "\n"))
	write("notes/other/unread.md", "Gone"+ts+":7 is outside the registers.\n")

	out := t.TempDir()
	if code, err := run(root, matter, filepath.Join(t.TempDir(), "none"), "", out, ""); code != 0 {
		t.Fatalf("run = %d, %v; want 0: a register's failure is not a hard error of the run", code, err)
	}
	data, err := os.ReadFile(filepath.Join(out, "registers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got []registerEntry
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []registerEntry{
		{File: registerDir + "/reg.md", Line: 8, Citation: "Bar" + ts + ":99", Error: errLine},
		{File: registerDir + "/reg.md", Line: 10, Citation: "Gone" + ts + ":1", Error: errNotFound},
		{File: registerDir + "/reg.md", Line: 14, Citation: "Bar" + ts + ":21", Error: errLine},
	}
	if !slices.Equal(got, want) {
		t.Errorf("registers.json = %+v\nwant %+v", got, want)
	}
	sum, err := os.ReadFile(filepath.Join(out, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sum), "| Citations | 0 |") {
		t.Errorf("the register's citations are counted in summary.md:\n%s", sum)
	}
}

// unreadableTree lists a.ts but cannot read it: a lazy blob fetch failed.
type unreadableTree struct{}

func (unreadableTree) files() []string { return []string{"packages/x/src/a.ts"} }

func (unreadableTree) content(p string) ([]string, error) {
	return nil, fmt.Errorf("%w: %s: fetch failed", errEnv, p)
}

// TestUnreadableBlobIsNoVerdict: a listed file that cannot be read gives no
// hard error ("file not found") but the run's exit 2.
func TestUnreadableBlobIsNoVerdict(t *testing.T) {
	// The text is split so that citecheck does not collect it as a citation.
	r := check(unreadableTree{}, citation{File: "x.go", Line: 1, Text: "a" + ".ts" + ":3", Path: "a.ts", Lo: 3, Hi: 3})
	if r.hard != "" || !errors.Is(r.env, errEnv) {
		t.Errorf("hard %q, env %v; want no hard error and an environment error", r.hard, r.env)
	}
}

// TestCatFileOutOfStepStaysDead: after a read that left the batch pipe out
// of step, every later read fails with that error instead of taking the
// next object's bytes as its own; "missing" keeps the pipe in step.
func TestCatFileOutOfStepStaysDead(t *testing.T) {
	c := &catFile{in: nopWriteCloser{}, out: bufio.NewReader(strings.NewReader(
		"a missing\nb blob 10\nsho"))} // the stream ends inside b: a failed fetch
	if _, err := c.show("a"); !errors.Is(err, errMissing) || c.dead != nil {
		t.Fatalf("missing: %v, dead %v", err, c.dead)
	}
	if _, err := c.show("b"); err == nil || c.dead == nil {
		t.Fatalf("short read: %v, dead %v", err, c.dead)
	}
	if data, err := c.show("c"); err == nil {
		t.Errorf("read after the pipe went out of step: %q", data)
	}
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

// TestChipBoundPerFile: a Go file that cites connectedhomeip in one
// sentence binds every chip file its prose names, also in a sentence
// without "chip"; a file of this repository, a file on a line of code
// outside a literal and a file of a Go file without any chip sentence are
// not bound. The names are spelt in pieces, so the guard does not read
// them as this file's own.
func TestChipBoundPerFile(t *testing.T) {
	const cpp, py, jsn = ".c" + "pp", ".p" + "y", ".js" + "on"
	root := t.TempDir()
	files := map[string]string{
		"a/a.go": "package a\n\n" +
			"// As connectedhomeip's Bound" + cpp + ":10 at 043d5633.\n\n" +
			"// The refusal follows Unkeyed" + cpp + ":20-24 at 043d5633.\n\n" +
			"// The vectors are testdata/vectors" + jsn + ", ours.\n\n" +
			"// The golden is chip-cases" + jsn + ".\n\n" +
			"var x = m.Load(\"Lit" + py + "\") + Code" + py + "\n",
		"a/testdata/vectors" + jsn: "{}",
		"b/b.go":                   "package b\n\n// The refusal follows Other" + cpp + ":5.\n",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, ments, err := collect(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range ments {
		if m.Kind == mentionChip {
			got = append(got, fmt.Sprintf("%s:%d %s %v byFile=%v", m.File, m.Line, m.Text, m.Shas, m.ByFile))
		}
	}
	sort.Strings(got)
	want := []string{
		"a/a.go:11 Lit" + py + " [] byFile=true",
		"a/a.go:3 Bound" + cpp + ":10 [043d5633] byFile=false",
		"a/a.go:5 Unkeyed" + cpp + ":20-24 [043d5633] byFile=true",
		"a/a.go:9 chip-cases" + jsn + " [] byFile=true",
	}
	if !slices.Equal(got, want) {
		t.Errorf("chip citations:\n got %q\nwant %q", got, want)
	}
}

// TestCitecheckChipTree: chip citations are resolved and checked in a
// connectedhomeip clone at the Makefile's harness commit — a line beyond
// the file and a name away from the cited lines are counted (chip.json),
// a file bound by the Go file that the tree lacks is dropped unless a chip
// sentence names it, a citation at another chip commit is not checked —
// and a clone without the harness commit is exit 2. Spelt in pieces, as
// in TestCitecheckSecondTree.
func TestCitecheckChipTree(t *testing.T) {
	const cpp = ".c" + "pp"
	body := strings.Repeat("// line\n", 34) + "void HandleFoo() {}\n" + strings.Repeat("// line\n", 5)
	chip, harness := gitInit(t, map[string]string{"src/app/Foo" + cpp: body})
	root := t.TempDir()
	files := map[string]string{
		"Makefile": "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n",
		"a.go": "package a\n\n" +
			"// chip's Foo" + cpp + ":35 (`HandleFoo`) at " + harness[:8] + ".\n\n" +
			"// chip's Foo" + cpp + ":2 (`HandleFoo`).\n\n" +
			"// chip's Foo" + cpp + ":99.\n\n" +
			"// chip: Short" + cpp + " is our name for it.\n\n" +
			"// As Short" + cpp + ":1 says.\n\n" +
			"// The vectors follow Gone" + cpp + ":3.\n\n" +
			"// chip at 6170af84: Foo" + cpp + ":5.\n\n" +
			"// The old server is Gone" + cpp + ":7 at 6170af84.\n",
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, ments, err := collect(root)
	if err != nil {
		t.Fatal(err)
	}
	none := func(string) string { return "" }
	kept, sum, err := checkChip(chip, readHarness(root), ments, none)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range kept {
		if m.Kind == mentionChip {
			texts = append(texts, m.Text)
		}
	}
	if slices.Contains(texts, "Gone"+cpp+":3") || !slices.Contains(texts, "Short"+cpp+":1") || !slices.Contains(texts, "Gone"+cpp+":7") {
		t.Errorf("kept chip citations %q: want Gone:3 dropped, Short:1 and Gone:7 (a chip commit of the file) kept", texts)
	}
	if sum.dropped != 1 || sum.offHarness != 2 || sum.checked != 5 || sum.driftChecked != 2 || sum.noLine != 0 {
		t.Errorf("summary %+v: want 1 dropped, 2 off the harness, 5 checked, 2 drift-checked", sum)
	}
	hard := make([]string, 0, len(sum.hard))
	for _, h := range sum.hard {
		hard = append(hard, h.Citation+" "+h.Kind)
	}
	wantHard := []string{"Foo" + cpp + ":99 " + errLine, "Short" + cpp + " " + errNotFound, "Short" + cpp + ":1 " + errNotFound}
	sort.Strings(hard)
	sort.Strings(wantHard)
	if !slices.Equal(hard, wantHard) {
		t.Errorf("chip hard errors %q, want %q", hard, wantHard)
	}
	if len(sum.drift) != 1 || sum.drift[0].Citation != "Foo"+cpp+":2" || sum.drift[0].Tree != chipTreeName || sum.drift[0].Nearest != 35 {
		t.Errorf("chip drift %+v: want Foo:2 drifted, nearest 35", sum.drift)
	}
	other, _ := gitInit(t, map[string]string{"x": "y"})
	if _, _, err := checkChip(other, harness, ments, none); !errors.Is(err, errEnv) {
		t.Errorf("a clone without the harness commit: %v, want errEnv", err)
	}
	if _, s, err := checkChip("", harness, ments, none); err != nil || s.why == "" {
		t.Errorf("no clone: %v, %+v; want the check skipped with its reason", err, s)
	}
}

// The chip ratchets: chip.json's hard errors and drift at the harness
// commit. Not hard errors of the run; a rise needs its justification in
// the commit, a drop lowers the ratchet in the same commit.
const (
	citecheckChipHardRatchet  = 18
	citecheckChipDriftRatchet = 107
)

func TestCitecheckChipOnRatchet(t *testing.T) {
	data, err := os.ReadFile("chip.json")
	if err != nil {
		t.Fatalf("read the committed chip.json: %v (regenerate with make cite-report)", err)
	}
	var a chipArtefact
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatalf("chip.json does not parse: %v", err)
	}
	if len(a.Hard) != citecheckChipHardRatchet {
		t.Errorf("chip.json lists %d chip hard errors, the ratchet is %d", len(a.Hard), citecheckChipHardRatchet)
	}
	if len(a.Drift) != citecheckChipDriftRatchet {
		t.Errorf("chip.json lists %d drifted chip citations, the ratchet is %d", len(a.Drift), citecheckChipDriftRatchet)
	}
	sum, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatal(err)
	}
	for row, n := range map[string]int{chipHardRow: len(a.Hard), chipDriftRow: len(a.Drift)} {
		if !strings.Contains(string(sum), fmt.Sprintf("| %s | %d |", row, n)) {
			t.Errorf("summary.md's %s row does not say %d, chip.json's count", row, n)
		}
	}
}

// citecheckBareRatchet is the number of bare line parts (":12-14") that cite
// nothing a reader can open: no file stands before them in their paragraph,
// or the file or the lines do not exist (bare.json, counted per Go file).
// Exact in both directions, as citecheckDriftRatchet: a new one names its
// file.
//
// 5080 at the first measurement: 4955 without a file, 30 with an unknown or
// ambiguous one, 95 beyond its end.
// 5090 after -moves: parts read at the harness commit for the first time.
// 0 after the last were given their file.
const citecheckBareRatchet = 0

func TestCitecheckBareOnRatchet(t *testing.T) {
	data, err := os.ReadFile("bare.json")
	if err != nil {
		t.Fatalf("read the committed bare.json: %v (regenerate with make cite-report)", err)
	}
	var s bareSummary
	if err := json.Unmarshal(data, &s.files); err != nil {
		t.Fatalf("bare.json does not parse: %v", err)
	}
	if got := s.findings(); got != citecheckBareRatchet {
		t.Errorf("bare.json counts %d bare line parts that cite nothing a reader can open, the ratchet is %d: a new one names its file, a drop lowers citecheckBareRatchet in the same commit", got, citecheckBareRatchet)
	}
	sum, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatal(err)
	}
	if row := fmt.Sprintf("| %s | %d |", bareRow, citecheckBareRatchet); !strings.Contains(string(sum), row) {
		t.Errorf("summary.md lacks %q", row)
	}
}
