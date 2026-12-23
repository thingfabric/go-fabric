// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// This file measures what the runs of spectext.go miss: an obligation of the
// specification told again with its own words in another order, shortened, or
// with some of them replaced. A text is parted into clauses, and a clause has
// as its score the share of its content words that stand close together in one
// sentence of the specification that obliges, their order aside.
//
// The score is high for three reasons: the clause is that sentence, it names
// what the specification defines (fields, enum values, clusters), or it is
// about so little that some sentence of so long a text has its words. Only a
// reader tells them apart, and of a hundred clauses one or two are the first
// kind. So this is no gate: `make spectext-sense` lists what nobody read, before
// a release and at a pin lift.

// senseFile lists the clauses of [senseBound] and more that somebody read and
// left: the file it was read in and the hash of its content words, separated by
// a tab. A row holds for the clause wherever it stands.
const senseFile = "script/headercheck/specread.tsv"

const (
	// senseBound is the least score that is listed.
	senseBound = 0.6
	// senseShare is the least share of its content words a clause has in the
	// sentence, close together or not.
	senseShare = 0.6
	// senseWords is the least number of content words a clause has to be
	// measured. Fewer are in some sentence nearly always.
	senseWords = 5
	// senseShared is the number of shared words from which on their share
	// counts in full.
	senseShared = 4
	// senseLikeness weighs how much of the sentence's words the clause has.
	senseLikeness = 0.2
	// senseWindow is how far apart the shared words may stand in the
	// sentence, in content words for each of the clause. A sentence of the
	// specification can be a paragraph.
	senseWindow = 2
)

// noContent are the words that say nothing of what a sentence is about.
var noContent = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(`a an the of to in on for and or is are be it its this that with by as at from which when if then than
		not no shall must should may can will each any all such one into their there these those was were been has have had does do but so also
		only other where while per via between within without upon after before over under`) {
		out[w] = true
	}
	return out
}()

var (
	contentWord = regexp.MustCompile(`[a-z][a-z0-9]+`)
	// clauseEnd parts a text into clauses.
	clauseEnd = regexp.MustCompile(`[.:;!?]\s+|\s[—–]\s|[()|]|\\n`)
	commas    = regexp.MustCompile(`,\s+`)
	// sentenceEnd parts a paragraph of the specification into sentences.
	sentenceEnd = regexp.MustCompile(`[.:;]\s+`)
	softHyphen  = regexp.MustCompile("\u00ad\\s*")
	obliges     = regexp.MustCompile(`(?i)\b(?:shall|must|should|may)\b`)
	// codeName is a path, a file or a name in code: no word of a sentence.
	codeName = regexp.MustCompile(`\S*(?:\w/\w+/|\w_\w|\w\.(?:go|md|ts|cpp|h|json|tsv|yaml|py)\b|=)\S*`)
)

// contentWords are the content words of a text in their order, without their
// endings.
func contentWords(text string) []string {
	var out []string
	for _, w := range contentWord.FindAllString(strings.ToLower(text), -1) {
		if len(w) < 3 || noContent[w] {
			continue
		}
		for _, end := range []string{"ing", "ed", "es", "s"} {
			if strings.HasSuffix(w, end) && len(w)-len(end) >= 4 {
				w = w[:len(w)-len(end)]
				break
			}
		}
		out = append(out, w)
	}
	return out
}

// senseIndex finds the sentences of the specification by their content words.
type senseIndex struct {
	sentences []senseSentence
	// at are the sentences a word stands in, by its number.
	at  map[string]int32
	ins [][]int32
}

// senseSentence is where a sentence stands, and the numbers of its content
// words in their order.
type senseSentence struct {
	title, number string
	words         []int32
}

func newSenseIndex() *senseIndex { return &senseIndex{at: map[string]int32{}} }

func (x *senseIndex) add(title, number, text string) {
	words := contentWords(text)
	if len(words) < senseShared || !obliges.MatchString(text) {
		return
	}
	n := int32(len(x.sentences)) //nolint:gosec // G115: a count of sentences
	s := senseSentence{title: title, number: number}
	for _, w := range words {
		id, ok := x.at[w]
		if !ok {
			id = int32(len(x.ins)) //nolint:gosec // G115: a count of words
			x.at[w], x.ins = id, append(x.ins, nil)
		}
		if !slices.Contains(s.words, id) {
			x.ins[id] = append(x.ins[id], n)
		}
		s.words = append(s.words, id)
	}
	x.sentences = append(x.sentences, s)
}

