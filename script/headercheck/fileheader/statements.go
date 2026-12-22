// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// This file reads what a comment says about where the code comes from. A
// sentence with a verb of taking over ([takeover]) and a source is one of
// three: a statement that selects the file (stated), a denial, or a row of
// [DecidedFile], where somebody read it and wrote down why the file has no
// portion. Anything else is a finding, unless the file names the source
// already: an undecided sentence never passes.

// The parts of a statement. The text is read without backticks.
const (
	// takenNoun and takenVerb are followed by a preposition, activeVerb by
	// its object.
	takenOver  = `(?:ports?|ported|porting|translat(?:ed|ions?)|adapt(?:ed|ations?)|cop(?:y|ied|ies)|derived|transcri(?:bed|ptions?)|transliterat(?:ed|ions?)|modell?ed)`
	activeVerb = `(?:ports|porting|translates|adapts|copies|transcribes|transliterates)`
	// manner stands between a verb and its preposition.
	manner = `(?:,? (?:by meaning|by hand|1:1|one to one|verbatim|directly|closely|largely|mostly|partly|parts|portions|line (?:by|for) line|function (?:by|for) function|rule (?:by|for) rule|case by case|value for value),?){0,3}`

	tsFile   = `[\w./-]*\w\.tsx?\b`
	chipFile = `[\w./-]*\w\.(?:cpp|hpp|h|mm)\b`

	matterJSName = `matter\.js\b|@matter/[\w-]+|(?:packages|support)/|` + tsFile
	chipName     = `connectedhomeip\b|chip's\b|chip SDK\b|(?:src|examples)/` + chipFile + `|` + chipFile
	serverName   = `matterjs-server\b|packages/ws-(?:controller|client)/`
)

func statement(source string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(?:` +
		takenOver + manner + ` (?:of|from) |` +
		`(?:translated|adapted|transcribed|modell?ed)` + manner + ` (?:after|on|upon) |` +
		activeVerb + ` (?:(?:[\w-]+ ){1,6}(?:of|from) )?` +
		`)(?:the )?(?:` + source + `)`)
}

var (
	statements = [SourceCount]*regexp.Regexp{
		MatterJS:       statement(matterJSName),
		CHIP:           statement(chipName),
		MatterJSServer: statement(serverName),
		// A table matter.js takes from there is named by its origin too.
		ZigbeeConverters: regexp.MustCompile(`(?i)\bfrom zigbee-herdsman-converters\b`),
		AioESPHomeAPI:    statement(`aioesphomeapi\b`),
	}

	// mentions find a source by its name or a file of it.
	mentions = [SourceCount]*regexp.Regexp{
		MatterJS:         regexp.MustCompile(`(?i)\bmatter\.js\b|@matter/\w|\b(?:packages|support)/\w|\w\.tsx?\b`),
		CHIP:             regexp.MustCompile(`(?i)\bconnectedhomeip\b|\bchip\b|\w\.(?:cpp|hpp|mm|h)\b`),
		MatterJSServer:   regexp.MustCompile(`(?i)\bmatterjs-server\b`),
		ZigbeeConverters: regexp.MustCompile(`(?i)\bzigbee-herdsman-converters\b`),
		AioESPHomeAPI:    regexp.MustCompile(`(?i)\baioesphomeapi\b`),
	}

	// takeover is a verb of taking over. The words with another common
	// meaning (a port, a copy, takes) count with a preposition near them.
	takeover = regexp.MustCompile(`(?i)\b(?:ported|porting|adapted|translated|transcribed|transliterated|modell?ed|copied|ports the)\b|` +
		`\b(?:ports?|cop(?:y|ies)|translations?|adaptations?|transcriptions?|derived|taken)(?: [\w-]+){0,3} (?:of|from|after|on)\b`)

	// denial is the end of the text before a statement that denies it, up
	// to four words before it in the same clause.
	denial = regexp.MustCompile(`(?i)(?:\b(?:not|no|never|nor|neither|than|instead of)|n't)((?: [\w'-]+){0,4}) ?$`)
	// restriction makes a denial none: "not only a port of".
	restriction = regexp.MustCompile(`(?i)^ (?:only|just|merely|simply)\b`)
)

// Test files of the sources, as a comment names them.
var (
	tsTest   = regexp.MustCompile(`(?:packages|support)/[\w.-]+/test/[^\s)]*\.ts\b|\w+Test\.ts\b|[\w.-]+\.test\.ts\b`)
	chipTest = regexp.MustCompile(`\bTest\w+\.cpp\b`)

	// notPorted before a named test file says that the file, or the case
	// named, is not ported.
	notPorted = regexp.MustCompile(`(?i)\bnot (?:a port|ported)\b`)

	sentenceEnd = regexp.MustCompile(`[.!?] `)
	// sourcePath is a path or a file of a TypeScript source.
	sourcePath = regexp.MustCompile(`(?:packages|support)/[\w./-]*[\w/]|` + tsFile)
	chipPath   = regexp.MustCompile(chipFile)
)

func denied(before string) bool {
	at := denial.FindStringSubmatchIndex(before)
	return len(at) == 4 && !restriction.MatchString(before[at[2]:at[3]])
}

// sentences splits a text at the ends of its sentences.
func sentences(text string) []string {
	var out []string
	from := 0
	for _, m := range sentenceEnd.FindAllStringIndex(text, -1) {
		out = append(out, text[from:m[0]+1])
		from = m[1]
	}
	return append(out, text[from:])
}

func plain(text string) string { return strings.ReplaceAll(text, "`", "") }

