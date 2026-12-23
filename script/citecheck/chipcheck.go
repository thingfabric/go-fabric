// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// The connectedhomeip check (certification wave F1, coordinator decision
// of 2026-12-21): a chip citation is resolved in connectedhomeip's tree at
// the harness commit, the Makefile's CHIP_TEST_IMAGE_COMMIT, read from
// CHIP_ROOT — the checkout `make chipdm-check` and `make chipcases-check`
// read at that commit (Makefile CHIP_ROOT, ci.yml's chipdm job fetch).
// A citation with a line part is then checked as a matter.js citation is:
// the lines exist, and a name of its sentence the file contains stands
// near them (checkLines). Its hard errors and drift are counted and listed
// (chip.json) and held by their ratchets in the tests, but are not hard
// errors of the run. A citation naming another chip commit is not checked:
// the harness commit is the one tree the guard reads in CI.

// chipTreeName is the drift row's tree for a connectedhomeip citation.
const chipTreeName = "connectedhomeip"

// chipHard is one chip citation with a hard error at the harness commit.
type chipHard struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Citation   string `json:"citation"`
	Kind       string `json:"kind"`
	Candidates int    `json:"candidates,omitempty"`
}

// chipSummary is the connectedhomeip check's outcome.
type chipSummary struct {
	// why is set when the check was not performed, saying what is missing.
	why     string
	harness string
	// checked are the citations checked at the harness commit; offHarness
	// those naming another chip commit; dropped those the file bound
	// (mention.ByFile) that name no file of the tree at the harness commit,
	// nor one a chip sentence of the same Go file names, at no commit such
	// a sentence names.
	// ours are those a chip sentence names that are files of this
	// repository, and none of chip's tree.
	checked, offHarness, dropped, ours int
	byRule                             map[string]int
	noLine, driftChecked               int
	hard                               []chipHard
	hardByKind                         map[string]int
	drift                              []driftEntry
	edges                              []edgeEntry // the references of [edgeOf]
}

// chipIndex is connectedhomeip's tree at one commit, for resolution.
type chipIndex struct {
	tree   *gitTree
	exact  map[string]bool
	byBase map[string][]string
}

func newChipIndex(t *gitTree) *chipIndex {
	ix := &chipIndex{tree: t, exact: map[string]bool{}, byBase: map[string][]string{}}
	for _, p := range t.files() {
		ix.exact[p] = true
		ix.byBase[path.Base(p)] = append(ix.byBase[path.Base(p)], p)
	}
	return ix
}

// resolve finds a cited chip path: exactly as written (without a leading
// "./" or "connectedhomeip/"), else as a unique suffix on a path-element
// boundary, a bare name as a unique basename. It returns the candidates
// when there are none or several.
func (ix *chipIndex) resolve(cited string) (resolved, rule string, candidates []string) {
	p := strings.TrimPrefix(strings.TrimPrefix(cited, "./"), chipTreeName+"/")
	if ix.exact[p] {
		return p, ruleExact, nil
	}
	rule = ruleBasename
	if strings.Contains(p, "/") {
		rule = ruleSuffix
	}
	for _, f := range ix.byBase[path.Base(p)] {
		if f == p || strings.HasSuffix(f, "/"+p) {
			candidates = append(candidates, f)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], rule, nil
	}
	sort.Strings(candidates)
	return "", rule, candidates
}

// chipNames are the names the Go files give chip's files: a Go file that
// names a file in full once writes its base name afterwards, or a shorter
// name it defines ("Cluster — src/…/EnergyEvseCluster", with the extensions).
type chipNames struct {
	cited   map[string][]string            // by Go file, the paths it names
	defined map[string]map[string][]string // by Go file and by directory, a short name's files
}

func newChipNames(ments []mention) *chipNames {
	n := &chipNames{cited: map[string][]string{}, defined: map[string]map[string][]string{}}
	for i := range ments {
		m := &ments[i]
		if m.Kind != mentionChip {
			continue
		}
		if !slices.Contains(n.cited[m.File], m.Path) {
			n.cited[m.File] = append(n.cited[m.File], m.Path)
		}
		if m.Defines == "" {
			continue
		}
		for _, scope := range []string{m.File, path.Dir(m.File)} {
			if n.defined[scope] == nil {
				n.defined[scope] = map[string][]string{}
			}
			if !slices.Contains(n.defined[scope][m.Path], m.Defines) {
				n.defined[scope][m.Path] = append(n.defined[scope][m.Path], m.Defines)
			}
		}
	}
	return n
}

