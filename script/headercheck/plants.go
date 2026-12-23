// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/headercheck/structure"
)

// This file measures the measurements. From [plantFiles] files of each source,
// chosen by the hash of their paths, it makes what a file of this module
// would look like that had taken a comment or a structure over, in each of the
// ways of plantKinds, and counts how many the measures find. plantsFile holds
// the rates: one that falls is a finding. The texts are made from the clones
// at every run, so the repository has none of them.
//
// What takes a writer, comments reworded or translated, stands in
// wordedFile, each with the passage it is of; a kind without rows is not
// measured and the output says so.

// plantsFile is the record: kind, source, found and number, separated by tabs.
const plantsFile = "script/headercheck/plants.tsv"

// wordedFile lists the plants somebody wrote: kind, source, source file, the
// line its comment begins at, and the text, separated by tabs.
const wordedFile = "script/headercheck/worded.tsv"

const (
	plantFiles = 60
	// plantWords is the least a comment of a plant has.
	plantWords = 20
	// plantFunctions is how many comparable functions a file of a plant has.
	plantFunctions = 4
)

// wordedKinds are the kinds of [wordedFile].
var wordedKinds = []string{"comment reworded", "comment translated to German"}

// textPlants make a file with the text of a comment; name is the file's.
var textPlants = []struct {
	kind, name string
	make       func(words []string) string
}{
	{"comment verbatim", "a.go", func(w []string) string { return wrapped(w, 12) }},
	{"comment wrapped at other words", "a.go", func(w []string) string { return wrapped(w, 5) }},
	{"comment with citations put in", "a.go", func(w []string) string {
		var out []string
		for i, x := range w {
			if out = append(out, x); i%7 == 6 {
				out = append(out, "(Foo.ts:"+strconv.Itoa(i)+")")
			}
		}
		return wrapped(out, 12)
	}},
	{"comment after code, line by line", "a.go", func(w []string) string {
		var b strings.Builder
		b.WriteString("package a\n\nvar (\n")
		for part := range slices.Chunk(w, 6) {
			b.WriteString("\tx = 1 // " + strings.Join(part, " ") + "\n")
		}
		return b.String() + ")\n"
	}},
	{"comment as a paragraph", "a.md", func(w []string) string { return "# T\n\n" + strings.Join(w, " ") + "\n" }},
	{"comment in a script", "a.sh", func(w []string) string { return "# " + strings.Join(w, " ") + "\n" }},
	{"comment, its first ten words", "a.go", func(w []string) string { return wrapped(w[:10], 12) }},
	{"comment, its first seven words", "a.go", func(w []string) string { return wrapped(w[:7], 12) }},
	{"comment, its first six words", "a.go", func(w []string) string { return wrapped(w[:6], 12) }},
	{"comment, its halves swapped", "a.go", func(w []string) string { return wrapped(slices.Concat(w[len(w)/2:], w[:len(w)/2]), 12) }},
	{"comment, each eighth word another", "a.go", func(w []string) string { return wrapped(replaced(w, 8), 12) }},
	{"comment, each fifth word another", "a.go", func(w []string) string { return wrapped(replaced(w, 5), 12) }},
}

func wrapped(words []string, width int) string {
	var b strings.Builder
	b.WriteString("package a\n\n")
	for part := range slices.Chunk(words, width) {
		b.WriteString("// " + strings.Join(part, " ") + "\n")
	}
	return b.String() + "var x = 1\n"
}

func replaced(words []string, each int) []string {
	out := slices.Clone(words)
	for i := each - 1; i < len(out); i += each {
		out[i] = "otherwise"
	}
	return out
}

func same(s string) string { return s }

// anotherName is another name for s, of the same case.
func anotherName(s string) string {
	if first, _ := utf8.DecodeRuneInString(s); s == "" || unicode.IsUpper(first) {
		return "Xq" + s[min(1, len(s)):] + "ish"
	}
	return "xq" + s + "ish"
}

// structurePlants make the Go file of a source file's functions.
var structurePlants = []struct {
	kind string
	make func(funcs []structure.Function) string
}{
	{"structure, function by function", func(f []structure.Function) string { return ported(f, same, same) }},
	{"structure, functions renamed", func(f []structure.Function) string { return ported(f, anotherName, same) }},
	{"structure, functions in another order", func(f []structure.Function) string { return ported(backwards(f), same, same) }},
	{"structure, functions renamed and in another order", func(f []structure.Function) string { return ported(backwards(f), anotherName, same) }},
	{"structure, every name another", func(f []structure.Function) string { return ported(f, anotherName, anotherName) }},
	{"structure, half of the functions", func(f []structure.Function) string { return ported(f[:(len(f)+1)/2], same, same) }},
	{"structure, two functions made one", merged},
}