// stated are the sources text states a port of, with the files and
// directories the sentence of the statement names.
func (t *Tree) stated(text string) origins {
	var out origins
	for _, sentence := range sentences(plain(text)) {
		o, _ := t.statedIn(sentence)
		for s, files := range o {
			out[s] = append(out[s], files...)
		}
	}
	return out
}

// statedIn reads one sentence; classified is set when it states or denies.
func (t *Tree) statedIn(sentence string) (out origins, classified bool) {
	for s, re := range statements {
		for _, m := range re.FindAllStringIndex(sentence, -1) {
			classified = true
			if denied(sentence[:m[0]]) {
				continue
			}
			rest := sentence[m[0]:]
			src := Source(s) //nolint:gosec // G115: an index of the array of sources
			if src == MatterJS && t.ofServer(rest[:m[1]-m[0]], rest) {
				src = MatterJSServer
			}
			if src == CHIP {
				out[CHIP] = append(out[CHIP], "")
				for _, f := range chipPath.FindAllString(rest, -1) {
					if strings.Contains(f, "/") || chipTest.MatchString(f) { // no abbreviation
						out[CHIP] = append(out[CHIP], f)
					}
				}
				continue
			}
			out[src] = append(out[src], statedFiles(rest)...)
		}
	}
	return out, classified
}

// ofServer reports whether a statement that ends in a TypeScript path is
// one of matterjs-server, whose paths and file names look like matter.js's.
func (t *Tree) ofServer(statement, sentence string) bool {
	if strings.Contains(strings.ToLower(statement), "matter.js") {
		return false
	}
	return strings.Contains(sentence, "matterjs-server") || strings.Contains(sentence, "packages/ws-") ||
		slices.ContainsFunc(sourcePath.FindAllString(sentence, 1), func(f string) bool { return t.serverTests[path.Base(f)] })
}

func statedFiles(sentence string) []string {
	files := sourcePath.FindAllString(sentence, -1)
	if len(files) == 0 {
		return []string{""}
	}
	for i, f := range files {
		if ext := path.Ext(f); ext != ".ts" && ext != ".tsx" {
			files[i] = strings.TrimSuffix(f, "/") + "/"
		}
	}
	return files
}

