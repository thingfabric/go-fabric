// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
)

// UncheckedFile lists the tracked files a check leaves out, by pattern,
// each with its reason. A tracked file that is neither checked nor matched
// by a row fails the check, whatever its type.
const UncheckedFile = "script/headercheck/unchecked.tsv"

// Check is one of the two checks a row of [UncheckedFile] can leave a file
// out of.
type Check string

// The checks.
const (
	// HeaderCheck is the copyright line, held by
	// TestLicenseHeaderOnEveryGoFile.
	HeaderCheck Check = "header"
	// OverlapCheck is the measured comment text, held by make header-check.
	OverlapCheck Check = "overlap"
)

type uncheckedRow struct {
	pattern string
	check   Check
	class   Class
	used    atomic.Bool
}

// matches reports whether name is the pattern itself, stands below it when
// it ends in "/", or, for a pattern with a "*", matches it with its base
// name, at any depth below its directory. A name without a "/" is the file
// at the root. A .go file is matched by none: it is always checked.
func (r *uncheckedRow) matches(name string) bool {
	if strings.HasSuffix(name, ".go") {
		return false
	}
	if strings.HasSuffix(r.pattern, "/") {
		return strings.HasPrefix(name, r.pattern)
	}
	dir, base := path.Split(r.pattern)
	if !strings.Contains(base, "*") {
		return name == r.pattern
	}
	ok, err := path.Match(base, path.Base(name))
	return ok && err == nil && strings.HasPrefix(name, dir)
}

// Unchecked is the read [UncheckedFile] for one check.
type Unchecked struct{ rows []*uncheckedRow }

// ParseUnchecked reads the rows of check: pattern, checks (separated by
// commas), the class of the files and reason, separated by tabs.
func ParseUnchecked(text string, check Check) (*Unchecked, error) {
	u := &Unchecked{}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 4 || cols[0] == "" || strings.TrimSpace(cols[3]) == "" {
			return nil, fmt.Errorf("%s:%d: want pattern, checks, class and reason, separated by tabs", UncheckedFile, i+1)
		}
		if ok, err := path.Match(path.Base(cols[0]), "x.go"); err != nil || ok || strings.HasSuffix(cols[0], ".go") {
			return nil, fmt.Errorf("%s:%d: %q is no pattern, or matches .go files, which are always checked", UncheckedFile, i+1, cols[0])
		}
		class := Class(cols[2])
		if !slices.Contains([]Class{ClassOwn, ClassWritten, ClassData, ClassThirdParty}, class) {
			return nil, fmt.Errorf("%s:%d: %q is no class of a file without a head", UncheckedFile, i+1, cols[2])
		}
		for _, c := range strings.Split(cols[1], ",") {
			switch Check(c) {
			case check:
				u.rows = append(u.rows, &uncheckedRow{pattern: cols[0], check: check, class: class})
			case HeaderCheck, OverlapCheck:
			default:
				return nil, fmt.Errorf("%s:%d: %q is no check", UncheckedFile, i+1, c)
			}
		}
	}
	return u, nil
}

// ReadUnchecked reads the rows of check of the module at root.
func ReadUnchecked(root string, check Check) (*Unchecked, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(UncheckedFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseUnchecked(string(raw), check)
}

// Excludes reports whether a row leaves name out, and marks it used.
func (u *Unchecked) Excludes(name string) bool {
	found := false
	for _, r := range u.rows {
		if r.matches(name) {
			found = true
			r.used.Store(true)
		}
	}
	return found
}

// Class is the class the row with the longest pattern for name gives it, ""
// for none.
func (u *Unchecked) Class(name string) Class {
	var best *uncheckedRow
	for _, r := range u.rows {
		if r.matches(name) && (best == nil || len(r.pattern) > len(best.pattern)) {
			best = r
		}
	}
	if best == nil {
		return ""
	}
	return best.class
}

// Unused are the patterns that left no file out.
func (u *Unchecked) Unused() []string {
	var out []string
	for _, r := range u.rows {
		if !r.used.Load() {
			out = append(out, r.pattern)
		}
	}
	return out
}

// Coverage records what became of each tracked file.
type Coverage struct {
	tracked  []string
	outcomes map[string]string
	twice    []string
}

// NewCoverage is the coverage of the tracked files, all without an outcome.
func NewCoverage(tracked []string) *Coverage {
	return &Coverage{tracked: tracked, outcomes: map[string]string{}}
}

// Set records the outcome of the file called name.
func (c *Coverage) Set(name, outcome string) {
	if _, ok := c.outcomes[name]; ok {
		c.twice = append(c.twice, name)
	}
	c.outcomes[name] = outcome
}

// Problem names the tracked files without an outcome, and those that got
// one twice or are not tracked; "" for none.
func (c *Coverage) Problem() string {
	var without []string
	for _, name := range c.tracked {
		if _, ok := c.outcomes[name]; !ok {
			without = append(without, name)
		}
	}
	if len(without) == 0 && len(c.twice) == 0 && len(c.outcomes) == len(c.tracked) && len(c.tracked) > 0 {
		return ""
	}
	return fmt.Sprintf("%d files are tracked, %d have an outcome; without: %q, twice: %q", len(c.tracked), len(c.outcomes), without, c.twice)
}

// String lists the counts.
func (c *Coverage) String() string {
	counts := map[string]int{}
	for _, o := range c.outcomes {
		counts[o]++
	}
	parts := make([]string, 0, len(counts))
	for _, o := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%d %s", counts[o], o))
	}
	return fmt.Sprintf("%d tracked files: %s", len(c.tracked), strings.Join(parts, ", "))
}

