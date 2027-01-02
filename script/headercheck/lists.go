// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/headercheck/structure"
)

// This file measures the lists the module's files have in the order of a
// source: the names a file declares, assigns or lists, those it calls, and its
// numbers and strings, each read as one sequence (structure/members.go). A
// list is a run of five members or more, others between them allowed, that
// stand in the same order in a source file, their case and their usual
// prefixes left out. A member weighs the more the fewer files have it, and
// next to nothing where its place is not the source's own: the data model or a
// file of the other project has the two in this order too, or many files of the
// source have (structure/orders.go).
//
// Measured are the module's files of a language structure reads, tests and
// generators included, the generated ones left out. A list in a file that
// carries the notice of the project needs nothing more, and one of a pair
// compared.tsv holds is read. Every other one stands in listsFile with what a
// read of both sides said; one that does not is a finding of `make
// header-check`. A list read as a portion stays open until the file has the
// notice; the number of the open ones only falls (headercheckListsRatchet).

// listBits is the least weight of a list, unreadBits that of one that has to
// be read: the weight of a member moves a little with every file, and a row of
// the record is not to come and go with it.
const (
	listBits   = 19.5
	unreadBits = 20.5
	listNames  = 5 // members that differ
	listSteps  = 3 // steps that are the source's own
)

// listsFile is the record of the lists that were read: path, source, source
// file, verdict, the members as the file has them, and the reason, separated by
// tabs.
const listsFile = "script/headercheck/lists.tsv"

const listsHead = "# path\tsource\tsource file\tverdict\tmembers\treason"

// The verdicts of a read: the order is the source's and free, or it is not.
const (
	portionVerdict = "portion"
	noVerdict      = "none"
)

// carriedList is a list of a file in the order of a source file.
type carriedList struct {
	structure.List
	source fileheader.Source
}

// lines are where a list stands, in the file and in the source file.
func (c *carriedList) lines() (mine, source [2]int32) {
	p := c.Pairs
	return [2]int32{p[0].Mine.Line, p[len(p)-1].Mine.Line}, [2]int32{p[0].Source.Line, p[len(p)-1].Source.Line}
}

func (c *carriedList) members() []string {
	out := make([]string, len(c.Pairs))
	for i := range c.Pairs {
		out[i] = strings.Join(strings.FieldsFunc(c.Pairs[i].Mine.Text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), "_")
	}
	return out
}

func (c *carriedList) String() string {
	mine, source := c.lines()
	return fmt.Sprintf("%s:%d-%d: %d %s in the order of %s %s:%d-%d (%.0f bits): %s", c.Mine, mine[0], mine[1], len(c.Pairs), c.Kind,
		c.source, c.Source, source[0], source[1], c.Bits, strings.Join(c.members(), " "))
}

// row is the row of the record for a list.
func (c *carriedList) row(verdict, reason string) listRow {
	return listRow{c.Mine, c.source.String(), c.Source, verdict, c.members(), reason}
}

// listRow is one row of [listsFile].
type listRow struct {
	path, source, from, verdict string
	members                     []string
	reason                      string
}

// readShare is how many of the members of a list a row has at least that is of
// it: the edges of a list move with the weight of its members.
const readShare = 0.8

// of reports whether the row is of the list. The source file may be another
// one: a source has some lists more than once.
func (r *listRow) of(c *carriedList) bool {
	if r.path != c.Mine || r.source != c.source.String() {
		return false
	}
	have := map[string]int{}
	for _, m := range r.members {
		have[m]++
	}
	n, all := 0, c.members()
	for _, m := range all {
		if have[m] > 0 {
			have[m]--
			n++
		}
	}
	return float64(n) >= readShare*float64(len(all))
}

// listInput is what the lists are measured in: the module's files with their
// text, and those of the sources.
type listInput struct {
	mine, sources []structure.Source
	// source is the project of each of sources, whose names are paths in it.
	source []fileheader.Source
	// noted reports whether a file carries the notice of a project.
	noted func(file string, src fileheader.Source) bool
	// model is the data model.
	model any
	bits  float64
}

// sequences are the members of a file, by their kind.
type sequences = [structure.Kinds][]structure.Member

func readMembers(files []structure.Source) []sequences {
	out := make([]sequences, len(files))
	fileheader.Each(len(files), func(i int) { out[i] = structure.Members(files[i].Name, files[i].Text) })
	return out
}