// namedTests are the test files of the sources text names. A text that
// names another file beside a test file of matter.js stands for the usual
// notice as well.
func (t *Tree) namedTests(text string) origins {
	var out origins
	text = plain(text)
	for _, m := range tsTest.FindAllStringIndex(text, -1) {
		if deniedInSentence(text[:m[0]]) {
			continue
		}
		name := text[m[0]:m[1]]
		s := MatterJS
		if strings.HasPrefix(name, "packages/ws-") || t.serverTests[path.Base(name)] {
			s = MatterJSServer
		}
		out[s] = append(out[s], name)
	}
	if len(out[MatterJS]) > 0 && slices.ContainsFunc(sourcePath.FindAllString(text, -1), func(f string) bool { return !tsTest.MatchString(f) }) {
		out[MatterJS] = append(out[MatterJS], "")
	}
	for _, m := range chipTest.FindAllStringIndex(text, -1) {
		if !deniedInSentence(text[:m[0]]) {
			out[CHIP] = append(out[CHIP], text[m[0]:m[1]])
		}
	}
	return out
}

// deniedInSentence reports whether the sentence before ends in says that
// what it goes on to name is not ported.
func deniedInSentence(before string) bool {
	if ends := sentenceEnd.FindAllStringIndex(before, -1); len(ends) > 0 {
		before = before[ends[len(ends)-1][1]:]
	}
	return notPorted.MatchString(before)
}

// DecidedFile lists the sentences with a verb of taking over and a source
// that somebody read and found to state no portion: path, the sentence's
// hash and the reason, separated by tabs. A row holds for its words only.
const DecidedFile = "script/headercheck/decided.tsv"

type decision struct{ path, hash string }

// Decisions is the read [DecidedFile].
type Decisions struct {
	rows []decision
	used map[decision]bool
}

// ReadDecisions reads the list of the module at root.
func ReadDecisions(root string) (*Decisions, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(DecidedFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseDecisions(string(raw))
}

// ParseDecisions reads the list from its text.
func ParseDecisions(text string) (*Decisions, error) {
	d := &Decisions{used: map[decision]bool{}}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 || cols[0] == "" || cols[1] == "" || strings.TrimSpace(cols[2]) == "" {
			return nil, fmt.Errorf("%s:%d: want path, hash and reason, separated by tabs", DecidedFile, i+1)
		}
		d.rows = append(d.rows, decision{cols[0], cols[1]})
	}
	return d, nil
}

func (d *Decisions) has(name, sentence string) bool {
	row := decision{name, HashWords(Words(sentence))}
	if !slices.Contains(d.rows, row) {
		return false
	}
	d.used[row] = true
	return true
}

// unused are the rows no sentence of a file read needed.
func (d *Decisions) unused() []string {
	var out []string
	for _, r := range d.rows {
		if !d.used[r] {
			out = append(out, fmt.Sprintf("%s: the row %s %s decides no sentence", DecidedFile, r.path, r.hash))
		}
	}
	return out
}

// undecided finds the sentences that name a source beside a verb of taking
// over and that nothing decides.
func (t *Tree) undecided(name string) string {
	f := t.files[name]
	have := t.Verdict(name).Sources()
	var found []string
	for _, b := range f.blocks {
		for _, sentence := range sentences(plain(b.Text)) {
			if !takeover.MatchString(sentence) {
				continue
			}
			named, attributed := false, false
			for s, re := range mentions {
				if re.MatchString(sentence) {
					named, attributed = true, attributed || have[s]
				}
			}
			if !named || attributed {
				continue
			}
			if _, classified := t.statedIn(sentence); classified || t.decided.has(name, sentence) {
				continue
			}
			found = append(found, fmt.Sprintf("line %d: %q names a source beside a verb of taking over, and nothing decides it: state the port, "+
				"say it in other words, or give %s the row %s\t%s\t<reason>", b.Line, sentence, DecidedFile, name, HashWords(Words(sentence))))
		}
	}
	return strings.Join(found, "; ")
}

// Words are the words of a comment, in lower case. White space, a slash, a
// hyphen and a dash end a word; other punctuation is dropped from it, so a
// name or a version stays one word.
func Words(text string) []string {
	out := make([]string, 0, len(text)/6)
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("/-–—", r) }) {
		w := strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, f)
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}

// HashWords is the hash of words, for a list that names a text without
// repeating it.
func HashWords(words []string) string {
	sum := sha256.Sum256([]byte(strings.Join(words, " ")))
	return hex.EncodeToString(sum[:8])
}
