// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/headercheck/structure"
)

// parallel is a source file a file of the module is closely parallel to.
type parallel struct {
	Source, File string
	// By are the measures that say so, by commas: "names", "bodies", "order".
	By string
}

// byOrder names the measure of follows.go.
const byOrder = "order"

func (p parallel) place() string { return p.Source + " " + p.File }

// reference is every file of the sources whose functions are read.
type reference struct {
	files []structure.Source
	// byBase are the files that are no test, by base name.
	byBase map[string][]string
	// byName are all of them, tests too, by base name.
	byName map[string][]string
	// orders are the orders the protocol gives: messages, by their types.
	orders []any
	// source is the project of each first part of a name.
	source map[string]fileheader.Source
	// index and functions are of all of them, once parallels has run.
	index     *structure.Index
	functions map[string][]structure.Function
}

func newReference() *reference {
	return &reference{byBase: map[string][]string{}, byName: map[string][]string{}, source: map[string]fileheader.Source{}}
}

func (r *reference) add(src fileheader.Source, name, text string) {
	if !structure.Readable(name) || isModelOutput(name) {
		return
	}
	full := src.String() + "/" + name
	r.source[src.String()] = src
	r.files = append(r.files, structure.Source{Name: full, Text: text})
	r.byName[path.Base(name)] = append(r.byName[path.Base(name)], full)
	if strings.Contains(text, "enum") {
		r.orders = append(r.orders, messageOrders(text)...)
	}
	if !isSourceTest(name) && !strings.Contains(name, ".test.") {
		r.byBase[path.Base(name)] = append(r.byBase[path.Base(name)], full)
	}
}

// citedFile is a file of a source as a comment names it.
var citedFile = regexp.MustCompile(`[\w@./+-]*\w\.(?:tsx?|cpp|cc|c|hpp|h|mm|py)\b`)

// named are the source files the comments of a file name, each by its path or
// by an end of it no other file has.
func (r *reference) named(blocks []fileheader.Block) map[string]bool {
	out := map[string]bool{}
	for _, b := range blocks {
		for _, c := range citedFile.FindAllString(b.Text, -1) {
			var found []string
			for _, full := range r.byBase[path.Base(c)] {
				if strings.HasSuffix(full, "/"+strings.TrimPrefix(c, "./")) {
					found = append(found, full)
				}
			}
			if len(found) == 1 {
				out[found[0]] = true
			}
		}
	}
	return out
}

// parallels measures the structure of the module's Go files. carried are the
// source files each has text of, which count as named.
func (r *reference) parallels(root string, names []string, tree *fileheader.Tree, found []run) (map[string][]parallel, error) {
	carried := map[string]map[string]bool{}
	for i := range found {
		f := found[i].file
		if carried[f] == nil {
			carried[f] = map[string]bool{}
		}
		carried[f][found[i].from.source.String()+"/"+found[i].from.file] = true
	}
	r.index, r.functions = structure.NewIndex(r.files)
	model, err := readModel(root)
	if err != nil {
		return nil, err
	}
	orders := structure.NewOrders([]any{model, r.orders})
	var files []string
	for _, name := range names {
		if structure.Readable(name) && tree.Has(name) && !tree.Verdict(name).Generated {
			files = append(files, name)
		}
	}
	out, errs := make([][]parallel, len(files)), make([]error, len(files))
	fileheader.Each(len(files), func(i int) {
		name := files[i]
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: a tracked file
		if err != nil {
			errs[i] = err
			return
		}
		mine := structure.Functions(name, string(raw))
		by := map[string][]string{}
		blocks, _ := tree.Blocks(name) // read whole, or the measurement of its text says so
		if !strings.HasSuffix(name, "_test.go") {
			candidates := r.named(blocks)
			for full := range carried[name] {
				if base := path.Base(full); slices.Contains(r.byBase[base], full) {
					candidates[full] = true
				}
			}
			for full := range candidates {
				if structure.ByNames(mine, r.functions[full]).Parallel() {
					by[full] = append(by[full], "names")
				}
			}
		}
		for full := range r.index.ByBodies(mine) {
			by[full] = append(by[full], "bodies")
		}
		for full := range r.follows(name, string(raw), blocks, orders) {
			by[full] = append(by[full], byOrder)
		}
		for full, measures := range by {
			src, file, _ := strings.Cut(full, "/")
			out[i] = append(out[i], parallel{src, file, strings.Join(measures, ", ")})
		}
		slices.SortFunc(out[i], func(a, b parallel) int { return cmp.Compare(a.place(), b.place()) })
	})
	all := map[string][]parallel{}
	for i, name := range files {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if len(out[i]) > 0 {
			all[name] = out[i]
		}
	}
	return all, nil
}