// Tracked are the files git tracks below root, whatever their type.
func Tracked(root string) ([]string, error) {
	names, err := listFiles(root)
	if err == nil && len(names) == 0 {
		return nil, fmt.Errorf("git tracks no file below %s", root)
	}
	return names, err
}

// untrackedGo are the .go files below root git neither tracks nor ignores.
func untrackedGo(root string) ([]string, error) {
	return listFiles(root, "--others", "--exclude-standard", "--", "*.go")
}

func listFiles(root string, args ...string) ([]string, error) {
	out, err := exec.Command("git", append([]string{"-C", root, "ls-files", "-z"}, args...)...).Output() //nolint:gosec,noctx // G204: fixed arguments on the caller's checkout
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), nil
}

// readable reports whether name is a regular file of the working tree: a
// symbolic link or a submodule is none.
func readable(root, name string) bool {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
	return err == nil && info.Mode().IsRegular()
}

// ReadTracked reads the files among names that [IsReadable] knows.
func ReadTracked(root string, names []string) (*Tree, error) {
	var files []string
	for _, name := range names {
		if IsReadable(name) && readable(root, name) {
			files = append(files, name)
		}
	}
	return Read(root, files)
}

// Has reports whether the tree read name.
func (t *Tree) Has(name string) bool { return t.files[name] != nil }

// CheckHeaders judges the header of every tracked file of the module at
// root. A file is checked when it is a .go file or has a copyright line; a
// page has its header examples checked; every other one needs a row in
// [UncheckedFile].
func CheckHeaders(root string) (*Coverage, []string, error) {
	names, err := Tracked(root)
	if err != nil {
		return nil, nil, err
	}
	unchecked, err := ReadUnchecked(root, HeaderCheck)
	if err != nil {
		return nil, nil, err
	}
	tree, err := ReadTracked(root, names)
	if err != nil {
		return nil, nil, err
	}
	cov := NewCoverage(names)
	var wrong []string
	outcomes, problems := make([]string, len(names)), make([]string, len(names))
	Each(len(names), func(i int) { outcomes[i], problems[i] = tree.checkHeader(names[i], unchecked) })
	for i, name := range names {
		if problems[i] != "" {
			wrong = append(wrong, name+": "+problems[i])
		}
		cov.Set(name, outcomes[i])
	}
	judging := make([][]string, len(names))
	Each(len(names), func(i int) {
		if tree.Has(names[i]) {
			judging[i] = tree.Judging(names[i])
		}
	})
	for i, name := range names {
		for _, j := range judging[i] {
			wrong = append(wrong, name+": "+j)
		}
	}
	wrong = append(wrong, tree.decided.unused()...)
	wrong = append(wrong, tree.registered.unfound()...)
	untracked, err := untrackedGo(root)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range untracked {
		wrong = append(wrong, name+": an untracked .go file, which no check reads: add or remove it")
	}
	if page, err := os.ReadFile(filepath.Join(root, NoticesPage)); err != nil { //nolint:gosec // G304: a file of the checkout
		return nil, nil, err
	} else if _, stale, err := tree.SetTable(string(page)); err != nil {
		wrong = append(wrong, err.Error())
	} else if stale {
		wrong = append(wrong, NoticesPage+": its table of the files with portions of connectedhomeip is not what chip.tsv, compared.tsv and notices.tsv say: run `make headers`")
	}
	for _, p := range unchecked.Unused() {
		wrong = append(wrong, fmt.Sprintf("%s: the header row %s leaves out no file", UncheckedFile, p))
	}
	for _, r := range tree.Unkept() {
		wrong = append(wrong, fmt.Sprintf("%s: the row of %s keeps nothing: another rule names %s there, or the file is gone", KeptFile, r.Path, r.Source))
	}
	for _, r := range tree.Redundant() {
		wrong = append(wrong, fmt.Sprintf("%s: the row of %s is redundant: the file says so itself, or is gone", CarriedFile, r.Path))
	}
	for _, name := range tree.chip.paths() {
		if !tree.Has(name) || !tree.Verdict(name).Sources()[CHIP] {
			wrong = append(wrong, fmt.Sprintf("%s: %s has no portions of connectedhomeip, or is gone", CHIPFile, name))
		}
	}
	if p := cov.Problem(); p != "" {
		wrong = append(wrong, p)
	}
	return cov, wrong, nil
}

func (t *Tree) checkHeader(name string, unchecked *Unchecked) (outcome, problem string) {
	if isPage(name) && t.Has(name) {
		for _, b := range t.files[name].blocks {
			if p := t.refusedPort(b); p != "" {
				return "wrong", p
			}
		}
	}
	switch {
	case IsDoc(name) && readable(t.root, name):
		raw, err := os.ReadFile(filepath.Join(t.root, filepath.FromSlash(name))) //nolint:gosec // G304: a file of the checkout
		if err != nil {
			return "wrong", err.Error()
		}
		if SetExamples(strings.Split(string(raw), "\n")) {
			return "wrong", "a header example is not " + Copyright
		}
		return "pages, examples right", ""
	case t.Has(name) && !isPage(name) && (strings.HasSuffix(name, ".go") || t.files[name].header != ""):
		if p := t.Problem(name); p != "" {
			return "wrong", p
		}
		if v := t.Verdict(name); v.Generated {
			return "generated, right", ""
		} else if v.Sources().Any() {
			return "with portions, right", ""
		}
		return "without portions, right", ""
	case unchecked.Excludes(name):
		return "left out by a row", ""
	case t.Has(name) && !isPage(name):
		return "wrong", t.Problem(name)
	}
	return "wrong", "a file no check knows: give it a header, or a row in " + UncheckedFile + " with the reason"
}