// carriedLists are the lists of the module's files, the heaviest first, each
// place once per project, and how many of the plants made from the sources are
// found (listPlants).
func (in *listInput) carriedLists() (found []carriedList, rates map[rateKey]rate) {
	members, own := readMembers(in.sources), readMembers(in.mine)
	weights := structure.NewWeights()
	for _, all := range [...][]sequences{own, members} {
		for i := range all {
			weights.Add(&all[i])
		}
	}
	plants := in.plants(members)
	planted := map[string]*listPlant{}
	files := slices.Clone(in.mine)
	for i := range plants {
		planted[plants[i].name] = &plants[i]
		files = append(files, structure.Source{Name: plants[i].name, Text: plants[i].text})
	}
	names := make([]string, len(files))
	for i := range files {
		names[i] = files[i].Name
	}
	finder := structure.NewFinder(names, slices.Concat(own, readMembers(files[len(in.mine):])), weights)
	per := make([][]structure.List, len(in.sources))
	fileheader.Each(len(in.sources), func(i int) {
		per[i] = finder.Find(in.sources[i].Name, &members[i], in.bits, listNames, func(file string) bool {
			if p := planted[file]; p != nil {
				return p.from != i
			}
			return in.noted(file, in.source[i])
		})
	})
	hit := map[string]bool{}
	for _, c := range in.weigh(per, members) {
		if planted[c.Mine] != nil {
			hit[c.Mine] = true
		} else {
			found = append(found, c)
		}
	}
	rates = map[rateKey]rate{}
	for i := range plants {
		p := &plants[i]
		k := rateKey{p.kind, in.source[p.from].String()}
		r := rates[k]
		r.of++
		if hit[p.name] {
			r.found++
		}
		rates[k] = r
	}
	return onePerPlace(found), rates
}

// weigh keeps the lists that weigh enough without the steps that are not the
// source's own. per are the lists by their source file.
func (in *listInput) weigh(per [][]structure.List, members []sequences) []carriedList {
	project := make([]int, len(per))
	for i := range per {
		project[i] = int(in.source[i])
	}
	steps, seen := structure.NewSteps(slices.Concat(per...), project), make([]structure.Seen, len(per))
	fileheader.Each(len(per), func(i int) { seen[i] = steps.Seen(&members[i]) })
	for i := range seen {
		steps.Add(i, seen[i])
	}
	model := structure.NewOrders(in.model)
	var out []carriedList
	for i := range per {
		for j := range per[i] {
			l := &per[i][j]
			if own := steps.Weigh(l, project[i], model); own >= listSteps && l.Bits >= in.bits && structure.Distinct(l.Pairs) >= listNames && !structure.Sorted(l.Pairs) {
				out = append(out, carriedList{*l, in.source[i]})
			}
		}
	}
	return out
}

// onePerPlace keeps the heaviest of the lists that stand in the same lines of a
// file and are of the same project.
func onePerPlace(found []carriedList) []carriedList {
	slices.SortFunc(found, func(a, b carriedList) int {
		return cmp.Or(cmp.Compare(b.Bits, a.Bits), cmp.Compare(a.Mine, b.Mine), cmp.Compare(a.source, b.source), cmp.Compare(a.Source, b.Source),
			cmp.Compare(a.Pairs[0].Source.Line, b.Pairs[0].Source.Line), cmp.Compare(a.Pairs[0].Mine.Line, b.Pairs[0].Mine.Line), cmp.Compare(a.Kind, b.Kind))
	})
	type key struct {
		file   string
		source fileheader.Source
	}
	seen := map[key][][2]int32{}
	return slices.DeleteFunc(found, func(c carriedList) bool {
		at, k := key{c.Mine, c.source}, 0
		mine, _ := c.lines()
		for _, r := range seen[at] {
			if both := min(mine[1], r[1]) - max(mine[0], r[0]) + 1; both > 0 && 2*both >= mine[1]-mine[0]+1 {
				k++
			}
		}
		if k == 0 {
			seen[at] = append(seen[at], mine)
		}
		return k > 0
	})
}

// listPlant is a list of a source file as a file of the module would have
// taken it over.
type listPlant struct {
	kind, name, text string
	from             int // the source file
}

// plantMembers is how many names in a row a plant takes over.
const plantMembers = 8

// listPlants write names in a row into a Go file.
var listPlants = []struct {
	kind string
	make func(names []string) []string
}{
	{"list taken over", slices.Clone[[]string]},
	{"list, two members swapped", func(n []string) []string {
		n = slices.Clone(n)
		n[3], n[4] = n[4], n[3]
		return n
	}},
	{"list, names in another case", func(n []string) []string {
		out := make([]string, len(n))
		for i := range n {
			out[i] = otherCase(n[i])
		}
		return out
	}},
}

