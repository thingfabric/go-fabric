// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// This file holds the rule for tests: a test that names matter.js,
// connectedhomeip or matterjs-server, or a file of one, as where a value, a
// case or a behaviour is from carries that project's notice, whether or not
// somebody found a portion. It is a precaution: a test repeats the values of
// what it tests against, and the line says no more than that the file names the
// source. That a portion was read is a row of [ComparedFile].

// projectNamed finds a project by its name.
var projectNamed = [SourceCount]*regexp.Regexp{
	MatterJS:       regexp.MustCompile(`(?i)\bmatter[. _]js\b|\bmatterjs\b|@matter/\w`),
	CHIP:           regexp.MustCompile(`(?i)\bconnectedhomeip\b|\bchip(?:'s\b|[^\w'./-]|[.](?:\W|$)|$)|\b(?:chip|matter) sdk\b`),
	MatterJSServer: regexp.MustCompile(`(?i)\bmatterjs-server\b`),
}

var (
	// serverPath is a path of matterjs-server.
	serverPath = regexp.MustCompile(`(?:packages/(?:ws-controller|ws-client|custom-clusters)|python_client)/`)
	// chipCited is a file as connectedhomeip has them. Other projects have
	// such files too, so a bare one names it only if [NoticesFile] has it.
	chipCited = regexp.MustCompile(`[\w./-]*\w\.(?:cpp|cc|hpp|h|mm|py|kt|yaml)\b`)
)

// aboutSources are the directories whose tests name the projects as what the
// check reads, not as where something is from.
var aboutSources = []string{
	"script/aheadcheck/", "script/citecheck/", "script/docscheck/", "script/headercheck/", "script/testparity/",
}

// citesAsTest reports whether the rule holds for name: a Go test, or Go code
// below a testdata directory.
func citesAsTest(name string) bool {
	return isGo(name) && (isTest(name) || strings.Contains("/"+name, "/testdata/")) &&
		!slices.ContainsFunc(aboutSources, func(dir string) bool { return strings.HasPrefix(name, dir) })
}

// cited are the projects text names and the files of them; "" stands for the
// project without a file.
func (t *Tree) cited(text string) origins {
	var out origins
	text = plain(text)
	for _, s := range []Source{MatterJS, CHIP, MatterJSServer} {
		if projectNamed[s].MatchString(text) {
			out[s] = append(out[s], "")
		}
	}
	for _, f := range sourcePath.FindAllString(text, -1) {
		s := MatterJS
		if serverPath.MatchString(f) || t.serverTests[path.Base(f)] {
			s = MatterJSServer
		}
		out[s] = append(out[s], f)
	}
	if serverPath.MatchString(text) {
		out[MatterJSServer] = append(out[MatterJSServer], "")
	}
	for _, f := range chipCited.FindAllString(text, -1) {
		if !serverPath.MatchString(f) && len(t.notices.chipFiles(f)) > 0 {
			out[CHIP] = append(out[CHIP], f)
		}
	}
	return out
}

// chipFiles are the connectedhomeip files with a row that name stands for: a
// path, its end, or a base name.
func (n Notices) chipFiles(name string) []string {
	var out []string
	for f := range maps.Keys(n[CHIP]) {
		if f != everyOther && isFile(f, name) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

func isFile(file, name string) bool { return file == name || strings.HasSuffix(file, "/"+name) }

// CitedCHIP are the files of connectedhomeip, among files, that the tests of
// the tree name and that no other file of it could be: [NoticesFile] has the
// notices of these. A name of several files stands for the project.
func (t *Tree) CitedCHIP(files []string) []string {
	byBase := map[string][]string{}
	for _, f := range files {
		byBase[path.Base(f)] = append(byBase[path.Base(f)], f)
	}
	var out []string
	for name, f := range t.files {
		if !citesAsTest(name) {
			continue
		}
		for _, b := range f.blocks {
			for _, c := range chipCited.FindAllString(plain(b.Text), -1) {
				var are []string
				for _, file := range byBase[path.Base(c)] {
					if isFile(file, c) {
						are = append(are, file)
					}
				}
				if len(are) == 1 && !serverPath.MatchString(c) {
					out = append(out, are[0])
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ofCited are the notices of the connectedhomeip files cited, or that of the
// project where none of them states one.
func (n Notices) ofCited(cited []string) []Notice {
	var out []Notice
	for _, c := range cited {
		if c == "" {
			continue
		}
		for _, f := range n.chipFiles(c) {
			out = append(out, n[CHIP][f]...)
		}
	}
	if len(out) == 0 {
		out = n[CHIP][everyOther]
	}
	return mergeNotices(out)
}
