// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fileheader states the two lines every source file of the module
// opens with, and decides from what a file says which copyright line it
// carries: the module's own, or the module's own followed by the projects
// the file has portions of.
//
// Three users share it, so the line has one spelling: the generators under
// script/ write [Own] or [FromMatterJS] at the head of what they emit,
// script/headercheck rewrites the line of every other file, and
// TestLicenseHeaderOnEveryGoFile (license_header_test.go) holds every file
// to [Tree.Want].
package fileheader

import (
	"fmt"
	"regexp"
	"strings"
)

// The header lines, without a comment leader.
const (
	// SPDX is the licence line automated scanners read.
	SPDX = "SPDX-License-Identifier: Apache-2.0"
	// Copyright is the copyright line of a file with no portions of
	// another project.
	Copyright = "Copyright (C) 2026 The go-fabric Authors."

	portions      = " Portions derived from "
	matterJSClaim = "matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0"
)

// The complete two-line header of a Go file, for a generator's template.
const (
	// Own opens a generated file whose input is the module's own.
	Own = "// " + SPDX + "\n// " + Copyright + "\n"
	// FromMatterJS opens a file generated from parity/schema.json, the
	// matter.js model extract.
	FromMatterJS = "// " + SPDX + "\n// " + Copyright + portions + matterJSClaim + ".\n"
)

// Source is a project a file can have portions of.
type Source uint8

// The sources, in the order a copyright line names them.
const (
	MatterJS Source = iota
	CHIP
	MatterJSServer
	// SourceCount is the number of sources.
	SourceCount
)

// claims are the sources' notices as a copyright line states them. The
// years are those of the projects' own file headers: matter.js at the
// schema pin, matterjs-server at the commit script/testparity pins. The
// headers of connectedhomeip differ by file, so its years are those of the
// files the row in [CHIPFile] names; %s stands for them.
var claims = [SourceCount]string{
	MatterJS:       matterJSClaim,
	CHIP:           "connectedhomeip, Copyright %sProject CHIP Authors, Apache-2.0",
	MatterJSServer: "matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0",
}

var names = [SourceCount]string{MatterJS: "matter.js", CHIP: "connectedhomeip", MatterJSServer: "matterjs-server"}

// String is the project's name.
func (s Source) String() string { return names[s] }

// parseSource is the source called name.
func parseSource(name string) (Source, bool) {
	for s, n := range names {
		if n == name {
			return Source(s), true //nolint:gosec // G115: an index of a three-element array
		}
	}
	return 0, false
}

// Sources is a set of sources.
type Sources [SourceCount]bool

// Any reports whether the set holds a source.
func (s Sources) Any() bool { return s != Sources{} }

// add puts every source of o into s.
func (s *Sources) add(o Sources) {
	for i, in := range o {
		s[i] = s[i] || in
	}
}

// List are the set's sources in the order a copyright line names them.
func (s Sources) List() []Source {
	var out []Source
	for i, in := range s {
		if in {
			out = append(out, Source(i)) //nolint:gosec // G115: an index of a three-element array
		}
	}
	return out
}

// Line is the copyright line, without a comment leader, of a file with
// portions of s. chipYears are the years of its connectedhomeip sources, ""
// when their headers state none.
func Line(s Sources, chipYears string) string {
	list := s.List()
	if len(list) == 0 {
		return Copyright
	}
	notices := make([]string, len(list))
	for i, src := range list {
		notices[i] = claims[src]
		if src == CHIP {
			if chipYears != "" {
				chipYears += " "
			}
			notices[i] = fmt.Sprintf(claims[src], chipYears)
		}
	}
	return Copyright + portions + strings.Join(notices, "; from ") + "."
}

// copyrightLine is a copyright line of the module in any form it has had,
// split into its comment leader and the line itself.
var copyrightLine = regexp.MustCompile(`^(\s*(?://|#|--)\s*)(Copyright \(C\) 2026 (?:SukramJ|The go-fabric Authors)\..*?)(\s*)$`)

// headLines is how far into a file its header is looked for: a shell
// script's follows the interpreter line, a Go file's may follow a build
// constraint.
const headLines = 8

// Head finds the copyright line of a source file: its index among lines
// and its comment leader; ok is false when the file has none.
func Head(lines []string) (at int, leader, line string, ok bool) {
	for i, l := range lines[:min(len(lines), headLines)] {
		if m := copyrightLine.FindStringSubmatch(l); m != nil {
			return i, m[1], m[2], true
		}
	}
	return 0, "", "", false
}

// IsDoc reports whether name is a page whose code examples show the
// header: the documentation and the two rule files.
func IsDoc(name string) bool {
	return name == "AGENTS.md" || name == "CONTRIBUTING.md" || (strings.HasPrefix(name, "docs/") && strings.HasSuffix(name, ".md"))
}

// example is the copyright line of a Go example in a page, alone on its
// line or in backticks.
var example = regexp.MustCompile("^(\\s*`?// )Copyright \\(C\\) 2026 (?:SukramJ|The go-fabric Authors)\\.(`?)$")

// SetExamples sets the header examples of a page, which show a file with
// no portions of a source, and reports a change.
func SetExamples(lines []string) bool {
	changed := false
	for i, l := range lines {
		if m := example.FindStringSubmatch(l); m != nil {
			if want := m[1] + Copyright + m[2]; want != l {
				lines[i], changed = want, true
			}
		}
	}
	return changed
}
