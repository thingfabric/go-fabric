// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// ProjectsFile lists the projects the module's comments name, each with its
// licence. A project may be cited for facts whatever its licence; code comes
// only from one whose licence is accepted, so a statement of a port of
// another one fails, and no row of [DecidedFile] helps it. A repository a
// comment links that is not in the list fails too.
const ProjectsFile = "script/headercheck/licences.tsv"

// accepted are the licences code may be taken under (THIRD-PARTY-NOTICES.md).
var accepted = []string{"Apache-2.0", "MIT", "BSD-2-Clause", "BSD-3-Clause"}

// Projects is the read [ProjectsFile].
type Projects struct {
	licences map[string]string // by name, in lower case
	// refused and taken find a statement of a port of a project whose
	// licence is not accepted, and of one that is and is no [Source]; their
	// group is the project.
	refused, taken *ports
}

// ports finds statements of a port of some projects; names are theirs.
type ports struct {
	statement *regexp.Regexp
	names     []string // squashed
}

// squash is the letters and digits of s in lower case: a name however it is
// spelled.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// ReadProjects reads the list of the module at root.
func ReadProjects(root string) (*Projects, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ProjectsFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseProjects(string(raw))
}

// ParseProjects reads the list from its text: a name, further names separated
// by commas or "-", and the SPDX name of the licence, separated by tabs.
func ParseProjects(text string) (*Projects, error) {
	p := &Projects{licences: map[string]string{}}
	var refused, taken []string
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 || slices.Contains(cols, "") {
			return nil, fmt.Errorf("%s:%d: want project, other names or -, and licence, separated by tabs", ProjectsFile, i+1)
		}
		names := []string{cols[0]}
		if cols[1] != "-" {
			names = append(names, strings.Split(cols[1], ",")...)
		}
		_, isSource := ParseSource(cols[0])
		for _, name := range names {
			lower := strings.ToLower(name)
			if _, ok := p.licences[lower]; ok {
				return nil, fmt.Errorf("%s:%d: %s is there twice", ProjectsFile, i+1, name)
			}
			p.licences[lower] = cols[2]
			switch {
			case !slices.Contains(accepted, cols[2]):
				refused = append(refused, name)
			case !isSource:
				taken = append(taken, name)
			}
		}
	}
	for s := range projects {
		if name := projects[s].name; p.licences[strings.ToLower(name)] != projects[s].licence {
			return nil, fmt.Errorf("%s does not give %s the licence %s", ProjectsFile, name, projects[s].licence)
		}
	}
	p.refused, p.taken = portOf(refused), portOf(taken)
	return p, nil
}

// portOf finds a statement of a port of one of names, or of a program of one:
// up to two words may stand before the name.
func portOf(names []string) *ports {
	p := &ports{}
	quoted := make([]string, len(names))
	for i, n := range names {
		p.names = append(p.names, squash(n))
		letters := strings.Split(squash(n), "")
		quoted[i] = "@?" + strings.Join(letters, `[-_. /]?`)
	}
	p.statement = regexp.MustCompile(`(?i)\b(?:(?:` + takenOver + `|taken(?: over)?|based)` + manner + ` (?:of|from|after|on|upon) |` +
		`(?:ports|porting|translates|transcribes|transliterates) |follow(?:s|ed|ing)? )` +
		`(?:[\w-]+(?:'s)? ){0,2}\[?(` + strings.Join(quoted, "|") + `)(?:\W|$)`)
	return p
}

// followed is a statement that follows a source step by step: with the verb
// "follow" only that is one of a port.
var followed = regexp.MustCompile(`(?i)\b(?:line|step|statement|function) (?:by|for) (?:line|step|statement|function)\b`)

// find is the project the sentence states a port of, "" for none.
func (p *ports) find(sentence string) string {
	if !containsAny(strings.ToLower(sentence), verbHints) || !containsAny(squash(sentence), p.names) {
		return ""
	}
	for _, m := range p.statement.FindAllStringSubmatchIndex(sentence, -1) {
		if denied(sentence[:m[0]]) || strings.EqualFold(sentence[m[0]:m[0]+min(6, m[1]-m[0])], "follow") && !followed.MatchString(sentence) {
			continue
		}
		return sentence[m[2]:m[3]]
	}
	return ""
}

var (
	// repository is a link to one, anywhere in a text. The host is the whole
	// one: docs.github.com has pages, not repositories.
	repository = regexp.MustCompile(`(?i)(?:^|[^\w.-])(?:www\.)?(?:github\.com|gitlab\.com|raw\.githubusercontent\.com|codeberg\.org|bitbucket\.org)/([\w-][\w.-]*/[\w-][\w.-]*)`)
	// foreignFile is a statement of a port of a file of a language no source
	// but a listed one has.
	foreignFile = regexp.MustCompile(`(?i)\b` + takenOver + manner + ` (?:of|from|after) (?:the )?[\w./-]*\w\.(?:c|cc|py|rs|java|kt|cs|swift|lua)\b`)
)

// repositoryHints are in every such link; see verbHints.
var repositoryHints = []string{"github.com/", "gitlab.com/", "raw.githubusercontent.com/", "codeberg.org/", "bitbucket.org/"}

// ownRepositories are the owners of the module's family.
var ownRepositories = []string{"sukramj/", "thingfabric/"}