func backwards(f []structure.Function) []structure.Function {
	f = slices.Clone(f)
	slices.Reverse(f)
	return f
}

func ported(funcs []structure.Function, name, inner func(string) string) string {
	var b strings.Builder
	b.WriteString("package a\n\n")
	for _, f := range funcs {
		b.WriteString(f.Render(name(strings.TrimLeft(f.Name, "#")), inner))
	}
	return b.String()
}

// merged renames the functions and joins each to the next.
func merged(funcs []structure.Function) string {
	var b strings.Builder
	b.WriteString("package a\n\n")
	for i := 0; i < len(funcs); i += 2 {
		first := strings.TrimSuffix(funcs[i].Render(anotherName(funcs[i].Name), same), "}\n")
		if i+1 < len(funcs) {
			_, second, _ := strings.Cut(funcs[i+1].Render("x", same), "{\n")
			b.WriteString(first + second)
		} else {
			b.WriteString(first + "}\n")
		}
	}
	return b.String()
}

// rate is how many plants of a kind the measures find.
type rate struct{ found, of int }

type rateKey struct {
	kind   string
	source string
}

// sampled is a file the plants are made from.
type sampled struct {
	at   place
	text string
	key  string
}

// sample keeps the files of each source with the least hash of their paths
// among those wanted.
type sample struct {
	wanted func(name, text string) bool
	files  [fileheader.SourceCount][]sampled
}

func (s *sample) add(at place, text string) {
	sum := sha256.Sum256([]byte(at.file))
	f := sampled{at, text, string(sum[:])}
	list := s.files[at.source]
	if len(list) == plantFiles && f.key >= list[len(list)-1].key || !s.wanted(at.file, text) {
		return
	}
	i, _ := slices.BinarySearchFunc(list, f, func(a, b sampled) int { return cmp.Compare(a.key, b.key) })
	list = slices.Insert(list, i, f)
	s.files[at.source] = list[:min(len(list), plantFiles)]
}

// plantComment is the words of the first comment of a file long enough for a
// plant, below its header, nil for none.
func plantComment(name, text string) []string {
	blocks, err := fileheader.Comments(name, []byte(text))
	if err != nil {
		return nil
	}
	for _, b := range blocks {
		words := strings.Fields(b.Text)
		if b.Line > 5 && len(fileheader.TextWords(b.Text)) >= plantWords && len(words) >= plantWords && !strings.Contains(b.Text, "Copyright") &&
			!strings.ContainsAny(b.Text, "`*\"@|") && len(fileheader.Words(strings.Join(words[:10], " "))) == 10 && allWords(words[:10]) {
			return words
		}
	}
	return nil
}

// allWords reports whether every word reads as one word, none as a number.
func allWords(words []string) bool {
	return !slices.ContainsFunc(words, func(w string) bool {
		read := fileheader.Words(w)
		return len(read) != 1 || !strings.ContainsFunc(read[0], unicode.IsLetter)
	})
}

type plants struct{ comments, structures sample }

func newPlants() *plants {
	return &plants{
		comments: sample{wanted: func(name, text string) bool { return isProduction(name) && plantComment(name, text) != nil }},
		structures: sample{wanted: func(name, text string) bool {
			return isProduction(name) && structure.Readable(name) && structure.Measurable(structure.Functions(name, text)) >= plantFunctions
		}},
	}
}

func (p *plants) add(at place, text string) {
	p.comments.add(at, text)
	p.structures.add(at, text)
}

// findsText reports whether a comment measure finds a run of the source file
// in the plant.
func findsText(at place, source, name, plant string) bool {
	blocks, err := fileheader.Comments(name, []byte(plant))
	if err != nil {
		return false
	}
	for _, size := range []int{runWords, shortWords} {
		c := newCorpus(size)
		c.add(name, fileheader.Runs(blocks))
		c.match(at.source, at.file, source)
		if len(c.runs(func(string) origin { return origin{covers: func(place) bool { return false }} })) > 0 {
			return true
		}
	}
	return false
}

