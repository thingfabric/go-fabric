// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// WorksFile lists every work the tree refers to: the projects of
// [ProjectsFile] and the documents, each with the revision the tree refers to,
// how its text and code are compared with the module's, and what the module
// does with it.
const WorksFile = "script/headercheck/works.tsv"

// How a work is compared.
const (
	// WorkMeasured: a script compares it, at the revision named.
	WorkMeasured = "measured"
	// WorkRead: the files that name it were read against it.
	WorkRead = "read"
	// WorkLinked: a dependency, whose code is not in the tree.
	WorkLinked = "linked"
	// WorkRun: a program the workflows or the harness run.
	WorkRun = "run"
	// WorkOpen: nothing was decided.
	WorkOpen = "open"
)

// Work is one row of [WorksFile].
type Work struct {
	Name     string
	Document *regexp.Regexp // nil for a project
	Revision string
	Compared string
	Use      string
}

// ParseWorks reads the list from its text.
func ParseWorks(text string) ([]Work, error) {
	var out []Work
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 6 || slices.Contains(cols, "") {
			return nil, fmt.Errorf("%s:%d: want work, kind, pattern, revision, how it is compared and its use, separated by tabs", WorksFile, i+1)
		}
		w := Work{Name: cols[0], Revision: cols[3], Compared: cols[4], Use: cols[5]}
		if !slices.Contains([]string{WorkMeasured, WorkRead, WorkLinked, WorkRun, WorkOpen}, w.Compared) {
			return nil, fmt.Errorf("%s:%d: %q is no way to compare a work", WorksFile, i+1, w.Compared)
		}
		switch cols[1] {
		case "project":
		case "document":
			re, err := regexp.Compile(cols[2])
			if err != nil {
				return nil, fmt.Errorf("%s:%d: %w", WorksFile, i+1, err)
			}
			w.Document = re
		default:
			return nil, fmt.Errorf("%s:%d: %q is neither project nor document", WorksFile, i+1, cols[1])
		}
		if slices.ContainsFunc(out, func(o Work) bool { return o.Name == w.Name }) {
			return nil, fmt.Errorf("%s:%d: %s is there twice", WorksFile, i+1, w.Name)
		}
		out = append(out, w)
	}
	return out, nil
}

// document is a standard or a specification as a text names one, whether the
// list has it or not.
var document = regexp.MustCompile(`\b(?:RFC ?\d{3,5}|(?:NIST )?SP ?\d{3}-\w+|FIPS ?\d+|IEEE ?(?:Std ?)?\d+|ISO(?:/IEC)?[ -]\d+|ITU-T [A-Z]\.?\d+|ECMA-\d+|ETSI \w+ \d+|ANSI [A-Z\d]+|CTA-\d+|W3C \w+|WHATWG|PKCS ?#?\d+|Bluetooth Core|Thread 1\.\d|ZCL)\b`)

// module is a line of a go.mod that requires one.
var module = regexp.MustCompile(`(?m)^(?:require )?\t?([a-z][\w.-]*\.[a-z]+/\S+) v\d`)

// CheckWorks holds the list to the tree: every project of [ProjectsFile], every
// module a go.mod requires and every document a text names is on it.
func CheckWorks(root string) (open int, wrong []string, err error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(WorksFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return 0, nil, err
	}
	works, err := ParseWorks(string(raw))
	if err != nil {
		return 0, nil, err
	}
	names, err := Tracked(root)
	if err != nil {
		return 0, nil, err
	}
	t, err := ReadTracked(root, names)
	if err != nil {
		return 0, nil, err
	}
	raw, err = os.ReadFile(filepath.Join(root, filepath.FromSlash(ProjectsFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return 0, nil, err
	}
	listed := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if name, _, ok := strings.Cut(line, "\t"); ok && !strings.HasPrefix(line, "#") {
			listed[name] = true
			if !slices.ContainsFunc(works, func(w Work) bool { return w.Name == name && w.Document == nil }) {
				wrong = append(wrong, fmt.Sprintf("%s has no row for %s", WorksFile, name))
			}
		}
	}
	for _, w := range works {
		if w.Compared == WorkOpen {
			open++
		}
		if w.Document == nil && !listed[w.Name] {
			wrong = append(wrong, fmt.Sprintf("%s: %s has no licence in %s", WorksFile, w.Name, ProjectsFile))
		}
	}
	found := make([]string, len(names))
	each := func(i int) {
		name := names[i]
		if path.Base(name) == "go.mod" {
			raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: a tracked file
			if err != nil {
				found[i] = err.Error()
				return
			}
			found[i] = t.unlistedModule(string(raw))
		} else if t.Has(name) {
			found[i] = t.unlistedDocument(name, works)
		}
	}
	Each(len(names), each)
	for i, f := range found {
		if f != "" {
			wrong = append(wrong, names[i]+": "+f)
		}
	}
	return open, wrong, nil
}

// ownModules are the module's family.
var ownModules = []string{"thingfabric.dev/", "example.com/", "example.invalid/"}

func (t *Tree) unlistedModule(text string) string {
	for _, m := range module.FindAllStringSubmatch(text, -1) {
		name := strings.TrimPrefix(m[1], "github.com/")
		known := slices.ContainsFunc(ownModules, func(o string) bool { return strings.HasPrefix(name, o) })
		for project := range t.projects.licences {
			host, _, _ := strings.Cut(project, "/")
			known = known || name == project || strings.HasPrefix(name, project+"/") || strings.HasPrefix(project, "modernc.org/") && strings.HasPrefix(name, host+"/")
		}
		if !known {
			return m[1] + " is not in " + ProjectsFile
		}
	}
	return ""
}

func (t *Tree) unlistedDocument(name string, works []Work) string {
	for _, b := range t.files[name].blocks {
		for _, d := range document.FindAllString(b.Text, -1) {
			if !slices.ContainsFunc(works, func(w Work) bool { return w.Document != nil && w.Document.MatchString(d) }) {
				return fmt.Sprintf("line %d: %s is not in %s", b.Line, d, WorksFile)
			}
		}
	}
	return ""
}