// foreign finds what a comment of f says of a project the list refuses or
// does not know.
func (t *Tree) foreign(name string) string {
	if t.projects == nil {
		return ""
	}
	for _, b := range t.files[name].blocks {
		var links [][]string
		if lower := strings.ToLower(b.Text); containsAny(lower, repositoryHints) {
			links = repository.FindAllStringSubmatch(plain(b.Text), -1)
		}
		for _, m := range links {
			repo := strings.ToLower(strings.TrimSuffix(strings.TrimRight(m[1], "."), ".git"))
			own := slices.ContainsFunc(ownRepositories, func(o string) bool { return strings.HasPrefix(repo, o) })
			if _, ok := t.projects.licences[repo]; !ok && !own {
				return fmt.Sprintf("line %d: %s is not in %s: add it with its licence", b.Line, m[1], ProjectsFile)
			}
		}
		if p := t.refusedPort(b); p != "" {
			return p
		}
	}
	return ""
}

// refusedPort finds a statement of a port of a project whose licence is not
// accepted.
func (t *Tree) refusedPort(b Block) string {
	if !containsAny(squash(b.Text), t.projects.refused.names) {
		return ""
	}
	for _, sentence := range sentences(plain(b.Text)) {
		if p := t.projects.refused.find(sentence); p != "" {
			return fmt.Sprintf("line %d: %q states a port of %s, whose licence, %s, is not one code may be taken under (%s): cite it for facts only, and write the code from the standard",
				b.Line, sentence, p, t.projects.licence(p), ProjectsFile)
		}
	}
	return ""
}

// licence is that of the project called name, in any spelling.
func (p *Projects) licence(name string) string {
	for n, l := range p.licences {
		if squash(n) == squash(name) {
			return l
		}
	}
	return ""
}

// The object of a statement of a port. After a verb that is only said of code
// it is the origin of some, whatever it is; "a port of" is also said of a
// number and of an interface, so there only a name is one.
var (
	surePort = regexp.MustCompile(`(?i)\b(?:ported|translated|transcribed|transliterated|adapted|re-?implementations?|forked|copy-pasted|code (?:comes|is))` + manner +
		` (?:of|from|after) ((?:the |its |an? )?\S+)`)
	namedPort = regexp.MustCompile(`(?i)\b(?:is|as|an?|the) (?:(?:go|direct|literal|partial) )?(?:port|fork|translation|transcription|adaptation)` + manner + ` (?:of|from) (?:the )?([\w@][\w./@+-]*)`)
	// noName is a word that opens a description, not a name.
	noName = regexp.MustCompile(`(?i)^(?:the|an?|its?|this|that|these|those|every|each|any|all|some|one|two|three|both|either|another|lines?|\d.*|\w)\W*$`)
	// isName is a word that is one by its form, or a name in lower case that
	// ends the phrase or owns what follows ("libfoo.", "libfoo's").
	isName = regexp.MustCompile(`^(?:[A-Z@]|\w*[a-z][A-Z]|lib\w|\w+[./]\w)`)
)

// unknownOrigin is the object of a statement of a port that is neither a
// source nor a project of the list, "" for none.
func (p *Projects) unknownOrigin(t *Tree, sentence string) string {
	known := func(at int) bool {
		rest := sentence[at:]
		for s, re := range mentions {
			if m := re.FindStringIndex(rest); containsAny(strings.ToLower(rest), sourceHints[s]) && m != nil && m[0] <= maxObject {
				return true
			}
		}
		for _, name := range ownPath.FindAllString(rest[:min(len(rest), maxObject)], -1) {
			if t.holds(name) {
				return true
			}
		}
		return p.refused.find(sentence) != "" || p.taken.find(sentence) != "" || foreignFile.MatchString(sentence)
	}
	for _, m := range surePort.FindAllStringSubmatchIndex(sentence, -1) {
		if !denied(sentence[:m[0]]) && !noName.MatchString(sentence[m[2]:m[3]]) && !known(m[2]) {
			return sentence[m[2]:m[3]]
		}
	}
	for _, m := range namedPort.FindAllStringSubmatchIndex(sentence, -1) {
		name := sentence[m[2]:m[3]]
		if !denied(sentence[:m[0]]) && !noName.MatchString(name) && isName.MatchString(name) && !known(m[2]) {
			return name
		}
	}
	return ""
}

// ownPath is a path of two or more parts.
var ownPath = regexp.MustCompile(`\w[\w.-]*(?:/\w+)+(?:\.\w+)?`)

// holds reports whether name is a file of the module, or a directory of one.
func (t *Tree) holds(name string) bool {
	if t.files[name] != nil {
		return true
	}
	for file := range t.files {
		if strings.HasPrefix(file, name+"/") {
			return true
		}
	}
	return false
}

// maxObject is how far behind the verb the name of a source may stand.
const maxObject = 60

// otherOrigin is what a sentence states a port of that is no source of the
// module: a project of the list, a file of another language, or a name no list
// knows.
func (t *Tree) otherOrigin(sentence string) string {
	if t.projects == nil || !containsAny(strings.ToLower(sentence), verbHints) {
		return ""
	}
	return cmp.Or(t.projects.taken.find(sentence), foreignFile.FindString(sentence), t.projects.unknownOrigin(t, sentence))
}
