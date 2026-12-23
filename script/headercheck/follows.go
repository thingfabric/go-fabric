// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/headercheck/structure"
)

// This file measures which files follow a source file function by function. A
// function of ours stands for the one of a source file its comment cites, or
// for the one there that has its name, in a file ours names; a comment is the
// one above it or one in its first lines. New, Start, Stop, Close and String
// stand for none. Three functions or more whose places rise,
// one after the other with at most one function of the module's own between two,
// are a part that follows the source (rule 4 of docs/reference/provenance.md).
// A function go test runs stands for a case of a source's test only.
//
// The place of a citation is the source's function its lines begin in, so that
// one function of a source told in several of ours is one place, and a part of
// that kind is not found. A step from one
// to the next that the protocol gives does not count: the data model lists the
// two names in this order (parity/schema.json, by their numbers), or an
// enumeration of message types in the sources does.

const (
	followLeast = 3 // functions that follow a source file
	followGap   = 1 // own functions between two of them
	firstLines  = 3 // of a body, whose comments say what the function follows
)

// ownFunction is a function of a file of the module.
type ownFunction struct {
	name      string
	line, end int
}

// ownFunctions are the functions and methods of a file in their order.
func ownFunctions(name, src string) []ownFunction {
	var out []ownFunction
	if !strings.HasSuffix(name, ".go") {
		for _, f := range structure.Functions(name, src) {
			out = append(out, ownFunction{f.Name, f.Line, f.End})
		}
		return out
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil // the build says so
	}
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok {
			out = append(out, ownFunction{f.Name.Name, fset.Position(f.Pos()).Line, fset.Position(f.End()).Line})
		}
	}
	return out
}

// testFunction is a function go test runs: it tries functions of a source and
// has the structure of none, so it stands for a test case of a source only.
var testFunction = regexp.MustCompile(`^(?:Test|Benchmark|Fuzz|Example)(?:[^a-z]|$)`)

// everyones are the functions every type with a lifetime has, in the order of
// that lifetime.
var everyones = regexp.MustCompile(`(?i)^(?:new|start|stop|close|string)$`)

// citation is a place in a source file a comment names.
type citation struct {
	file      string
	line, end int
}

// citedLines reads a file of a source with the lines behind it, and the lines
// of the same file that follow alone.
var citedLines = regexp.MustCompile(`([\w@./+-]*\w\.(?:tsx?|cpp|cc|c|hpp|h|mm|py)\b)(?::(\d+)(?:-(\d+))?)?|:(\d+)(?:-(\d+))?\b`)

// citations are the places a text names, each with its file as found by at.
func citations(text string, at func(cited string) string) []citation {
	var out []citation
	file := ""
	for _, m := range citedLines.FindAllStringSubmatch(text, -1) {
		from, to := m[4], m[5]
		if m[1] != "" {
			file, from, to = at(m[1]), m[2], m[3]
		}
		if line, err := strconv.Atoi(from); err == nil && file != "" {
			end, _ := strconv.Atoi(to) // 0 for one line
			out = append(out, citation{file, line, max(line, end)})
		}
	}
	return out
}

// resolver finds the source file a comment of one file names: the only one with
// this end of its path, else the only one of those the file names in full.
func (r *reference) resolver(blocks []fileheader.Block) func(cited string) string {
	ends := func(cited string) []string {
		var out []string
		for _, full := range r.byName[path.Base(cited)] {
			if strings.HasSuffix(full, "/"+strings.TrimPrefix(cited, "./")) {
				out = append(out, full)
			}
		}
		return out
	}
	known := map[string]bool{}
	for _, b := range blocks {
		for _, c := range citedFile.FindAllString(b.Text, -1) {
			if found := ends(c); len(found) == 1 {
				known[found[0]] = true
			}
		}
	}
	return func(cited string) string {
		found := ends(cited)
		if len(found) > 1 {
			found = slices.DeleteFunc(found, func(f string) bool { return !known[f] })
		}
		if len(found) == 1 {
			return found[0]
		}
		return ""
	}
}

