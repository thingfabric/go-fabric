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
	"sync"
	"unicode"
)

// This file reads what a comment says about where the code comes from. A
// sentence with a verb of taking over ([takeover]) and a source is one of
// three: a statement that selects the file (stated), a denial, or a row of
// [DecidedFile], where somebody read the source and wrote down why the file
// has no portion. Anything else is a finding, unless the file names every
// source of the sentence already: an undecided sentence never passes.

// The parts of a statement. The text is read without backticks.
const (
	// takenNoun and takenVerb are followed by a preposition, activeVerb by
	// its object.
	takenOver = `(?:ports?|ported|porting|translat(?:ed|ions?)|adapt(?:ed|ations?)|cop(?:y|ied|ies)|copy-pasted|derived|transcri(?:bed|ptions?)|transliterat(?:ed|ions?)|modell?ed|` +
		`lifted|borrowed|transferred|recreated|forked?|rewritten|converted|clones?|cloned|re-?implementations?|(?:go|golang) (?:versions?|equivalents?))`
	activeVerb = `(?:ports|porting|translates|adapts|copies|transcribes|transliterates)`
	// manner stands between a verb and its preposition.
	manner = `(?:,? (?:by meaning|by hand|1:1|one to one|verbatim|directly|closely|largely|mostly|partly|parts|portions|line (?:by|for) line|function (?:by|for) function|rule (?:by|for) rule|case by case|value for value),?){0,3}`

	tsFile   = `[\w./-]*\w\.tsx?\b`
	chipFile = `[\w./-]*\w\.(?:cpp|hpp|h|mm)\b`

	matterJSName = `matter[. _]js\b|matter-?js(?:[^\w/-]|$)|@matter/[\w-]+|(?:packages|support)/|` + tsFile
	chipName     = `connectedhomeip\b|chip's\b|(?:chip|CHIP|Matter) SDK\b|SDK\b|(?:src|examples)/` + chipFile + `|` + chipFile
	serverName   = `matterjs-server\b|packages/(?:ws-controller|ws-client|custom-clusters)/`
)

func statement(source string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(?:` +
		takenOver + manner + ` (?:of|from) |` +
		`(?:translated|adapted|transcribed|modell?ed|based)` + manner + ` (?:after|on|upon) |` +
		activeVerb + ` (?:(?:[\w-]+ ){1,6}(?:of|from) )?` +
		`)(?:the )?(?:` + source + `)`)
}

var (
	statements = [SourceCount]*regexp.Regexp{
		MatterJS:       statement(matterJSName),
		CHIP:           statement(chipName),
		MatterJSServer: statement(serverName),
		// What matter.js takes from the two is named by its origin too.
		ZigbeeConverters: regexp.MustCompile(`(?i)\bfrom zigbee-herdsman-converters\b`),
		CIERGBConverter:  regexp.MustCompile(`(?i)\bfrom cie-rgb-converter\b`),
		AioESPHomeAPI:    statement(`aioesphomeapi\b`),
		Zeroconf:         regexp.MustCompile(`(?i)\bfrom grandcat/zeroconf\b`),
	}

	// mentions find a source by its name or a file of it.
	mentions = [SourceCount]*regexp.Regexp{
		MatterJS:         regexp.MustCompile(`(?i)\bmatter[. _]js\b|\bmatter-?js(?:[^\w/-]|$)|@matter/\w|\b(?:packages|support)/\w|\w\.tsx?\b`),
		CHIP:             regexp.MustCompile(`(?i)\bconnectedhomeip\b|\bchip\b|\bthe SDK\b|\w\.(?:cpp|hpp|mm|h)\b`),
		MatterJSServer:   regexp.MustCompile(`(?i)\bmatterjs-server\b`),
		ZigbeeConverters: regexp.MustCompile(`(?i)\bzigbee-herdsman-converters\b`),
		CIERGBConverter:  regexp.MustCompile(`(?i)\bcie-rgb-converter\b`),
		AioESPHomeAPI:    regexp.MustCompile(`(?i)\baioesphomeapi\b`),
		Zeroconf:         regexp.MustCompile(`(?i)\bgrandcat/zeroconf\b`),
	}

	// takeover is a verb of taking over. The words with another common
	// meaning (a port, a copy, takes) count with a preposition near them;
	// those that rarely are about code (lifted, based on) only as a statement.
	takeover = regexp.MustCompile(`(?i)\b(?:ported|porting|adapted|translated|transcribed|transliterated|modell?ed|copied|copy-pasted|ports the|re-?implementations? of|(?:is|as) an? port|taken over|same code as|code (?:comes|is) from|(?:go|golang) (?:version|equivalent)s? of|(?:follow|reproduce)(?:s|ed|d|ing)? .*(?:line|step|statement|function) (?:by|for) (?:line|step|statement|function))\b|` +
		`\b(?:ports?|cop(?:y|ies)|translations?|adaptations?|transcriptions?|derived|recreated|taken)(?: [\w-]+){0,3} (?:of|from|after|on)\b|` +
		`\w\.(?:tsx?|cpp|hpp|h|mm)(?::[\d,-]+)?\)?,? verbatim\b`)

	// tsPath is a path of matter.js, whose names hold "chip".
	tsPath = regexp.MustCompile(`(?:packages|support)/[\w./-]*|[\w./-]*\w\.tsx?\b`)

	// denial is the end of the text before a statement that denies it: the
	// verb itself is negated, with nothing but these words between.
	denial = regexp.MustCompile(`(?i)(?:\b(?:not|no|never|nor|neither|than|instead of)|n't)` +
		`(?: (?:an?|the|any|one|is|are|was|were|been|be|being|has|have|yet|just|direct(?:ly)?|literal(?:ly)?|exact|verbatim|full|complete|line-by-line|word-for-word|go|further|itself|single|lines?|here|of it))* ?$`)
)