// parallelFile is the committed record of the measured pairs, held by `make
// header-check` and written by `make header-report`: path, source, source file
// and the measures that say so.
const parallelFile = "script/headercheck/parallel.tsv"

const parallelHead = "# path\tsource\tsource file\tmeasured by"

func readParallels(root string) (map[string][]parallel, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(parallelFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return parseParallels(string(raw))
}

func parseParallels(text string) (map[string][]parallel, error) {
	out := map[string][]parallel{}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 4 || slices.Contains(cols, "") {
			return nil, fmt.Errorf("%s:%d: want path, source, source file and measures, separated by tabs", parallelFile, i+1)
		}
		out[cols[0]] = append(out[cols[0]], parallel{cols[1], cols[2], cols[3]})
	}
	return out, nil
}

func parallelText(all map[string][]parallel) string {
	var b strings.Builder
	b.WriteString(parallelHead + "\n")
	for _, name := range sortedKeys(all) {
		for _, p := range all[name] {
			fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", name, p.Source, p.File, p.By)
		}
	}
	return b.String()
}

// holdParallels holds the committed record to the measured pairs, and every
// pair to a declaration or a read, unless the record of the base has one for
// the file already.
func holdParallels(w *bytes.Buffer, root string, now map[string][]parallel, tree *fileheader.Tree, write bool) ([]string, error) {
	committed, err := readParallels(root)
	if err != nil {
		return nil, err
	}
	reads, err := fileheader.ReadReads(root)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, list := range now {
		n += len(list)
	}
	fmt.Fprintf(w, "headercheck: %d files are closely parallel to a source file, in %d pairs\n", len(now), n)
	var out []string
	if text := parallelText(now); text != parallelText(committed) {
		if !write {
			for _, name := range sortedKeys(now) {
				if !slices.Equal(now[name], committed[name]) {
					out = append(out, fmt.Sprintf("%s: the measured pairs of %s are %v, the record holds %v: run `make header-report`", parallelFile, name, now[name], committed[name]))
				}
			}
			for _, name := range sortedKeys(committed) {
				if len(now[name]) == 0 {
					out = append(out, fmt.Sprintf("%s: %s has no measured pair any more: run `make header-report`", parallelFile, name))
				}
			}
		} else if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(parallelFile)), []byte(text), 0o644); err != nil { //nolint:gosec // G306: a committed file
			return nil, err
		} else {
			fmt.Fprintf(w, "headercheck: %s written\n", parallelFile)
		}
	}
	raw, _, err := atBase(root, parallelFile)
	if err != nil || raw == "" { // no record at the base: this is its introduction
		return out, err
	}
	base, err := parseParallels(raw)
	if err != nil {
		return nil, err
	}
	s := standing{root: root, tree: tree, reads: reads, parallels: now}
	for _, name := range sortedKeys(now) {
		if c, err := s.structure(name); err != nil {
			return nil, err
		} else if c.state == open && len(base[name]) == 0 {
			out = append(out, fmt.Sprintf("%s is closely parallel to a source file: %s", name, c.why))
		}
	}
	return out, nil
}