// resolve finds the file cited in the Go file goFile: as chipIndex.resolve
// does, and for a bare name that is no unique one the file the Go file, or
// failing that its package, defines the name for; the one path of that base
// name the Go file writes out; the one file it names whose own name ends
// with it at a word boundary (DelegateImpl beside EnergyEvseDelegateImpl). Two that differ decide nothing.
func (n *chipNames) resolve(ix *chipIndex, goFile, cited string) (resolved, rule string, candidates []string) {
	resolved, rule, candidates = ix.resolve(cited)
	if resolved != "" || strings.Contains(cited, "/") {
		return resolved, rule, candidates
	}
	one := func(paths []string) string {
		var files []string
		for _, p := range paths {
			if f, _, _ := ix.resolve(p); f != "" && !slices.Contains(files, f) {
				files = append(files, f)
			}
		}
		if len(files) == 1 {
			return files[0]
		}
		return ""
	}
	if f := one(n.defined[goFile][cited]); f != "" {
		return f, ruleDefined, nil
	}
	var same, longer []string
	for _, p := range n.cited[goFile] {
		switch base := path.Base(p); {
		case base == cited:
			same = append(same, p)
		case wordSuffix(base, cited):
			longer = append(longer, p)
		}
	}
	if f := one(same); f != "" {
		return f, ruleNamed, nil
	}
	if f := one(n.defined[path.Dir(goFile)][cited]); f != "" {
		return f, ruleDefined, nil
	}
	if f := one(longer); f != "" && len(candidates) == 0 {
		return f, ruleNamed, nil
	}
	return "", rule, candidates
}

// wordSuffix reports whether base ends with tail where a word of base
// begins.
func wordSuffix(base, tail string) bool {
	if tail == "" || len(base) <= len(tail) || !strings.HasSuffix(base, tail) {
		return false
	}
	before := base[len(base)-len(tail)-1]
	return before == '-' || before == '_' || tail[0] >= 'A' && tail[0] <= 'Z'
}

// Resolution rules of a chip name only its Go file explains.
const (
	ruleDefined = "defined" // the Go file or its package defines the name
	ruleNamed   = "named"   // the Go file names the file in full elsewhere
)

// checkChip resolves and checks the chip citations of ments at harness in
// the connectedhomeip clone chipDir, and returns ments without the file
// bound ones that name no chip file. chipDir "" skips the check (the
// offline tests); a clone that is missing or lacks the harness commit is
// errEnv (exit 2), as a missing matter.js clone is.
func checkChip(chipDir, harness string, ments []mention, matterCommit func(string) string) ([]mention, chipSummary, error) {
	sum := chipSummary{harness: harness, byRule: map[string]int{}, hardByKind: map[string]int{}}
	switch {
	case chipDir == "":
		sum.why = "no connectedhomeip clone given (-chip)"
		return ments, sum, nil
	case harness == "":
		sum.why = "the Makefile names no CHIP_TEST_IMAGE_COMMIT"
		return ments, sum, nil
	}
	repo, err := openRepo(chipDir, chipTreeName, "CHIP_ROOT")
	if err != nil {
		return nil, sum, err
	}
	defer repo.close()
	repo.whole = true
	t, err := repo.at(harness)
	if err != nil {
		return nil, sum, fmt.Errorf("%w: the harness commit %s in %s: %w", errEnv, harness, chipDir, err)
	}
	ix := newChipIndex(t)
	named, commits := chipNamed(ments, matterCommit)
	names := newChipNames(ments)
	out := ments[:0]
	for i := range ments {
		m := &ments[i]
		if m.Kind != mentionChip {
			out = append(out, *m)
			continue
		}
		resolved, rule, cands := names.resolve(ix, m.File, m.Path)
		if m.Repo && resolved == "" && len(cands) == 0 {
			sum.ours++
			continue
		}
		sha := chipCommit(m, matterCommit)
		if m.ByFile && resolved == "" && len(cands) == 0 && !named[m.File][path.Base(m.Path)] && (sha == "" || !commits[m.File][sha]) {
			sum.dropped++
			continue
		}
		out = append(out, *m)
		if sha != "" && !strings.HasPrefix(harness, sha) {
			sum.offHarness++
			continue
		}
		sum.checked++
		if resolved == "" {
			kind := errNotFound
			if len(cands) > 1 {
				kind = errAmbiguous
			}
			sum.hardByKind[kind]++
			sum.hard = append(sum.hard, chipHard{File: m.File, Line: m.Line, Citation: m.Text, Kind: kind, Candidates: len(cands)})
			continue
		}
		sum.byRule[rule]++
		if !m.HasLine {
			sum.noLine++
			continue
		}
		if err := sum.checkLines(t, m, resolved, rule); err != nil {
			return nil, sum, err
		}
	}
	sortHard(sum.hard)
	sortDrift(sum.drift)
	return out, sum, nil
}