// plants are the lists of [plantFiles] files of each project, chosen by the hash
// of their paths among those that declare enough names in a row.
func (in *listInput) plants(members []sequences) []listPlant {
	type chosen struct {
		key   string
		at    int
		names []string
	}
	var per [fileheader.SourceCount][]chosen
	for i := range members {
		if name := in.sources[i].Name; isProduction(name) {
			if names := plantList(members[i][structure.Declared]); names != nil {
				sum := sha256.Sum256([]byte(name))
				per[in.source[i]] = append(per[in.source[i]], chosen{string(sum[:]), i, names})
			}
		}
	}
	var out []listPlant
	for _, list := range per {
		slices.SortFunc(list, func(a, b chosen) int { return cmp.Compare(a.key, b.key) })
		for _, c := range list[:min(len(list), plantFiles)] {
			for k, p := range listPlants {
				text := "package a\n\nvar x = T{\n\t" + strings.Join(p.make(c.names), ": 0,\n\t") + ": 0,\n}\n"
				out = append(out, listPlant{p.kind, fmt.Sprintf("plant/%d/%d.go", c.at, k), text, c.at})
			}
		}
	}
	return out
}

// plantList is the first list of a file with enough names, each of its own on a
// line of its own, that is not in the order of the alphabet.
func plantList(members []structure.Member) []string {
	var names []string
	for i := range members {
		m := &members[i]
		if len(names) > 0 && (m.Line != members[i-1].Line+1 || slices.Contains(names, m.Text)) || !isName(m.Text) {
			names = nil
		}
		if isName(m.Text) {
			names = append(names, m.Text)
		}
		if len(names) == plantMembers {
			if !slices.IsSortedFunc(names, func(a, b string) int { return cmp.Compare(strings.ToLower(a), strings.ToLower(b)) }) {
				return names
			}
			names = nil // the alphabet's order, that of an import
		}
	}
	return nil
}

func isName(s string) bool {
	return s != "" && !unicode.IsDigit(rune(s[0])) && !strings.ContainsFunc(s, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// otherCase writes a name as a constant of C, and one of those as a name of Go.
func otherCase(s string) string {
	if strings.Contains(s, "_") {
		var b strings.Builder
		for part := range strings.SplitSeq(strings.ToLower(s), "_") {
			r, n := utf8.DecodeRuneInString(part)
			if n > 0 {
				b.WriteString(string(unicode.ToUpper(r)) + part[n:])
			}
		}
		return b.String()
	}
	var b strings.Builder
	var before rune
	for _, r := range s {
		if unicode.IsUpper(r) && unicode.IsLower(before) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToUpper(r))
		before = r
	}
	return b.String()
}

// readModel reads the data model.
func readModel(root string) (any, error) {
	raw, err := os.ReadFile(filepath.Join(root, "parity", "schema.json")) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	var model any
	if err := json.Unmarshal(raw, &model); err != nil {
		return nil, fmt.Errorf("parity/schema.json: %w", err)
	}
	return model, nil
}

// lists measures the lists of the module below root in the files of the
// sources.
func (r *reference) lists(root string, names []string, tree *fileheader.Tree) ([]carriedList, map[rateKey]rate, error) {
	in := &listInput{bits: listBits, noted: func(file string, src fileheader.Source) bool { return tree.Verdict(file).Sources()[src] }}
	var err error
	if in.model, err = readModel(root); err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		if !structure.Readable(name) || !tree.Has(name) || tree.Verdict(name).Generated {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: a tracked file
		if err != nil {
			return nil, nil, err
		}
		in.mine = append(in.mine, structure.Source{Name: name, Text: string(raw)})
	}
	for i := range r.files {
		if f := &r.files[i]; !fromModel(f.Name) {
			project, name, _ := strings.Cut(f.Name, "/")
			in.sources = append(in.sources, structure.Source{Name: name, Text: f.Text})
			in.source = append(in.source, r.source[project])
		}
	}
	found, rates := in.carriedLists()
	return found, rates, nil
}

func readLists(root string) ([]listRow, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(listsFile))) //nolint:gosec // G304: a file of the checkout
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // nothing was read: every list is a finding
	}
	if err != nil {
		return nil, err
	}
	return parseLists(string(raw))
}

func parseLists(text string) ([]listRow, error) {
	var out []listRow
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 6 || slices.Contains(c, "") || c[3] != portionVerdict && c[3] != noVerdict {
			return nil, fmt.Errorf("%s:%d: want path, source, source file, %s or %s, members and reason, separated by tabs", listsFile, i+1, portionVerdict, noVerdict)
		}
		out = append(out, listRow{c[0], c[1], c[2], c[3], strings.Fields(c[4]), c[5]})
	}
	return out, nil
}