// addDocument adds the sentences of a document's text.
func (x *senseIndex) addDocument(title, raw string) {
	number := "front matter"
	var paragraph []string
	end := func() {
		for _, s := range sentenceEnd.Split(strings.Join(paragraph, " "), -1) {
			x.add(title, number, s)
		}
		paragraph = paragraph[:0]
	}
	for line := range strings.Lines(softHyphen.ReplaceAllString(raw, "")) {
		line = strings.TrimSpace(line)
		if line == "" || leaders.MatchString(line) {
			end()
			continue
		}
		if m := heading.FindStringSubmatch(line); m != nil {
			end()
			number = "§" + m[1]
		}
		paragraph = append(paragraph, line)
	}
	end()
}

// senseClause is a clause with its score and the place of the sentence it has
// it from. It holds none of that one's words.
type senseClause struct {
	line          int
	score         float64
	hash          string
	title, number string
}

// score finds the sentence that has the most of the clause's words; at is -1
// for none. shared is a buffer of a count for each sentence, all 0.
func (x *senseIndex) score(words []string, shared []int32) (best float64, at int) {
	clause := map[int32]bool{}
	all := map[string]bool{}
	var seen []int32
	for _, w := range words {
		if all[w] {
			continue
		}
		all[w] = true
		id, ok := x.at[w]
		if !ok {
			continue
		}
		clause[id] = true
		for _, n := range x.ins[id] {
			if shared[n] == 0 {
				seen = append(seen, n)
			}
			shared[n]++
		}
	}
	at = -1
	for _, n := range seen {
		c := float64(shared[n])
		shared[n] = 0
		if c/float64(len(all)) < senseShare {
			continue
		}
		if s := x.sentences[n].closest(clause, len(all)); s > best {
			best, at = s, int(n)
		}
	}
	return best, at
}

// closest is the score of a clause of size content words, those the index
// knows in clause, for the stretch of the sentence that has the most of them.
func (s senseSentence) closest(clause map[int32]bool, size int) (best float64) {
	for i, first := range s.words {
		if !clause[first] {
			continue
		}
		hit, passed := map[int32]bool{}, map[int32]bool{}
		for _, w := range s.words[i:min(len(s.words), i+senseWindow*size)] {
			passed[w] = true
			if !clause[w] {
				continue
			}
			hit[w] = true
			c := float64(len(hit))
			best = max(best, c/float64(size)*min(1, c/senseShared)+senseLikeness*c/(float64(size+len(passed))-c))
		}
	}
	return best
}

// clauses are the clauses of texts with a score of bound and more: what stands
// between two marks, or its parts between commas where one of them scores
// higher. An obligation can be one part of a sentence, and a list all of it.
func (x *senseIndex) clauses(texts []fileheader.Block, bound float64) []senseClause {
	var out []senseClause
	shared := make([]int32, len(x.sentences))
	for _, b := range texts {
		measure := func(clause string) senseClause {
			words := contentWords(clause)
			if len(words) < senseWords {
				return senseClause{}
			}
			s, n := x.score(words, shared)
			if n < 0 {
				return senseClause{}
			}
			return senseClause{b.Line, s, fileheader.HashWords(words), x.sentences[n].title, x.sentences[n].number}
		}
		for _, c := range clauseEnd.Split(codeName.ReplaceAllString(fileheader.WithoutReferences(b.Text), " "), -1) {
			found := []senseClause{measure(c)}
			if parts := commas.Split(c, -1); len(parts) > 1 {
				some := make([]senseClause, len(parts))
				higher := false
				for i, p := range parts {
					some[i] = measure(p)
					higher = higher || some[i].score > found[0].score
				}
				if higher {
					found = some
				}
			}
			for _, f := range found {
				if f.score >= bound {
					out = append(out, f)
				}
			}
		}
	}
	return out
}