// The patterns are read over every comment of the tree, and nearly every
// sentence holds neither a source nor a verb: these literals, in lower case,
// are looked for first. A sentence without one of them matches no pattern.
var (
	verbHints = []string{
		"port", "transl", "adapt", "cop", "deriv", "transcri", "model", "lifted", "borrowed", "rewritten", "converted", "clone",
		"implementation", "version", "based", "taken", "follow", "transferred", "recreate", "fork", "reproduc", "equivalent", "verbatim", "code",
	}

	sourceHints = [SourceCount][]string{
		MatterJS:         {"matter.js", "matterjs", "matter js", "matter_js", "matter-js", "@matter/", "packages/", "support/", ".ts"},
		CHIP:             {"connectedhomeip", "chip", "sdk", ".cpp", ".hpp", ".h", ".mm"},
		MatterJSServer:   {"matterjs-server", "packages/ws-", "packages/custom-clusters/"},
		ZigbeeConverters: {"zigbee-herdsman-converters"},
		CIERGBConverter:  {"cie-rgb-converter"},
		AioESPHomeAPI:    {"aioesphomeapi"},
		Zeroconf:         {"grandcat/zeroconf"},
	}
)

func containsAny(text string, hints []string) bool {
	return slices.ContainsFunc(hints, func(h string) bool { return strings.Contains(text, h) })
}

// Test files of the sources, as a comment names them.
var (
	tsTest   = regexp.MustCompile(`(?:packages|support)/[\w.-]+/test/[^\s)]*\.ts\b|\w+Test\.ts\b|[\w.-]+\.test\.ts\b`)
	chipTest = regexp.MustCompile(`\bTest\w+\.cpp\b`)

	// notPorted before a named test file says that the file, or the case
	// named, is not ported.
	notPorted = regexp.MustCompile(`(?i)\bnot (?:a port|ported)\b`)

	// noEnd is the end of a text at a point that ends no sentence.
	noEnd = regexp.MustCompile(`(?i)\b(?:i\.e|e\.g|cf|vs|resp)\.$`)
	// sourceNote opens a sentence that states where the one before it is from.
	sourceNote = regexp.MustCompile(`(?i)^(?:source|origin|from):`)
	// sourcePath is a path or a file of a TypeScript source.
	sourcePath = regexp.MustCompile(`(?:packages|support)/[\w./-]*[\w/]|` + tsFile)
	chipPath   = regexp.MustCompile(chipFile)
)

