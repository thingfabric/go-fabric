// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// This file finds the production files that follow a source statement by
// statement without saying that they are a port: code annotated line by line
// with the source's lines, or declarations each said to be one of the source.
// Such a file is undecided until it states its port or a row of [DecidedFile]
// says what was read.

const (
	// annotatedLines is how many code lines and declarations annotated with a
	// source's lines make a file undecided, annotatedDecls how many
	// declarations alone do.
	annotatedLines = 5
	annotatedDecls = 3

	// annotatedKey opens the key of a decision about them.
	annotatedKey = "annotated:"

	citedFile = `[\w./-]*\w\.(?:cpp|cc|c|hpp|h|mm|tsx?|py|proto|matter)\b`
)

var (
	// annotation is a source's lines in a comment after code: ":12-14" or
	// "X.cpp:12", also as a link's anchor, "X.cpp#L12".
	annotation = regexp.MustCompile(`(?:^|[\s(,])(` + citedFile + `)?(?::|#L)\d+`)
	// onlyLines is a comment that is nothing but such an annotation: above a
	// statement it annotates it as one behind it does.
	onlyLines = regexp.MustCompile(`^(?:(?:see|cf\.?) )?\(?(?:` + citedFile + `)?(?::|#L)\d+(?:[-–,\d :]*)\)?\.?$`)
	// identity opens a doc comment that says what the declaration is in the
	// source: "Play is HandlePlay (X.cpp:124-134)".
	identity = regexp.MustCompile(`^(?:The )?[\w.]+ (?:is|are) (?:[^.;:()]|\w\.\w){1,80}[ (](` + citedFile + `)?(?::|#L)\d+`)
	cited    = regexp.MustCompile(citedFile)
)

// citedHints are in every citation of a file; see verbHints.
var citedHints = []string{".cpp", ".c", ".hpp", ".h", ".mm", ".ts", ".py", ".proto", ".matter"}

// lineRef reports whether a colon, or "#L", stands before a digit in text.
func lineRef(text string) bool {
	for i := 1; i < len(text); i++ {
		if (text[i-1] == ':' || text[i-1] == 'L') && '0' <= text[i] && text[i] <= '9' {
			return true
		}
	}
	return false
}

// citedSource is the source a cited file belongs to, by its type.
func (t *Tree) citedSource(file string) Source {
	switch path.Ext(file) {
	case ".ts", ".tsx":
		if t.serverTests[path.Base(file)] || strings.Contains(file, "packages/ws-") {
			return MatterJSServer
		}
		return MatterJS
	case ".proto":
		return AioESPHomeAPI
	}
	return CHIP
}

// annotated counts the code lines and the declarations of name annotated
// with lines of each source. Lines without a file are those of the file named
// last; when name has portions of some source and not of that one, they may as
// well be the other's, and do not count.
func (t *Tree) annotated(name string) (lines, decls [SourceCount]int) {
	have := t.Verdict(name).Sources()
	last := MatterJS
	for _, b := range t.files[name].blocks {
		text := plain(b.Text)
		pattern, count := identity, &decls
		if b.trailing || onlyLines.MatchString(text) {
			pattern, count = annotation, &lines
		}
		names := containsAny(text, citedHints)
		if !names && !lineRef(text) {
			continue
		}
		if m := pattern.FindStringSubmatchIndex(text); m != nil {
			if file := cited.FindString(text[:m[1]]); file != "" {
				count[t.citedSource(file)]++
			} else if have[last] || !have.Any() {
				count[last]++
			}
		}
		if !names {
			continue
		}
		if files := cited.FindAllString(text, -1); len(files) > 0 {
			last = t.citedSource(files[len(files)-1])
		}
	}
	return lines, decls
}

// unclassified says that name follows a source statement by statement and no
// rule gives it that source.
func (t *Tree) unclassified(name string) string {
	if !strings.HasSuffix(name, ".go") || isTest(name) {
		return ""
	}
	have := t.Verdict(name).Sources()
	lines, decls := t.annotated(name)
	for s := range lines {
		src := Source(s) //nolint:gosec // G115: an index of the array of sources
		n := lines[s] + decls[s]
		if have[s] || n < annotatedLines && decls[s] < annotatedDecls || t.decided.hasAnnotated(name, src, n) {
			continue
		}
		return fmt.Sprintf("%d code lines and %d declarations are annotated with lines of %s, and nothing decides whether the file is a port: state it, "+
			"or read the source and give %s the row %s\t%s%d\t%s\t<what was read, file:lines, and why it is no portion>",
			lines[s], decls[s], src, DecidedFile, name, annotatedKey, n, src)
	}
	return ""
}

// hasAnnotated reports whether a row decides n annotations of name with lines
// of s, or more.
func (d *Decisions) hasAnnotated(name string, s Source, n int) bool {
	for _, r := range d.rows {
		count, ok := strings.CutPrefix(r.key, annotatedKey)
		if !ok || r.path != name || r.opening != s.String() {
			continue
		}
		if most, err := strconv.Atoi(count); err == nil && n <= most {
			d.use(r)
			return true
		}
	}
	return false
}