// checkLines checks the lines and names of the chip citation m in the file
// resolved of t and counts the outcome; the error is a blob t could not
// read (errEnv).
func (sum *chipSummary) checkLines(t tree, m *mention, resolved, rule string) error {
	c := citation{File: m.File, Line: m.Line, Text: m.Text, Path: resolved, Lo: m.Lo, Hi: m.Hi, Idents: m.Idents, Sha: sum.harness, Chip: true}
	r := checkLines(t, result{cite: c, rule: rule}, resolved)
	switch {
	case r.env != nil:
		return r.env
	case r.hard != "":
		sum.hardByKind[r.hard]++
		sum.hard = append(sum.hard, chipHard{File: m.File, Line: m.Line, Citation: m.Text, Kind: r.hard})
		return nil
	}
	if r.checked {
		sum.driftChecked++
	}
	if r.drift != nil {
		sum.drift = append(sum.drift, *r.drift)
	}
	if r.edge != "" {
		sum.edges = append(sum.edges, edgeEntry{File: m.File, Line: m.Line, Citation: m.Text, Resolved: resolved, Starts: r.edge})
	}
	return nil
}

// chipNamed returns what the chip sentences of each Go file name: its chip
// files — a short name the file defines there stays bound
// — and its chip commits — a file bound by the Go file at such a commit is
// a chip file the harness tree may no longer hold, not another project's.
func chipNamed(ments []mention, matterCommit func(string) string) (named, commits map[string]map[string]bool) {
	named, commits = map[string]map[string]bool{}, map[string]map[string]bool{}
	for i := range ments {
		m := &ments[i]
		if m.Kind != mentionChip || m.ByFile {
			continue
		}
		if named[m.File] == nil {
			named[m.File], commits[m.File] = map[string]bool{}, map[string]bool{}
		}
		named[m.File][path.Base(m.Path)] = true
		if sha := chipCommit(m, matterCommit); sha != "" {
			commits[m.File][sha] = true
		}
	}
	return named, commits
}

// sortHard orders chip hard errors by file, line and citation.
func sortHard(h []chipHard) {
	sort.SliceStable(h, func(i, j int) bool {
		a, b := h[i], h[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Citation < b.Citation
	})
}

// chipCommit is a chip citation's commit: the nearest sha of its sentence
// that is no matter.js commit, "" when it names none (countMentions reads
// it alike).
func chipCommit(m *mention, matterCommit func(string) string) string {
	for _, sha := range m.Shas {
		if matterCommit(sha) == "" {
			return sha
		}
	}
	return ""
}

// sortDrift orders drift entries by file, line and citation, as drift.json.
func sortDrift(d []driftEntry) {
	sort.SliceStable(d, func(i, j int) bool {
		a, b := d[i], d[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Citation < b.Citation
	})
}

// chipArtefact is chip.json: the chip citations with a hard error and the
// drifted ones at the harness commit.
type chipArtefact struct {
	Harness string       `json:"harness,omitempty"`
	Hard    []chipHard   `json:"hard"`
	Drift   []driftEntry `json:"drift"`
}

func writeChip(dir string, s chipSummary) error {
	a := chipArtefact{Harness: s.harness, Hard: s.hard, Drift: s.drift}
	if a.Hard == nil {
		a.Hard = []chipHard{}
	}
	if a.Drift == nil {
		a.Drift = []driftEntry{}
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "chip.json"), append(data, '\n'), 0o644) //nolint:gosec // G306: a committed artefact
}

// writeChipSummary is summary.md's connectedhomeip section.
func writeChipSummary(b *strings.Builder, s chipSummary) {
	fmt.Fprintf(b, "\n## connectedhomeip citations at the harness commit\n\n")
	if s.why != "" {
		fmt.Fprintf(b, "Not measured: %s.\n", s.why)
		return
	}
	fmt.Fprintf(b, "Resolved in `CHIP_ROOT` at `%s` (Makefile CHIP_TEST_IMAGE_COMMIT); hard errors and drift are listed in chip.json and held by their ratchets, not hard errors of the run.\n\n", short(s.harness))
	fmt.Fprintf(b, "| Metric | Count |\n|---|---|\n")
	row := func(k string, v int) { fmt.Fprintf(b, "| %s | %d |\n", k, v) }
	row("Bound by the file, dropped: no file of the tree, nor named in a chip sentence of the Go file, at no chip commit of the Go file", s.dropped)
	row("Named in a chip sentence, dropped: a file of this repository, none of the tree", s.ours)
	row("Not checked: naming another chip commit", s.offHarness)
	row("Checked at the harness commit", s.checked)
	row("… resolved: exact path", s.byRule[ruleExact])
	row("… resolved: unique suffix", s.byRule[ruleSuffix])
	row("… resolved: unique basename", s.byRule[ruleBasename])
	row("… resolved: a name the Go file or its package defines", s.byRule[ruleDefined])
	row("… resolved: named in full elsewhere in the Go file", s.byRule[ruleNamed])
	row("… naming no line (resolution only)", s.noLine)
	row("… drift-checked (the sentence names a name the file contains)", s.driftChecked)
	for _, k := range []string{errNotFound, errAmbiguous, errLine} {
		row("… "+k, s.hardByKind[k])
	}
	row(chipHardRow, len(s.hard))
	row(chipDriftRow, len(s.drift))
}

// The summary rows the chip ratchets hold.
const (
	chipHardRow  = "**Chip hard errors**"
	chipDriftRow = "**Chip drift**"
)
