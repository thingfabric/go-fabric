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

	portions = " Portions derived from "
	// Portions stands in the copyright line of a file with a notice.
	Portions      = portions
	matterJSClaim = "matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0"
)

// The complete two-line header of a Go file, for a generator's template.
const (
	// Own opens a generated file whose input is the module's own.
	Own = "// " + SPDX + "\n// " + Copyright + "\n"
	// FromMatterJS opens a file generated from parity/schema.json, the
	// matter.js model extract. Its notice is the "*" row of [NoticesFile].
	FromMatterJS = "// " + SPDX + "\n// " + Copyright + portions + matterJSClaim + ".\n"
	// FromMatterJSServer opens a file generated from the entries of
	// parity/custom.json that are extracted from matterjs-server.
	FromMatterJSServer = "// " + SPDX + "\n// " + Copyright + portions + "matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.\n"
)

// FromMatterJSAndCHIP opens a file generated from the matter.js model extract
// that also has portions of a connectedhomeip file with this notice.
func FromMatterJSAndCHIP(notice string) string {
	return strings.TrimSuffix(FromMatterJS, ".\n") + "; from connectedhomeip, Copyright " + notice + ", Apache-2.0.\n"
}

// Source is a project a file can have portions of.
type Source uint8

// The sources, in the order a copyright line names them.
const (
	MatterJS Source = iota
	CHIP
	MatterJSServer
	ZigbeeConverters
	CIERGBConverter
	AioESPHomeAPI
	Zeroconf
	// SourceCount is the number of sources.
	SourceCount
)

// projects are the sources: a further one is a constant above, an entry
// here, a statement pattern (select.go) and its notice ([NoticesFile]).
var projects = [SourceCount]struct {
	name, licence string
	// licenceFile is the project's licence text in this repository, for a
	// project whose files carry no notice of their own: the notice is the
	// one it states.
	licenceFile string
}{
	MatterJS:         {name: "matter.js", licence: "Apache-2.0"},
	CHIP:             {name: "connectedhomeip", licence: "Apache-2.0"},
	MatterJSServer:   {name: "matterjs-server", licence: "Apache-2.0"},
	ZigbeeConverters: {name: "zigbee-herdsman-converters", licence: "MIT", licenceFile: "licenses/LICENSE-zigbee-herdsman-converters.txt"},
	CIERGBConverter:  {name: "cie-rgb-converter", licence: "MIT", licenceFile: "licenses/LICENSE-cie-rgb-converter.txt"},
	AioESPHomeAPI:    {name: "aioesphomeapi", licence: "MIT", licenceFile: "ble/esphome/licenses/LICENSE-aioesphomeapi.txt"},
	Zeroconf:         {name: "grandcat/zeroconf", licence: "MIT", licenceFile: "licenses/LICENSE-grandcat-zeroconf.txt"},
}

// String is the project's name.
func (s Source) String() string { return projects[s].name }

// LicenceFile is the licence text in this repository that states the
// project's notice, "" for a project whose files state it.
func (s Source) LicenceFile() string { return projects[s].licenceFile }

// ParseSource is the source called name.
func ParseSource(name string) (Source, bool) {
	for s, p := range projects {
		if p.name == name {
			return Source(s), true //nolint:gosec // G115: an index of the array of sources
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
			out = append(out, Source(i)) //nolint:gosec // G115: an index of a the array of sources
		}
	}
	return out
}

// Without is the set without the sources of o.
func (s Sources) Without(o Sources) Sources {
	for i, in := range o {
		s[i] = s[i] && !in
	}
	return s
}

// Stated are the sources the copyright line names whose notice it has; ok is
// false for a line that is none, or that is number at of its file and so not in
// the header.
func Stated(at int, line string) (s Sources, ok bool) {
	m := copyrightLine.FindStringSubmatch(line)
	if m == nil || at > headLines {
		return s, false
	}
	_, claims, ok := strings.Cut(m[2], portions)
	for _, claim := range strings.Split(claims, "; from ") {
		for i := range projects {
			s[i] = s[i] || strings.HasPrefix(claim, projects[i].name+", ")
		}
	}
	return s, ok
}

// Line is the copyright line, without a comment leader, of a file with
// portions of the sources that have notices.
func Line(notices [SourceCount][]Notice) string {
	var out []string
	for s, list := range notices {
		if len(list) == 0 {
			continue
		}
		var claim strings.Builder
		claim.WriteString(projects[s].name)
		for _, n := range list {
			claim.WriteString(", Copyright " + n.String())
		}
		out = append(out, claim.String()+", "+projects[s].licence)
	}
	if len(out) == 0 {
		return Copyright
	}
	return Copyright + portions + strings.Join(out, "; from ") + "."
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