// rates makes the plants and runs the measures over them.
func (p *plants) rates(index *structure.Index, functions map[string][]structure.Function, worded []wordedPlant) map[rateKey]rate {
	out := map[rateKey]rate{}
	count := func(kind string, src fileheader.Source, found bool) {
		k := rateKey{kind, src.String()}
		r := out[k]
		r.of++
		if found {
			r.found++
		}
		out[k] = r
	}
	for src, files := range p.comments.files {
		for _, f := range files {
			words := plantComment(f.at.file, f.text)
			for _, plant := range textPlants {
				count(plant.kind, fileheader.Source(src), findsText(f.at, f.text, plant.name, plant.make(words))) //nolint:gosec // G115: an index of the array of sources
			}
		}
	}
	for src, files := range p.structures.files {
		for _, f := range files {
			full := f.at.source.String() + "/" + f.at.file
			funcs := structure.Functions(f.at.file, f.text)
			for _, plant := range structurePlants {
				mine := structure.Functions("a.go", plant.make(funcs))
				found := structure.ByNames(mine, functions[full]).Parallel() || index.ByBodies(mine)[full] > 0
				count(plant.kind, fileheader.Source(src), found) //nolint:gosec // G115: an index of the array of sources
			}
		}
	}
	for _, w := range worded {
		count(w.kind, w.at.source, findsText(w.at, w.source, "a.go", wrapped(strings.Fields(w.text), 12)))
	}
	return out
}

// hold measures the rates and holds them to the record.
func (p *plants) hold(w *bytes.Buffer, root string, trees []sourceTree, m *measurement, mode overlapMode) ([]string, error) {
	worded, err := readWorded(root, trees)
	if err != nil {
		return nil, err
	}
	rates := p.rates(m.ref.index, m.ref.functions, worded)
	maps.Copy(rates, m.listRates)
	return holdRates(w, root, rates, mode)
}

// wordedPlant is a row of [wordedFile] with the text of its source file.
type wordedPlant struct {
	kind         string
	at           place
	text, source string
}

func readWorded(root string, trees []sourceTree) ([]wordedPlant, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(wordedFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	var out []wordedPlant
	for i, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 5 || !slices.Contains(wordedKinds, cols[0]) || strings.TrimSpace(cols[4]) == "" {
			return nil, fmt.Errorf("%s:%d: want one of the kinds %q, source, source file, line and text, separated by tabs", wordedFile, i+1, wordedKinds)
		}
		at := slices.IndexFunc(trees, func(t sourceTree) bool { return t.source.String() == cols[1] })
		if at < 0 {
			return nil, fmt.Errorf("%s:%d: %q is no source", wordedFile, i+1, cols[1])
		}
		source, err := trees[at].blob(cols[2])
		if err != nil {
			return nil, err
		}
		out = append(out, wordedPlant{cols[0], place{trees[at].source, cols[2]}, cols[4], source})
	}
	return out, nil
}

func ratesText(rates map[rateKey]rate) string {
	keys := make([]rateKey, 0, len(rates))
	for k := range rates {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b rateKey) int { return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.source, b.source)) })
	var b strings.Builder
	b.WriteString("# kind of plant\tsource\tfound\tof\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "%s\t%s\t%d\t%d\n", k.kind, k.source, rates[k].found, rates[k].of)
	}
	return b.String()
}

func parseRates(text string) (map[rateKey]rate, error) {
	out := map[rateKey]rate{}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 4 {
			return nil, fmt.Errorf("%s:%d: want kind, source, found and number, separated by tabs", plantsFile, i+1)
		}
		found, err := strconv.Atoi(cols[2])
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", plantsFile, i+1, err)
		}
		of, err := strconv.Atoi(cols[3])
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", plantsFile, i+1, err)
		}
		out[rateKey{cols[0], cols[1]}] = rate{found, of}
	}
	return out, nil
}

// holdRates holds the rates to the record: none falls. A write takes a rate
// that rose, and with a reason, at a lift of a source, one that fell.
func holdRates(w *bytes.Buffer, root string, now map[rateKey]rate, mode overlapMode) ([]string, error) {
	name := filepath.Join(root, filepath.FromSlash(plantsFile))
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	was, err := parseRates(string(raw))
	if err != nil {
		return nil, err
	}
	var out []string
	for k, r := range was {
		n, ok := now[k]
		if !ok || n.found*r.of < r.found*n.of {
			out = append(out, fmt.Sprintf("%s: %s of %s: the measures find %d of %d, the record has %d of %d", plantsFile, k.kind, k.source, n.found, n.of, r.found, r.of))
		}
	}
	slices.Sort(out)
	for _, kind := range wordedKinds {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(now)), func(k rateKey) bool { return k.kind == kind }) {
			fmt.Fprintf(w, "headercheck: %s has no plant of the kind %q: its rate is not measured\n", wordedFile, kind)
		}
	}
	switch {
	case maps.Equal(now, was):
	case mode.accept != "" || mode.update && len(out) == 0:
		fmt.Fprintf(w, "headercheck: %s written\n", plantsFile)
		return nil, os.WriteFile(name, []byte(ratesText(now)), 0o644) //nolint:gosec // G306: a committed file
	case len(out) == 0:
		out = append(out, plantsFile+": the rates rose or their number changed: run `make header-report`")
	}
	return out, nil
}