func denied(before string) bool { return denial.MatchString(before) }

// sentences splits a text at the ends of its sentences; one that only names
// the source of the one before it stays with that.
func sentences(text string) []string {
	var out []string
	from := 0
	for i := 1; i < len(text); i++ {
		if text[i] != ' ' || text[i-1] != '.' && text[i-1] != '!' && text[i-1] != '?' {
			continue
		}
		if noEnd.MatchString(text[max(from, i-6):i]) || sourceNote.MatchString(text[i+1:]) {
			continue
		}
		out = append(out, text[from:i])
		from = i + 1
	}
	return append(out, text[from:])
}

func plain(text string) string { return strings.ReplaceAll(text, "`", "") }

// namesOrigin reports that text names a project whose content came by way of
// matter.js.
func namesOrigin(text string) bool {
	return containsAny(text, sourceHints[ZigbeeConverters]) || containsAny(text, sourceHints[CIERGBConverter])
}

// stated are the sources text states a port of, with the files and
// directories the sentence of the statement names.
func (t *Tree) stated(text string) origins {
	var out origins
	if lower := strings.ToLower(text); !containsAny(lower, verbHints) && !namesOrigin(lower) {
		return out
	}
	for _, sentence := range sentences(plain(text)) {
		o, _ := t.statedIn(sentence)
		for s, files := range o {
			out[s] = append(out[s], files...)
		}
	}
	return out
}

