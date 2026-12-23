// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// WordsFile lists the words that judge: beside the name of another project
// they say what it is worth, not what it does. A comment or a page states the
// behaviour of a project, with its lines, and the difference to this module's.
const WordsFile = "script/headercheck/judging.tsv"

// nearWords is how many words may stand between a project and a word that
// judges it.
const nearWords = 5

// wordingKey is the first column of a decision about a sentence with such a
// word, before its hash: the word is said of something else, or is a name.
const wordingKey = "wording:"

// ReadWords reads the list of the module at root: a word, or two, and what to
// do instead, separated by a tab.
func ReadWords(root string) (map[string]bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(WordsFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseWords(string(raw))
}

// ParseWords reads the list from its text.
func ParseWords(text string) (map[string]bool, error) {
	out := map[string]bool{}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 2 || strings.Count(cols[0], " ") > 1 || strings.ReplaceAll(cols[0], " ", "") != squash(cols[0]) || cols[0] == "" || cols[1] == "" || out[cols[0]] {
			return nil, fmt.Errorf("%s:%d: want one word or two in lower case, once, and what to state instead, separated by a tab", WordsFile, i+1)
		}
		out[cols[0]] = true
	}
	return out, nil
}

// projectWords are the names of the projects as single words of a text.
func (p *Projects) projectWords() map[string]bool {
	out := map[string]bool{"chip": true, "sdk": true, "chiptool": true, "connectedhomeip": true}
	for name := range p.licences {
		if !strings.ContainsAny(name, " /") {
			out[squash(name)] = true
		}
	}
	return out
}

// WordingDecided reports whether a row settles a sentence of name.
func (t *Tree) WordingDecided(name string) bool {
	return slices.ContainsFunc(t.decided.rows, func(r decision) bool { return r.path == name && strings.HasPrefix(r.key, wordingKey) })
}

// Judging finds the sentences of name that say a word of the list beside the
// name of a project and that no decision settles.
func (t *Tree) Judging(name string) []string {
	var out []string
	for _, b := range t.files[name].blocks {
		if !containsAny(strings.ToLower(b.Text), t.judging) {
			continue
		}
		for _, sentence := range sentences(plain(b.Text)) {
			if word, project := t.judged(sentence); word != "" && !t.decided.wording(name, sentence) {
				out = append(out, fmt.Sprintf("line %d: %q says %q beside %s: state what the project does, with its lines, or give %s the row %s\t%s%s\t%s\t<what the word is about, with file:lines>",
					b.Line, sentence, word, project, DecidedFile, name, wordingKey, HashWords(Words(sentence)), opening(sentence)))
			}
		}
	}
	return out
}

func (t *Tree) judged(sentence string) (word, project string) {
	last, lastWord := -nearWords-2, -nearWords-2
	fields := strings.Fields(sentence)
	w := ""
	for i, f := range fields {
		before := w
		w = squash(strings.TrimSuffix(strings.TrimRight(f, ".,;:)\"”"), "'s"))
		switch {
		case t.named[w]:
			last = i
		case slices.Contains(t.judging, w), before != "" && slices.Contains(t.judging, before+" "+w):
			lastWord = i
		default:
			continue
		}
		if d := last - lastWord; d <= nearWords+1 && d >= -nearWords-1 {
			return fields[lastWord], fields[last]
		}
	}
	return "", ""
}

// wording reports whether a row settles the sentence.
func (d *Decisions) wording(name, sentence string) bool {
	row := decision{name, wordingKey + HashWords(Words(sentence)), opening(sentence)}
	if !slices.Contains(d.rows, row) {
		return false
	}
	d.use(row)
	return true
}