// senseRead are the hashes of [senseFile], each with the file of its row.
func senseRead(root string) (map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(senseFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 2 || slices.Contains(cols, "") {
			return nil, fmt.Errorf("%s:%d: want file and hash, separated by a tab", senseFile, i+1)
		}
		out[cols[1]] = cols[0]
	}
	return out, nil
}

// placed is a clause with the file it stands in.
type placed struct {
	senseClause
	name string
}

// runSense lists the clauses of the tracked text nobody read, the highest score
// first. It is no gate: nearly every one is harmless, and a reader has to have
// the specification. With write the list counts as read: it goes into the
// record, and what no text has any more goes out of it.
func runSense(w *bytes.Buffer, root, dir string, write bool) error {
	docs, err := readDocuments(dir)
	if err != nil {
		return err
	}
	x := newSenseIndex()
	for _, d := range docs {
		x.addDocument(d.title, d.text)
	}
	names, err := fileheader.Tracked(root)
	if err != nil {
		return err
	}
	tree, err := fileheader.ReadTracked(root, names)
	if err != nil {
		return err
	}
	kept, err := fileheader.ReadUnchecked(root, fileheader.HeaderCheck)
	if err != nil {
		return err
	}
	known, err := senseRead(root)
	if err != nil {
		return err
	}
	all, errs := make([][]senseClause, len(names)), make([]error, len(names))
	fileheader.Each(len(names), func(i int) {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(names[i]))) //nolint:gosec // G304: a tracked file
		if err != nil {
			errs[i] = err
			return
		}
		texts, ok, err := textOf(tree, kept, names[i], raw)
		if errs[i] = err; ok && err == nil {
			all[i] = x.clauses(texts, senseBound)
		}
	})
	if err := cmpErr(errs); err != nil {
		return err
	}
	now := map[string]string{}
	var fresh []placed
	for i, clauses := range all {
		for _, c := range clauses {
			if _, ok := now[c.hash]; ok {
				continue
			}
			now[c.hash] = cmp.Or(known[c.hash], names[i])
			if known[c.hash] == "" {
				fresh = append(fresh, placed{c, names[i]})
			}
		}
	}
	slices.SortStableFunc(fresh, func(a, b placed) int { return cmp.Compare(b.score, a.score) })
	for _, c := range fresh {
		fmt.Fprintf(w, "%.2f %s:%d: %s, %s (%s)\n", c.score, c.name, c.line, c.title, c.number, c.hash)
	}
	fmt.Fprintf(w, "spectext-sense: %d clauses with a score of %.1f and more, %d not read\n", len(now), senseBound, len(fresh))
	if !write {
		return nil
	}
	rows := make([]string, 0, len(now))
	for h, name := range now {
		rows = append(rows, name+"\t"+h+"\n")
	}
	slices.Sort(rows)
	text := "# file it was read in\thash of the clause's content words\n" + strings.Join(rows, "")
	return os.WriteFile(filepath.Join(root, filepath.FromSlash(senseFile)), []byte(text), 0o644) //nolint:gosec // G306: a committed file
}

// quoted is a text in quotation marks, namedRFC the name of one a text can be
// quoted from.
var (
	quoted   = regexp.MustCompile("(?s)[\"“„][^\"“”„]*[\"”“]")
	namedRFC = regexp.MustCompile(`\bRFC \d+`)
	capital  = regexp.MustCompile(`\b(?:SHALL|MUST|SHOULD|MAY)\b`)
)

// inLowerCase is what to do with a keyword in capitals.
const inLowerCase = "a rule of this module is in lower case, and what the specification asks in own words with its section"

// capitals are the lines of the texts that have a keyword of an obligation in
// capitals. They are the specifications' way to write: this module's rules are
// in lower case, and what a specification asks stands in the module's own words
// with the section. A sentence of an RFC the text names may be quoted.
func capitals(texts []fileheader.Block) []int {
	var out []int
	for _, b := range texts {
		text := b.Text
		if namedRFC.MatchString(text) {
			text = quoted.ReplaceAllString(text, " ")
		}
		if capital.MatchString(text) {
			out = append(out, b.Line)
		}
	}
	return out
}