func listsText(rows []listRow) string {
	lines := make([]string, len(rows))
	for i, r := range rows {
		lines[i] = strings.Join([]string{r.path, r.source, r.from, r.verdict, strings.Join(r.members, " "), r.reason}, "\t")
	}
	slices.Sort(lines)
	return listsHead + "\n" + strings.Join(slices.Compact(lines), "\n") + "\n"
}

// unreadLists are the lists nobody has read, and the rows without a list.
func unreadLists(found []carriedList, rows []listRow, compared []fileheader.ComparedRow) (unread []carriedList, stale []listRow) {
	used := make([]bool, len(rows))
	for i := range found {
		c := &found[i]
		read := slices.ContainsFunc(compared, func(r fileheader.ComparedRow) bool {
			return r.Path == c.Mine && r.Source == c.source && r.File == c.Source
		})
		for k := range rows {
			if rows[k].of(c) {
				used[k], read = true, true
			}
		}
		if !read && c.Bits >= unreadBits {
			unread = append(unread, *c)
		}
	}
	for k := range rows {
		if !used[k] {
			stale = append(stale, rows[k])
		}
	}
	return unread, stale
}

// standsIn reports whether the row's file still has its members in their order.
// Whether a list is measured depends on how common its names are in the whole
// module, so a row that was read stays while its text does: else a change
// elsewhere would take it out, and the next one ask for it again.
func (r listRow) standsIn(root string) bool {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(r.path))) //nolint:gosec // G304: a file the record names
	if err != nil {
		return false
	}
	text := string(raw)
	for _, m := range r.members {
		_, rest, ok := strings.Cut(text, m)
		if !ok {
			return false
		}
		text = rest
	}
	return true
}

// holdLists holds the lists to the record: every one is read, and every row has
// its list, or its names in their order at least ([listRow.standsIn]). An update drops the rows whose list is gone, and with a reason it
// takes the unread ones as no portion.
func holdLists(w *bytes.Buffer, root string, found []carriedList, compared []fileheader.ComparedRow, mode overlapMode) ([]string, error) {
	rows, err := readLists(root)
	if err != nil {
		return nil, err
	}
	unread, stale := unreadLists(found, rows, compared)
	stale = slices.DeleteFunc(stale, func(r listRow) bool { return r.standsIn(root) })
	var out []string
	if mode.writes() {
		dropped := len(stale)
		rows = slices.DeleteFunc(rows, func(r listRow) bool {
			return slices.ContainsFunc(stale, func(s listRow) bool {
				return s.path == r.path && slices.Equal(s.members, r.members) && s.source == r.source
			})
		})
		stale = nil
		if mode.accept != "" {
			for i := range unread {
				fmt.Fprintf(w, "headercheck: taken as no portion: %s\n", &unread[i])
				rows = append(rows, unread[i].row(noVerdict, mode.accept))
			}
			dropped, unread = dropped+len(unread), nil
		}
		if dropped > 0 {
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(listsFile)), []byte(listsText(rows)), 0o644); err != nil { //nolint:gosec // G306: a committed file
				return nil, err
			}
			fmt.Fprintf(w, "headercheck: %s written\n", listsFile)
		}
	}
	for i := range unread {
		out = append(out, fmt.Sprintf("nobody has read this list: %s: compare the two and add a row to %s, or give the file the notice", &unread[i], listsFile))
	}
	for _, r := range stale {
		out = append(out, fmt.Sprintf("%s: %s has no list of %s %s any more: run `make header-report`", listsFile, r.path, r.source, r.from))
	}
	portions := 0
	for _, r := range rows {
		if r.verdict == portionVerdict {
			portions++
		}
	}
	fmt.Fprintf(w, "headercheck: %d lists stand in the order of a source whose notice the file has not, %d of them portions\n", len(found), portions)
	return out, nil
}

// fromModel reports whether the lists of a source file are the protocol's: the
// data model, what is generated from it, and the steps of certification cases.
func fromModel(name string) bool {
	for _, part := range [...]string{
		"packages/model/src/standard/", "packages/types/src/clusters/", "third_party/", "python/matter/clusters/Objects.py",
		"src/python_testing/", "python/matter/clusters/", "src/controller/python/tests/", "packages/model/test/", "packages/testing/src/chip/", "support/models/", "src/app/tests/suites/", "src/app/zap_cluster_list",
	} {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
}