// placeOf is where the function of a source file begins that a citation is of:
// the innermost its first line is in, else the first that begins in its lines,
// as a comment stands above its function.
func placeOf(functions []structure.Function, c citation) (at spot, ok bool) {
	in, next := -1, -1
	for i := range functions {
		switch f := &functions[i]; {
		case f.Line <= c.line && c.line <= f.End:
			if in < 0 || f.Line >= functions[in].Line {
				in = i
			}
		case c.line < f.Line && f.Line <= c.end:
			if next < 0 || f.Line < functions[next].Line {
				next = i
			}
		}
	}
	if in < 0 {
		in = next
	}
	if in < 0 {
		return spot{}, false
	}
	return spot{functions[in].Line, functions[in].Name}, true
}

// spot is a place a declaration of ours stands for.
type spot struct {
	line int
	name string
}

// follows are the source files a file of ours follows, by their full names,
// with the declarations that do.
func (r *reference) follows(name, src string, blocks []fileheader.Block, orders *structure.Orders) map[string][]string {
	decls := ownFunctions(name, src)
	if len(decls) < followLeast {
		return nil
	}
	resolve := r.resolver(blocks)
	named := map[string]bool{}
	for _, b := range blocks {
		for _, c := range citedFile.FindAllString(b.Text, -1) {
			if f := resolve(c); f != "" {
				named[f] = true
			}
		}
	}
	spots := make([]map[string][]spot, len(decls))
	for i, d := range decls {
		spots[i] = map[string][]spot{}
		if everyones.MatchString(d.name) {
			continue
		}
		for _, b := range blocks {
			above, inside := b.End == d.line-1, b.Line >= d.line && b.Line <= min(d.end, d.line+firstLines)
			if b.PackageDoc || !above && !inside {
				continue
			}
			for _, c := range citations(b.Text, resolve) {
				if at, ok := placeOf(r.functions[c.file], c); ok && (isTestSource(c.file) || !testFunction.MatchString(d.name)) {
					spots[i][c.file] = append(spots[i][c.file], at)
				}
			}
		}
		for full := range named {
			if len(spots[i][full]) > 0 {
				continue
			}
			for _, f := range r.functions[full] {
				if structure.SameName(d.name, f.Name) {
					spots[i][full] = append(spots[i][full], spot{f.Line, f.Name})
				}
			}
		}
	}
	out := map[string][]string{}
	for full := range named {
		if run := longestRun(decls, spots, full, orders); len(run) >= followLeast {
			out[full] = run
		}
	}
	return out
}

// longestRun is the longest run of declarations whose places in the source file
// full rise, without the steps the protocol gives.
func longestRun(decls []ownFunction, spots []map[string][]spot, full string, orders *structure.Orders) []string {
	type end struct {
		spot
		decl, own, from int
	}
	var ends []end
	best := -1
	for i := range decls {
		first := len(ends)
		for _, s := range spots[i][full] {
			e := end{s, i, 1, -1}
			for k := first - 1; k >= 0; k-- {
				p := &ends[k]
				if i-p.decl-1 > followGap {
					break
				}
				if p.line >= s.line {
					continue
				}
				own := p.own + 1
				if orders.Before(decls[p.decl].name, decls[i].name) || orders.Before(p.name, s.name) {
					own--
				}
				if own > e.own || own == e.own && e.from < 0 {
					e.own, e.from = own, k
				}
			}
			ends = append(ends, e)
			if best < 0 || e.own > ends[best].own {
				best = len(ends) - 1
			}
		}
	}
	if best < 0 || ends[best].own < followLeast {
		return nil
	}
	var out []string
	for k := best; k >= 0; k = ends[k].from {
		out = append(out, decls[ends[k].decl].name)
	}
	slices.Reverse(out)
	return out
}

// messageTypes reads the enumerations of message types of a source file.
var messageTypes = regexp.MustCompile(`(?s)\benum(?: class)? (?:MessageType|MsgType|\w+MessageType)\b[^{]*\{([^}]*)\}`)

var enumMember = regexp.MustCompile(`(?m)^\s*(\w+)\s*=`)

func messageOrders(text string) []any {
	enums := messageTypes.FindAllStringSubmatch(text, -1)
	out := make([]any, 0, len(enums))
	for _, m := range enums {
		members := enumMember.FindAllStringSubmatch(m[1], -1)
		list := make([]any, 0, len(members))
		for _, n := range members {
			list = append(list, n[1])
		}
		out = append(out, list)
	}
	return out
}