// statedIn reads one sentence; classified are the sources it states or
// denies.
func (t *Tree) statedIn(sentence string) (out origins, classified Sources) {
	lower := strings.ToLower(sentence)
	if !containsAny(lower, verbHints) && !namesOrigin(lower) {
		return out, classified
	}
	for s, re := range statements {
		if !containsAny(lower, sourceHints[s]) {
			continue
		}
		for _, m := range re.FindAllStringIndex(sentence, -1) {
			classified[s] = true
			if denied(sentence[:m[0]]) {
				continue
			}
			rest := sentence[m[0]:]
			src := Source(s) //nolint:gosec // G115: an index of the array of sources
			if src == MatterJS && t.ofServer(rest[:m[1]-m[0]], rest) {
				src = MatterJSServer
				classified[src] = true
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
	return strings.Contains(sentence, "matterjs-server") || serverPath.MatchString(sentence) ||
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
	if !strings.Contains(text, ".ts") && !strings.Contains(text, ".cpp") {
		return out
	}
	text = plain(text)
	for _, m := range tsTest.FindAllStringIndex(text, -1) {
		if deniedInSentence(text[:m[0]]) {
			continue
		}
		name := text[m[0]:m[1]]
		s := MatterJS
		if serverPath.MatchString(name) || t.serverTests[path.Base(name)] {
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
	for _, end := range []string{". ", "! ", "? "} {
		if at := strings.LastIndex(before, end); at >= 0 {
			before = before[at+len(end):]
		}
	}
	return notPorted.MatchString(before)
}

// DecidedFile lists what somebody read against the source and found to be no
// portion of it: the path; the hash of a sentence with a verb of taking over
// and a source, or [annotatedKey] and the number of code lines and
// declarations annotated with a source's lines, [namedKey], or
// [wordingKey] and the hash of a sentence; the sentence's first words, or the
// source's name; the reason with what was read, a file and its lines. With
// [noticeKey] the row ends the notice of a source. A row holds for its words,
// or up to its number, only.
const DecidedFile = "script/headercheck/decided.tsv"

// openingWords is how many words of the sentence a row shows.
const openingWords = 8

// namedKey is the key of a decision that a test file names a test file of the
// source, which its row gives, and ports no case of it.
const namedKey = "names a test"

// noticeKey is the key of a decision that the code of a file, which had the
// notice of the source its row gives, was read and has no portion of it.
const noticeKey = "notice"

type decision struct{ path, key, opening string }

// Decisions is the read [DecidedFile].
type Decisions struct {
	rows []decision
	mu   sync.Mutex // guards used
	used map[decision]bool
}

func (d *Decisions) use(row decision) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.used[row] = true
}

// withoutPorts is o without the sources a row says name takes no case from.
func (d *Decisions) withoutPorts(name string, o origins) origins {
	for s := range o {
		row := decision{name, namedKey, Source(s).String()} //nolint:gosec // G115: an index of the array of sources
		if len(o[s]) > 0 && slices.Contains(d.rows, row) {
			d.use(row)
			o[s] = nil
		}
	}
	return o
}

// NoticeEnded reports whether a read found that name has no portion of s: a
// row of [DecidedFile], or a comparison in [ComparedFile] that is none.
func (t *Tree) NoticeEnded(name string, s Source) bool {
	for _, key := range []string{noticeKey, namedKey} {
		if slices.Contains(t.decided.rows, decision{name, key, s.String()}) {
			return true
		}
	}
	return slices.ContainsFunc(t.compared.Rows, func(r ComparedRow) bool { return r.Path == name && r.Source == s })
}

// useEnded marks the rows of name that end a notice it does not have.
func (t *Tree) useEnded(name string) {
	have := t.Verdict(name).Sources()
	for s := range have {
		row := decision{name, noticeKey, Source(s).String()} //nolint:gosec // G115: an index of the array of sources
		if !have[s] && slices.Contains(t.decided.rows, row) {
			t.decided.use(row)
		}
	}
}

// ReadDecisions reads the list of the module at root.
func ReadDecisions(root string) (*Decisions, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(DecidedFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseDecisions(string(raw))
}

// readRange is a source file and lines of it, as a reason names them.
var readRange = regexp.MustCompile(`[\w./+-]*\w:\d+`)

// ParseDecisions reads the list from its text.
func ParseDecisions(text string) (*Decisions, error) {
	d := &Decisions{used: map[decision]bool{}}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 4 || slices.Contains(cols, "") {
			return nil, fmt.Errorf("%s:%d: want path, hash, first words and reason, separated by tabs", DecidedFile, i+1)
		}
		if !readRange.MatchString(cols[3]) {
			return nil, fmt.Errorf("%s:%d: the reason names no file and lines that were read", DecidedFile, i+1)
		}
		d.rows = append(d.rows, decision{cols[0], cols[1], cols[2]})
	}
	return d, nil
}

// DropUnusedDecisions takes the rows out of [DecidedFile] that decide nothing:
// a file that got an attribution needs none.
func DropUnusedDecisions(root string) (dropped int, err error) {
	names, err := Tracked(root)
	if err != nil {
		return 0, err
	}
	t, err := ReadTracked(root, names)
	if err != nil {
		return 0, err
	}
	Each(len(names), func(i int) {
		if name := names[i]; t.Has(name) {
			t.Judging(name)
			if !isPage(name) {
				t.Problem(name)
			}
		}
	})
	file := filepath.Join(root, filepath.FromSlash(DecidedFile))
	raw, err := os.ReadFile(file) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return 0, err
	}
	lines := strings.Split(string(raw), "\n")
	kept := slices.DeleteFunc(slices.Clone(lines), func(l string) bool {
		cols := strings.Split(l, "\t")
		return len(cols) == 4 && !strings.HasPrefix(l, "#") && !t.decided.used[decision{cols[0], cols[1], cols[2]}]
	})
	if len(kept) == len(lines) {
		return 0, nil
	}
	return len(lines) - len(kept), os.WriteFile(file, []byte(strings.Join(kept, "\n")), 0o644) //nolint:gosec // G306: a committed file
}

func opening(sentence string) string {
	words := Words(sentence)
	return strings.Join(words[:min(len(words), openingWords)], " ")
}

func (d *Decisions) has(name, sentence string) bool {
	row := decision{name, HashWords(Words(sentence)), opening(sentence)}
	if !slices.Contains(d.rows, row) {
		return false
	}
	d.use(row)
	return true
}

// unused are the rows no sentence of a file read needed.
func (d *Decisions) unused() []string {
	var out []string
	for _, r := range d.rows {
		if !d.used[r] {
			out = append(out, fmt.Sprintf("%s: the row %s, %s, %s decides nothing", DecidedFile, r.path, r.key, r.opening))
		}
	}
	return out
}

// undecided finds the sentences that name a source, or a project that is
// none, beside a verb of taking over and that nothing decides: the file has
// to name every one of them, or the sentence to state or deny it.
func (t *Tree) undecided(name string) string {
	f := t.files[name]
	have := t.Verdict(name).Sources()
	var found []string
	for _, b := range f.blocks {
		if !containsAny(strings.ToLower(b.Text), verbHints) {
			continue
		}
		for _, sentence := range sentences(plain(b.Text)) {
			if !containsAny(strings.ToLower(sentence), verbHints) {
				continue
			}
			open := t.unnamed(sentence, have)
			if open == "" || !takeover.MatchString(sentence) && t.otherOrigin(sentence) == "" || t.decided.has(name, sentence) {
				continue
			}
			found = append(found, fmt.Sprintf("line %d: %q names %s beside a verb of taking over, and nothing decides it: state the port, "+
				"say it in other words, or read the source and give %s the row %s\t%s\t%s\t<what was read, file:lines, and why it is no portion>",
				b.Line, sentence, open, DecidedFile, name, HashWords(Words(sentence)), opening(sentence)))
		}
	}
	return strings.Join(found, "; ")
}

// unnamed is the first project sentence mentions that have does not hold and
// the sentence does not decide, "" for none. A source that is only context of
// a port stated stands in a sentence of its own.
func (t *Tree) unnamed(sentence string, have Sources) string {
	lower := strings.ToLower(sentence)
	if !slices.ContainsFunc(sourceHints[:], func(hints []string) bool { return containsAny(lower, hints) }) {
		return t.otherOrigin(sentence)
	}
	_, classified := t.statedIn(sentence)
	for s, re := range mentions {
		src := Source(s) //nolint:gosec // G115: an index of the array of sources
		in := sentence
		if src == CHIP {
			in = tsPath.ReplaceAllString(in, "")
		}
		if have[s] || classified[s] || !containsAny(lower, sourceHints[s]) || !re.MatchString(in) {
			continue
		}
		if src == MatterJS && (have[MatterJSServer] || classified[MatterJSServer]) && t.ofServer(sentence, sentence) {
			continue // its files look like matter.js's
		}
		return src.String()
	}
	return t.otherOrigin(sentence)
}

// Mentions reports whether name names the project s anywhere.
func (t *Tree) Mentions(name string, s Source) bool {
	return slices.ContainsFunc(t.files[name].blocks, func(b Block) bool {
		return containsAny(strings.ToLower(b.Text), sourceHints[s]) && mentions[s].MatchString(plain(b.Text))
	})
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

var (
	// citation is a source reference in parentheses.
	citation = regexp.MustCompile(`\([^()]*(?:\w\.(?:tsx?|cpp|hpp|h|mm|go|py|md)\b|:\d)[^()]*\)`)
	// reference is one that stands in the text.
	reference = regexp.MustCompile(`\S*\w:\d\S*`)
)

// TextWords are the words of a comment without its citations and numbers, so
// neither parts a text in two.
func TextWords(text string) []string {
	return slices.DeleteFunc(Words(WithoutReferences(text)), func(w string) bool { return w[0] >= '0' && w[0] <= '9' })
}

// WithoutReferences is a comment without its citations.
func WithoutReferences(text string) string {
	return reference.ReplaceAllString(citation.ReplaceAllString(text, " "), " ")
}

// HashWords is the hash of words, for a list that names a text without
// repeating it.
func HashWords(words []string) string {
	sum := sha256.Sum256([]byte(strings.Join(words, " ")))
	return hex.EncodeToString(sum[:8])
}
