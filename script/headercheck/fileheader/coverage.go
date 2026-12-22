// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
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
	used    bool
}

// matches reports whether name is the pattern itself, stands below it when
// it ends in "/", or matches it with its base name. A pattern of the last
// kind with a directory ("notes/*.md") holds at any depth below it.
func (r *uncheckedRow) matches(name string) bool {
	if strings.HasSuffix(r.pattern, "/") {
		return strings.HasPrefix(name, r.pattern)
	}
	dir, base := path.Split(r.pattern)
	if dir != "" && !strings.Contains(base, "*") {
		return name == r.pattern
	}
	ok, err := path.Match(base, path.Base(name))
	return ok && err == nil && strings.HasPrefix(name, dir)
}

// Unchecked is the read [UncheckedFile] for one check.
type Unchecked struct{ rows []*uncheckedRow }

// ParseUnchecked reads the rows of check: pattern, checks (separated by
// commas) and reason, separated by tabs.
func ParseUnchecked(text string, check Check) (*Unchecked, error) {
	u := &Unchecked{}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 || cols[0] == "" || strings.TrimSpace(cols[2]) == "" {
			return nil, fmt.Errorf("%s:%d: want pattern, checks and reason, separated by tabs", UncheckedFile, i+1)
		}
		if _, err := path.Match(cols[0], ""); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", UncheckedFile, i+1, err)
		}
		for _, c := range strings.Split(cols[1], ",") {
			switch Check(c) {
			case check:
				u.rows = append(u.rows, &uncheckedRow{pattern: cols[0], check: check})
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
			r.used, found = true, true
		}
	}
	return found
}

// Unused are the patterns that left no file out.
func (u *Unchecked) Unused() []string {
	var out []string
	for _, r := range u.rows {
		if !r.used {
			out = append(out, r.pattern)
		}
	}
	return out
}

// Coverage counts the tracked files by what became of them.
type Coverage struct {
	Total    int
	outcomes []string
	counts   map[string]int
}

// Count records the outcome of one file.
func (c *Coverage) Count(outcome string) {
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[outcome]++
	if !slices.Contains(c.outcomes, outcome) {
		c.outcomes = append(c.outcomes, outcome)
	}
}

// Problem says that the outcomes do not add up to the total, "" when they
// do.
func (c *Coverage) Problem() string {
	n := 0
	for _, k := range c.counts {
		n += k
	}
	if n != c.Total || c.Total == 0 {
		return fmt.Sprintf("%d files have an outcome, %d are tracked", n, c.Total)
	}
	return ""
}

// String lists the counts.
func (c *Coverage) String() string {
	slices.Sort(c.outcomes)
	parts := make([]string, len(c.outcomes))
	for i, o := range c.outcomes {
		parts[i] = fmt.Sprintf("%d %s", c.counts[o], o)
	}
	return fmt.Sprintf("%d tracked files: %s", c.Total, strings.Join(parts, ", "))
}

// Tracked are the files git tracks below root, whatever their type.
func Tracked(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output() //nolint:gosec,noctx // G204: a fixed command on the caller's checkout
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	names := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(names) == 1 && names[0] == "" {
		return nil, fmt.Errorf("git tracks no file below %s", root)
	}
	return names, nil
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
	cov := &Coverage{Total: len(names)}
	var wrong []string
	for _, name := range names {
		outcome, problem := tree.checkHeader(name, unchecked)
		if problem != "" {
			wrong = append(wrong, name+": "+problem)
		}
		cov.Count(outcome)
	}
	for _, p := range unchecked.Unused() {
		wrong = append(wrong, fmt.Sprintf("%s: the header row %s leaves out no file", UncheckedFile, p))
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
